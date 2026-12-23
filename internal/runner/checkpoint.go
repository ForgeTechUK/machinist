package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/protocol"
)

const checkpointCommandTimeout = 30 * time.Second

var (
	errCheckpointTooLarge  = errors.New("checkpoint exceeds maximum size")
	defaultCheckpointBases = []string{"origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"}
	validGitSHA            = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
)

// canCheckpointStep reports whether a failure at failedIndex can save a
// resumable checkpoint: at least one earlier step must have succeeded, and if
// the preset has a checkout step, the failed step must come after checkout.
func canCheckpointStep(steps []Step, failedIndex int) bool {
	if failedIndex <= 0 || failedIndex >= len(steps) {
		return false
	}
	for index, step := range steps {
		if step.Name == "checkout" {
			return failedIndex > index
		}
	}
	return true
}

func stepIndex(steps []Step, name string) int {
	for index, step := range steps {
		if step.Name == name {
			return index
		}
	}
	return -1
}

// captureCheckpoint snapshots git commits beyond the remote base, uncommitted
// working tree changes, and $MACHINIST_DIR control files (plus any extra
// filenames such as a gate's details file). Returns an error if any required
// file or git snapshot fails, or if the total checkpoint exceeds
// protocol.MaxCheckpointBytes.
func captureCheckpoint(workspace Workspace, branch, baseBranch, failedStep string, extraControlFiles ...string) (*protocol.Checkpoint, error) {
	ctx, cancel := context.WithTimeout(context.Background(), checkpointCommandTimeout)
	defer cancel()

	cp := &protocol.Checkpoint{FailedStep: failedStep}
	files, err := readCheckpointControlFiles(workspace.Control, extraControlFiles...)
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		cp.ControlFiles = files
	}

	env := checkpointGitEnv(workspace.Environment)
	if isGitWorkTree(ctx, workspace.Directory, env) {
		headSHA, err := gitStdout(ctx, workspace.Directory, env, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("read git HEAD: %w", err)
		}
		if headSHA == "" {
			return nil, errors.New("read git HEAD: empty commit SHA")
		}
		cp.HeadSHA = headSHA
		baseRef, baseSHA, patch, err := captureCommitPatch(ctx, workspace, env, branch, baseBranch)
		if err != nil {
			return nil, err
		}
		cp.BaseRef = baseRef
		if len(patch) > 0 {
			cp.Patch = patch
			cp.BaseSHA = baseSHA
		} else {
			cp.BaseSHA = headSHA
		}
		worktree, err := captureWorktreePatch(ctx, workspace.Directory, env)
		if err != nil {
			return nil, err
		}
		if len(worktree) > 0 {
			cp.Worktree = worktree
		}
	}

	if size := cp.SizeBytes(); size > protocol.MaxCheckpointBytes {
		control := size - len(cp.Patch) - len(cp.Worktree)
		return nil, fmt.Errorf("%w (%d bytes: commits %d, uncommitted %d, control files %d packed; limit is %d bytes)",
			errCheckpointTooLarge, size, len(cp.Patch), len(cp.Worktree), control, protocol.MaxCheckpointBytes)
	}
	return cp, nil
}

// restoreCheckpoint restores control files (never the factory's own, which
// this run installed from the live factory) and applies any saved git commit
// patch and uncommitted worktree diff into workspace.
func restoreCheckpoint(ctx context.Context, workspace Workspace, checkpoint *protocol.Checkpoint, log *eventLog) error {
	if checkpoint == nil {
		return nil
	}
	restoredFiles := 0
	for _, name := range slices.Sorted(maps.Keys(checkpoint.ControlFiles)) {
		// A checkpoint taken before the factory's files were left out still
		// holds them; the copies this run installed are the live ones. A
		// per-run file (a resume call's payload, say) is this run's own.
		if !protocol.ValidControlFilePath(name) || protocol.IsFactoryFile(name) || slices.Contains(protocol.CheckpointSkipFiles, name) {
			continue
		}
		target := filepath.Join(workspace.Control, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("restore control file %s: %w", name, err)
		}
		if err := os.WriteFile(target, []byte(checkpoint.ControlFiles[name]), 0o600); err != nil {
			return fmt.Errorf("restore control file %s: %w", name, err)
		}
		restoredFiles++
	}

	needsGit := len(checkpoint.Patch) > 0 || len(checkpoint.Worktree) > 0 || checkpoint.BaseSHA != "" || checkpoint.BaseRef != ""
	if !needsGit {
		if log != nil && restoredFiles > 0 {
			_ = log.append("checkpoint.restored", "", fmt.Sprintf("files=%d", restoredFiles))
		}
		return nil
	}

	cmdCtx, cancel := context.WithTimeout(ctx, checkpointCommandTimeout)
	defer cancel()

	env := checkpointGitEnv(workspace.Environment)
	if !isGitWorkTree(cmdCtx, workspace.Directory, env) {
		return errors.New("workspace is not a git repository")
	}

	appliedCommits := false
	currentHead, err := gitStdout(cmdCtx, workspace.Directory, env, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("read workspace HEAD: %w", err)
	}
	if checkpoint.HeadSHA == "" || currentHead != checkpoint.HeadSHA {
		switch {
		case checkpoint.BaseSHA != "":
			baseSHA, err := resolveRestoreBaseSHA(cmdCtx, workspace.Directory, env, checkpoint.BaseSHA)
			if err != nil {
				return fmt.Errorf("resolve checkpoint base commit %s: %w", checkpoint.BaseSHA, err)
			}
			if baseSHA != "" && currentHead != baseSHA {
				if err := runGitWithInput(cmdCtx, workspace.Directory, env, nil, "reset", "--hard", baseSHA); err != nil {
					return fmt.Errorf("reset branch to %s: %w", checkpoint.BaseSHA, err)
				}
			}
		case checkpoint.BaseRef != "":
			baseSHA, err := resolveRestoreBase(cmdCtx, workspace.Directory, env, checkpoint.BaseRef)
			if err != nil {
				return fmt.Errorf("resolve checkpoint base %s: %w", checkpoint.BaseRef, err)
			}
			if baseSHA != "" && currentHead != baseSHA {
				if err := runGitWithInput(cmdCtx, workspace.Directory, env, nil, "reset", "--hard", baseSHA); err != nil {
					return fmt.Errorf("reset branch to %s: %w", checkpoint.BaseRef, err)
				}
			}
		}
		if len(checkpoint.Patch) > 0 {
			if err := runGitWithInput(cmdCtx, workspace.Directory, env, checkpoint.Patch, "am", "--3way"); err != nil {
				_ = runGitWithInput(cmdCtx, workspace.Directory, env, nil, "am", "--abort")
				return fmt.Errorf("apply checkpoint commits: %w", err)
			}
			appliedCommits = true
		}
	}

	appliedWorktree := false
	if len(checkpoint.Worktree) > 0 {
		if err := runGitWithInput(cmdCtx, workspace.Directory, env, checkpoint.Worktree, "apply", "--whitespace=nowarn"); err != nil {
			return fmt.Errorf("apply checkpoint uncommitted changes: %w", err)
		}
		appliedWorktree = true
	}

	if log != nil {
		_ = log.append("checkpoint.restored", "", fmt.Sprintf("commits=%t worktree=%t files=%d", appliedCommits, appliedWorktree, restoredFiles))
	}
	return nil
}

// readCheckpointControlFiles reads the job's state for a checkpoint: every
// regular file under control, in any folder, except Machinist's own per-run
// files (protocol.CheckpointSkipFiles), the factory's installed files
// (protocol.FactoryDirs) and hidden ones. A log keeps only its
// end (protocol.CheckpointLogTail). Nothing is dropped silently: a file that
// can't be kept (not text, an unsafe name, unreadable) fails the checkpoint,
// and the caller's MaxCheckpointBytes check fails one that is too large.
// extraFiles must exist as safe names; they are checkpointed like the rest
// (a gate's details file).
func readCheckpointControlFiles(control string, extraFiles ...string) (map[string]string, error) {
	for _, name := range extraFiles {
		if name != "" && !protocol.ValidControlFileName(name) {
			return nil, fmt.Errorf("invalid control file name %q", name)
		}
	}
	files := map[string]string{}
	err := filepath.WalkDir(control, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == control {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// Python's bytecode cache, written beside a step's scripts, is
		// rebuilt on demand, and the factory's own files are installed fresh
		// for every run: a checkpoint keeps neither.
		if entry.IsDir() {
			if entry.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			if filepath.Dir(path) == control && slices.Contains(protocol.FactoryDirs, entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".pyc") {
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(control, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if slices.Contains(protocol.CheckpointSkipFiles, name) {
			return nil
		}
		if !protocol.ValidControlFilePath(name) {
			return fmt.Errorf("control file %q has a name a checkpoint can't keep", name)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if len(body) == 0 {
			return nil
		}
		if strings.HasSuffix(name, ".log") && len(body) > protocol.CheckpointLogTail {
			body = append([]byte(protocol.CheckpointLogCut), body[len(body)-protocol.CheckpointLogTail:]...)
		}
		if !utf8.Valid(body) {
			if strings.HasSuffix(name, ".log") {
				body = []byte(strings.ToValidUTF8(string(body), "\uFFFD"))
			} else {
				return fmt.Errorf("control file %s is not text, so a checkpoint can't keep it", name)
			}
		}
		files[name] = string(body)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func checkpointGitEnv(base []string) []string {
	env := SanitizedEnvironment(base)
	hasAuthorName, hasAuthorEmail := false, false
	hasCommitterName, hasCommitterEmail := false, false
	for _, entry := range env {
		switch {
		case strings.HasPrefix(entry, "GIT_AUTHOR_NAME="):
			hasAuthorName = strings.TrimPrefix(entry, "GIT_AUTHOR_NAME=") != ""
		case strings.HasPrefix(entry, "GIT_AUTHOR_EMAIL="):
			hasAuthorEmail = strings.TrimPrefix(entry, "GIT_AUTHOR_EMAIL=") != ""
		case strings.HasPrefix(entry, "GIT_COMMITTER_NAME="):
			hasCommitterName = strings.TrimPrefix(entry, "GIT_COMMITTER_NAME=") != ""
		case strings.HasPrefix(entry, "GIT_COMMITTER_EMAIL="):
			hasCommitterEmail = strings.TrimPrefix(entry, "GIT_COMMITTER_EMAIL=") != ""
		}
	}
	if !hasAuthorName {
		env = append(env, "GIT_AUTHOR_NAME=machinist")
	}
	if !hasAuthorEmail {
		env = append(env, "GIT_AUTHOR_EMAIL=machinist@localhost")
	}
	if !hasCommitterName {
		env = append(env, "GIT_COMMITTER_NAME=machinist")
	}
	if !hasCommitterEmail {
		env = append(env, "GIT_COMMITTER_EMAIL=machinist@localhost")
	}
	return env
}

func isGitWorkTree(ctx context.Context, dir string, env []string) bool {
	out, err := gitStdout(ctx, dir, env, "rev-parse", "--is-inside-work-tree")
	return err == nil && out == "true"
}

func isGitAncestor(ctx context.Context, dir string, env []string, ancestor, descendant string) (bool, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	msg := strings.TrimSpace(stderr.String())
	if msg == "" {
		msg = err.Error()
	}
	return false, errors.New(msg)
}

func resolveCheckpointBase(ctx context.Context, dir string, env []string, branch, baseBranch string) (string, error) {
	// If the job's branch already exists on origin and is an ancestor of HEAD,
	// only capture commits beyond origin/<branch> so checkout + git am fast-forwards
	// cleanly without replaying commits already on the remote branch.
	if branch != "" {
		remoteBranch := "refs/remotes/origin/" + branch
		if _, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", remoteBranch); err == nil {
			isAncestor, err := isGitAncestor(ctx, dir, env, remoteBranch, "HEAD")
			if err != nil {
				return "", err
			}
			if isAncestor {
				return remoteBranch, nil
			}
		}
	}
	if baseBranch != "" {
		for _, candidate := range []string{protocol.BaseRef(baseBranch), "refs/remotes/origin/" + baseBranch} {
			if _, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", candidate); err == nil {
				return candidate, nil
			}
		}
	}
	for _, candidate := range defaultCheckpointBases {
		if _, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", candidate); err == nil {
			return candidate, nil
		}
	}
	return "", nil
}

func resolveRestoreBaseSHA(ctx context.Context, dir string, env []string, baseSHA string) (string, error) {
	if !validGitSHA.MatchString(baseSHA) {
		return "", fmt.Errorf("invalid base commit %q", baseSHA)
	}
	if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", baseSHA+"^{commit}"); err == nil && sha != "" {
		return sha, nil
	}
	// When restoring into a shallow checkout after origin/HEAD advanced, the
	// pinned base commit may not be present locally yet. Fetch it from origin.
	fetchErr := runGitWithInput(ctx, dir, env, nil, "fetch", "--no-tags", "--depth=1", "origin", baseSHA)
	if fetchErr != nil {
		if shallow, err := gitStdout(ctx, dir, env, "rev-parse", "--is-shallow-repository"); err == nil && shallow == "true" {
			_ = runGitWithInput(ctx, dir, env, nil, "fetch", "--no-tags", "--unshallow", "origin")
		} else {
			_ = runGitWithInput(ctx, dir, env, nil, "fetch", "--no-tags", "origin")
		}
	}
	if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", baseSHA+"^{commit}"); err == nil && sha != "" {
		return sha, nil
	}
	if fetchErr != nil {
		return "", fmt.Errorf("fetch base commit %s from origin: %w", baseSHA, fetchErr)
	}
	return "", fmt.Errorf("cannot resolve base commit %q", baseSHA)
}

func resolveRestoreBase(ctx context.Context, dir string, env []string, baseRef string) (string, error) {
	if baseRef == "" || strings.HasPrefix(baseRef, "-") || strings.ContainsAny(baseRef, " \t\r\n\x00") {
		return "", fmt.Errorf("invalid base ref %q", baseRef)
	}
	if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", baseRef+"^{commit}"); err == nil && sha != "" {
		return sha, nil
	}
	if slices.Contains(defaultCheckpointBases, baseRef) {
		for _, candidate := range defaultCheckpointBases {
			if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", candidate+"^{commit}"); err == nil && sha != "" {
				return sha, nil
			}
		}
	}
	return "", fmt.Errorf("cannot resolve base ref %q", baseRef)
}

func resolveCheckpointBaseSHA(ctx context.Context, dir string, env []string, base string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "merge-base", base, "HEAD")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		if sha := strings.TrimSpace(stdout.String()); sha != "" {
			return sha, nil
		}
	} else {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
			return "", errors.New(msg)
		}
	}
	return gitStdout(ctx, dir, env, "rev-parse", "--verify", base+"^{commit}")
}

func captureCommitPatch(ctx context.Context, workspace Workspace, env []string, branch, baseBranch string) (string, string, []byte, error) {
	base, err := resolveCheckpointBase(ctx, workspace.Directory, env, branch, baseBranch)
	if err != nil {
		return "", "", nil, err
	}
	if base == "" {
		if saved := savedPatch(workspace.Control); len(saved) > 0 {
			return "", "", saved, nil
		}
		return "", "", nil, nil
	}
	baseSHA, err := resolveCheckpointBaseSHA(ctx, workspace.Directory, env, base)
	if err != nil {
		return "", "", nil, err
	}
	ahead, err := gitStdout(ctx, workspace.Directory, env, "rev-list", "--count", base+"..HEAD")
	if err != nil {
		return "", "", nil, err
	}
	if ahead == "" || ahead == "0" {
		return base, baseSHA, nil, nil
	}
	if base == protocol.BaseRef(baseBranch) {
		if saved := savedPatch(workspace.Control); len(saved) > 0 {
			return base, baseSHA, saved, nil
		}
	}
	commitRange := base + "..HEAD"
	merges, err := gitStdout(ctx, workspace.Directory, env, "rev-list", "--merges", "--count", commitRange)
	if err != nil {
		return "", "", nil, err
	}
	if merges != "0" {
		commitRange, err = squashCheckpointRange(ctx, workspace.Directory, env, base)
		if err != nil {
			return "", "", nil, err
		}
	}
	patch, err := gitStdoutLimited(ctx, workspace.Directory, env, protocol.MaxCheckpointBytes, "format-patch", "--stdout", "--binary", commitRange)
	if err != nil {
		return "", "", nil, err
	}
	return base, baseSHA, patch, nil
}

func squashCheckpointRange(ctx context.Context, dir string, env []string, base string) (string, error) {
	fork, err := gitStdout(ctx, dir, env, "merge-base", base, "HEAD")
	if err != nil {
		return "", err
	}
	message, err := gitStdout(ctx, dir, env, "log", "--reverse", "--no-merges", "--format=%B", base+"..HEAD")
	if err != nil {
		return "", err
	}
	if message == "" {
		if message, err = gitStdout(ctx, dir, env, "log", "-1", "--format=%B", "HEAD"); err != nil {
			return "", err
		}
	}
	author, err := gitStdout(ctx, dir, env, "log", "-1", "--format=%an%x00%ae", "HEAD")
	if err != nil {
		return "", err
	}
	name, email, _ := strings.Cut(author, "\x00")
	commit, err := gitStdout(ctx, dir, env, "-c", "user.name="+name, "-c", "user.email="+email,
		"commit-tree", "HEAD^{tree}", "-p", fork, "-m", message)
	if err != nil {
		return "", err
	}
	return fork + ".." + commit, nil
}

func captureWorktreePatch(ctx context.Context, dir string, env []string) ([]byte, error) {
	status, err := gitStdout(ctx, dir, env, "status", "--porcelain")
	if err != nil || status == "" {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp("", "machinist-checkpoint-idx-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	indexEnv := append(append([]string(nil), env...), "GIT_INDEX_FILE="+filepath.Join(tmpDir, "index"))
	if _, err := gitStdout(ctx, dir, indexEnv, "read-tree", "HEAD"); err != nil {
		return nil, err
	}
	if _, err := gitStdout(ctx, dir, indexEnv, "add", "-A"); err != nil {
		return nil, err
	}
	return gitStdoutLimited(ctx, dir, indexEnv, protocol.MaxCheckpointBytes, "diff", "--cached", "--binary", "HEAD")
}

func gitStdout(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

type boundedBuffer struct {
	limit    int
	buf      bytes.Buffer
	exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.exceeded || b.buf.Len()+len(p) > b.limit {
		b.exceeded = true
		return 0, errCheckpointTooLarge
	}
	return b.buf.Write(p)
}

func gitStdoutLimited(ctx context.Context, dir string, env []string, limit int, args ...string) ([]byte, error) {
	stdout := &boundedBuffer{limit: limit}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stdout.exceeded {
		return nil, errCheckpointTooLarge
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return stdout.buf.Bytes(), nil
}

func runGitWithInput(ctx context.Context, dir string, env []string, input []byte, args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	if len(input) > 0 {
		cmd.Stdin = bytes.NewReader(input)
	}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

// saveStepCheckpoint keeps the state after the step at index succeeded, in
// the run directory's StepCheckpointFile, naming the next step to resume
// from. The runner sends it to the control plane, so a run interrupted
// later (a runner restart, a reboot) resumes there instead of from the
// start. A state that can't be saved is said in the run's output and
// costs only that: the run goes on, and an interruption would resume from
// the last state that was saved.
func saveStepCheckpoint(request RunRequest, workspace Workspace, runDirectory string, index int, log *eventLog) {
	next := index + 1
	if next >= len(request.Steps) || !canCheckpointStep(request.Steps, next) {
		return
	}
	cp, err := captureCheckpoint(workspace, request.Branch, request.BaseBranch, request.Steps[next].Name)
	if err == nil {
		err = writeStepCheckpoint(filepath.Join(runDirectory, protocol.StepCheckpointFile), cp)
	}
	if err != nil {
		_ = log.append("checkpoint.failed", "", request.Steps[index].Name+": "+err.Error())
		_ = log.appendOutput("stderr", []byte("machinist: the state after "+request.Steps[index].Name+
			" wasn't saved, so an interrupted run would resume from an earlier step: "+err.Error()+"\n"))
	}
}

// saveStepInterval is how often a running step's request for a checkpoint
// (protocol.SaveStepFile) is looked for.
const saveStepInterval = 500 * time.Millisecond

// watchStepSaves takes a checkpoint each time the step at index asks for one
// (protocol.SaveStepFile), naming that step to resume from, until ctx ends.
// The step waits while it is taken, so nothing changes under it. If the run
// has been asked to park (protocol.ParkFile), it then stops the step there.
// The channel gives, once, the checkpoint it stopped the step at, or nil.
func watchStepSaves(ctx context.Context, stopStep context.CancelFunc, request RunRequest, workspace Workspace, runDirectory string, index int, log *eventLog) <-chan *protocol.Checkpoint {
	done := make(chan *protocol.Checkpoint, 1)
	asked := filepath.Join(workspace.Control, protocol.SaveStepFile)
	_ = os.Remove(asked) // a step cut off while it waited
	step := request.Steps[index].Name
	go func() {
		defer close(done)
		ticker := time.NewTicker(saveStepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if _, err := os.Stat(asked); err != nil {
				continue
			}
			cp := saveInStep(request, workspace, runDirectory, index, log)
			if _, err := os.Stat(filepath.Join(runDirectory, protocol.ParkFile)); err == nil && cp != nil {
				_ = log.appendOutput("stdout", []byte("machinist: this runner has been asked to stop its runs; stopping "+step+" where it saved its state, which the job resumes from\n"))
				done <- cp
				stopStep()
				return
			}
			_ = os.Remove(asked)
		}
	}()
	return done
}

// saveInStep keeps the state of the step at index part way, as
// saveStepCheckpoint does between steps, and returns it: nil when it
// couldn't be saved, which the run's output says.
func saveInStep(request RunRequest, workspace Workspace, runDirectory string, index int, log *eventLog) *protocol.Checkpoint {
	step := request.Steps[index].Name
	if !canCheckpointStep(request.Steps, index) {
		return nil
	}
	cp, err := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step)
	if err == nil {
		err = writeStepCheckpoint(filepath.Join(runDirectory, protocol.StepCheckpointFile), cp)
	}
	if err != nil {
		_ = log.append("checkpoint.failed", "", step+": "+err.Error())
		_ = log.appendOutput("stderr", []byte("machinist: the state part way through "+step+
			" wasn't saved, so an interrupted run would resume from an earlier one: "+err.Error()+"\n"))
		return nil
	}
	_ = log.appendOutput("stdout", []byte("machinist: saved the state part way through "+step+"\n"))
	return cp
}

func writeStepCheckpoint(path string, cp *protocol.Checkpoint) error {
	body, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, writeErr := temp.Write(body)
	closeErr := temp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	return os.Rename(temp.Name(), path)
}

// ReadStepCheckpoint reads a run's last step checkpoint, or nil when it has none.
func ReadStepCheckpoint(runDirectory string) (*protocol.Checkpoint, error) {
	body, err := os.ReadFile(filepath.Join(runDirectory, protocol.StepCheckpointFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cp protocol.Checkpoint
	if err := json.Unmarshal(body, &cp); err != nil {
		return nil, fmt.Errorf("read the step checkpoint: %w", err)
	}
	return &cp, nil
}
