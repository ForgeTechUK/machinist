package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

const (
	maxControlFile = protocol.MaxControlFileBytes
	defaultSummary = "Every step passed."
)

var (
	varName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// FilePath is the form of a factory file a run carries.
	FilePath = regexp.MustCompile(`^(agents|prompts|scripts)/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

const defaultPath = "/usr/local/bin:/usr/bin:/bin"

// WorkspaceOptions describes the private directory and credentials of one run.
type WorkspaceOptions struct {
	Request     RunRequest
	Root        string
	GitHubToken string
	// Environment is the base environment: the allowlist and the runner's env.
	Environment []string
	// Home is private to the run unless the runner shares the user's login.
	Home string
}

// Workspace is an empty directory, the control directory beside it and the
// complete environment of the steps. The control directory holds prompt.md and
// the factory's agents/, prompts/ and scripts/, and a step can leave result.md there. scripts/ is first on PATH, so a step runs a script by name. It is outside the
// workspace, so a clone into the workspace never commits it.
type Workspace struct {
	Directory   string
	Control     string
	Environment []string
}

// PrepareWorkspace makes an empty workspace and writes the prompt beside it.
// Nothing is cloned: checking out a repository is a step like any other.
func PrepareWorkspace(options WorkspaceOptions) (Workspace, error) {
	request := options.Request
	if err := os.MkdirAll(options.Home, 0o700); err != nil {
		return Workspace{}, err
	}
	var paths [2]string
	for index, name := range []string{"workspace", "control"} {
		directory := filepath.Join(options.Root, name)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return Workspace{}, err
		}
		canonical, err := filepath.EvalSymlinks(directory)
		if err != nil {
			return Workspace{}, err
		}
		paths[index] = canonical
	}
	workspace := Workspace{Directory: paths[0], Control: paths[1]}
	if err := os.WriteFile(filepath.Join(workspace.Control, protocol.PromptFile), []byte(request.Prompt), 0o600); err != nil {
		return Workspace{}, err
	}
	if err := writeFiles(workspace.Control, request.Files); err != nil {
		return Workspace{}, err
	}
	if request.Resume != "" {
		if err := os.WriteFile(filepath.Join(workspace.Control, protocol.ResumeFile), []byte(request.Resume), 0o600); err != nil {
			return Workspace{}, err
		}
	}
	environment, err := stepEnvironment(options, workspace.Control)
	if err != nil {
		return Workspace{}, err
	}
	workspace.Environment = environment
	return workspace, nil
}

// writeFiles writes the factory's agents, prompts and scripts. Scripts are executable.
func writeFiles(control string, files map[string]string) error {
	for path, body := range files {
		if !FilePath.MatchString(path) || strings.Contains(path, "..") {
			return fmt.Errorf("invalid factory file %q", path)
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(path, "scripts/") {
			mode = 0o700
		}
		target := filepath.Join(control, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(body), mode); err != nil {
			return err
		}
	}
	return nil
}

// withScriptsOnPath puts the factory's scripts first on PATH, and the running
// machinist's own directory last, so a step can call machinist agent-log even
// when machinist is not installed on PATH. When a key is listed twice, a
// process sees the last value.
func withScriptsOnPath(environment []string, control string) []string {
	path := defaultPath
	for _, entry := range environment {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok && value != "" {
			path = value
		}
	}
	path = filepath.Join(control, "scripts") + string(os.PathListSeparator) + path
	if executable, err := os.Executable(); err == nil {
		path += string(os.PathListSeparator) + filepath.Dir(executable)
	}
	return append(environment, "PATH="+path)
}

func stepEnvironment(options WorkspaceOptions, control string) ([]string, error) {
	request := options.Request
	if err := protocol.ValidateBaseBranch(request.BaseBranch); err != nil {
		return nil, err
	}
	environment := append([]string(nil), options.Environment...)
	environment = append(environment,
		"HOME="+options.Home,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME="+request.GitName, "GIT_COMMITTER_NAME="+request.GitName,
		"GIT_AUTHOR_EMAIL="+request.GitEmail, "GIT_COMMITTER_EMAIL="+request.GitEmail,
		"MACHINIST_JOB_ID="+request.TicketID,
		"MACHINIST_PRESET="+request.Preset,
		"MACHINIST_BRANCH="+request.Branch,
		"MACHINIST_BASE_BRANCH="+request.BaseBranch,
		"MACHINIST_BASE_REF="+protocol.BaseRef(request.BaseBranch),
		"MACHINIST_DIR="+control,
		protocol.SaveStepEnv+"="+filepath.Join(control, protocol.SaveStepFile),
	)
	if request.ParentTicketID != "" {
		environment = append(environment, "MACHINIST_PARENT_JOB_ID="+request.ParentTicketID)
	}
	if request.MergeSHA != "" {
		environment = append(environment, "MACHINIST_MERGE_SHA="+request.MergeSHA)
	}
	environment = withScriptsOnPath(environment, control)
	for _, name := range slices.Sorted(maps.Keys(request.Vars)) {
		if !varName.MatchString(name) {
			return nil, fmt.Errorf("invalid var name %q", name)
		}
		environment = append(environment, "MACHINIST_"+strings.ToUpper(name)+"="+request.Vars[name])
	}
	for _, name := range slices.Sorted(maps.Keys(request.Inputs)) {
		if !varName.MatchString(name) || name == "repo" {
			return nil, fmt.Errorf("invalid input name %q", name)
		}
		value := request.Inputs[name]
		if strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("invalid input value for %q: contains NUL byte", name)
		}
		environment = append(environment, "MACHINIST_INPUT_"+strings.ToUpper(name)+"="+value)
	}
	if request.Repository != "" {
		github, err := githubauth.GitHubEnvironment(options.GitHubToken, request.Repository)
		if err != nil {
			return nil, err
		}
		environment = append(environment, github...)
	}
	return environment, nil
}

// RunSteps runs the steps of a request in order in a prepared workspace. Each
// step is a new process, and only the workspace carries over. The run ends at
// the first step that exits non-zero or times out. No step can wait for a
// person. The run timeout covers all steps together.
func RunSteps(ctx context.Context, request RunRequest, workspace Workspace, dataDirectory string) RunResult {
	if !ValidRunID(request.RunID) {
		return RunResult{State: StateFailed, Error: fmt.Sprintf("invalid run ID %q", request.RunID)}
	}
	if len(request.Steps) == 0 {
		return RunResult{State: StateFailed, Error: "the preset has no steps"}
	}
	runDirectory := filepath.Join(dataDirectory, "runs", request.RunID)
	if err := createDurableDirectory(runDirectory); err != nil {
		return RunResult{State: StateFailed, Error: fmt.Sprintf("create run directory: %v", err)}
	}
	// Every step appends to one event log, so the sequence numbers stay
	// continuous for the whole run.
	keeper, environment, err := newTokenKeeper(request, runDirectory, workspace.Environment)
	if err != nil {
		return RunResult{State: StateFailed, Error: fmt.Sprintf("keep the GitHub token: %v", err)}
	}
	workspace.Environment = environment
	logSteps := len(request.Steps)
	if request.OnFailure != nil {
		logSteps++
	}
	log, err := newEventLogForSteps(filepath.Join(runDirectory, "events.jsonl"), logSteps)
	if err != nil {
		return RunResult{State: StateFailed, Error: err.Error()}
	}

	output := RunResult{State: StateSucceeded}
	results := make([]protocol.StageResult, len(request.Steps))
	for index, step := range request.Steps {
		kind := "step"
		switch {
		case step.Gate != nil:
			kind = "gate"
		case step.Trigger != nil:
			kind = "trigger"
		}
		results[index] = protocol.StageResult{Name: step.Name, Kind: kind, State: protocol.StageSkipped}
	}
	resumeIdx := -1
	checkoutIdx := -1
	if request.ResumeFromStep != "" {
		resumeIdx = stepIndex(request.Steps, request.ResumeFromStep)
		if resumeIdx < 0 {
			_ = log.close()
			return RunResult{State: StateFailed, Error: fmt.Sprintf("resume step %q is not in the preset", request.ResumeFromStep), Stages: results}
		}
		checkoutIdx = stepIndex(request.Steps, "checkout")
	}
	restored := false
	// A run has a deadline only when its pipeline or the server sets one.
	var deadline time.Time
	if request.TimeoutMillis > 0 {
		deadline = time.Now().Add(time.Duration(request.TimeoutMillis) * time.Millisecond)
	}
	// ran says a step of this run has finished, so the state it saved is this
	// run's own and the run may park before the next one.
	ran := false
	for index, step := range request.Steps {
		if resumeIdx >= 0 && index < resumeIdx && index != checkoutIdx {
			results[index].Outcome = protocol.StageOutcomeResumed
			continue
		}
		if ran {
			if cp := parkBefore(runDirectory, step.Name); cp != nil {
				// The fleet is paused, or the runner is stopping: stop here, between steps,
				// with the state the last step saved. The control plane treats
				// a run its runner stopped as interrupted, and its job resumes
				// from this step once the fleet takes work again.
				_ = log.appendOutput("stdout", []byte("machinist: the runner is stopping or the fleet is paused; stopping before "+step.Name+", which the job resumes from\n"))
				output.State = StateCancelled
				output.FailedStep = step.Name
				output.Error = "paused before step " + step.Name
				output.Checkpoint = cp
				break
			}
		}
		if resumeIdx >= 0 && index == resumeIdx && !restored {
			if restoreErr := restoreCheckpoint(ctx, workspace, request.Checkpoint, log); restoreErr != nil {
				output.State = StateFailed
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("restore checkpoint: %v", restoreErr)
				break
			}
			restored = true
		}
		if step.Gate != nil {
			entry := &results[index]
			if errors.Is(ctx.Err(), context.Canceled) {
				entry.State = string(StateCancelled)
				entry.Error = "run cancelled"
				output.State = StateCancelled
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
				break
			}
			_ = log.append("step.started", "", "name="+step.Name)
			var details string
			var extraFiles []string
			if step.Gate.Details != "" {
				if !protocol.ValidControlFileName(step.Gate.Details) {
					entry.State = string(StateFailed)
					entry.Error = fmt.Sprintf("invalid gate details filename %q", step.Gate.Details)
					output.State = StateFailed
					output.FailedStep = step.Name
					output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
					break
				}
				var readErr error
				details, readErr = readControlFile(workspace.Control, step.Gate.Details)
				if readErr != nil {
					entry.State = string(StateFailed)
					entry.Error = fmt.Sprintf("read gate details %s: %v", step.Gate.Details, readErr)
					output.State = StateFailed
					output.FailedStep = step.Name
					output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
					break
				}
				extraFiles = append(extraFiles, step.Gate.Details)
			}
			cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step.Name, extraFiles...)
			if cpErr != nil {
				entry.State = string(StateFailed)
				if errors.Is(cpErr, errCheckpointTooLarge) {
					entry.Error = fmt.Sprintf("cannot pause at gate %s: workspace checkpoint exceeds the %d MiB limit (%v)", step.Name, protocol.MaxCheckpointBytes>>20, cpErr)
				} else {
					entry.Error = fmt.Sprintf("cannot pause at gate %s: capture workspace checkpoint: %v", step.Name, cpErr)
				}
				output.State = StateFailed
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
				break
			}
			entry.State = protocol.StageWaiting
			output.State = StateWaiting
			output.GateStep = step.Name
			output.GateDetails = details
			output.Checkpoint = cp
			break
		}
		if step.Trigger != nil {
			entry := &results[index]
			if errors.Is(ctx.Err(), context.Canceled) {
				entry.State = string(StateCancelled)
				entry.Error = "run cancelled"
				output.State = StateCancelled
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
				break
			}
			_ = log.append("step.started", "", "name="+step.Name)
			intent := fmt.Sprintf("Trigger preset %s", step.Trigger.Preset)
			if len(step.Trigger.Vars) > 0 {
				parts := make([]string, 0, len(step.Trigger.Vars))
				for _, k := range slices.Sorted(maps.Keys(step.Trigger.Vars)) {
					parts = append(parts, fmt.Sprintf("%s=%s", k, step.Trigger.Vars[k]))
				}
				intent += " (" + strings.Join(parts, ", ") + ")"
			}
			_ = log.appendOutput("stdout", []byte(intent+"\n"))
			_ = log.append("step.trigger", "", intent)
			var vars map[string]string
			if len(step.Trigger.Vars) > 0 {
				vars = maps.Clone(step.Trigger.Vars)
			}
			output.Triggers = append(output.Triggers, protocol.TriggerRequest{
				Step:   step.Name,
				Preset: step.Trigger.Preset,
				Vars:   vars,
			})
			entry.State = string(StateSucceeded)
			continue
		}
		workspace.Environment = freshToken(ctx, request, workspace.Environment)
		keeper.started(workspace.Environment)
		beforeResult, _ := readControlFile(workspace.Control, "result.md")
		stderr := &lastLine{}
		refreshing, stopRefreshing := context.WithCancel(ctx)
		go keeper.keepFresh(refreshing)
		stepCtx, stopStep := context.WithCancel(ctx)
		saves := watchStepSaves(stepCtx, stopStep, request, workspace, runDirectory, index, log)
		result, err := runStep(stepCtx, request, step, workspace, dataDirectory, log, deadline, stderr)
		stopStep()
		parked := <-saves
		stopRefreshing()
		if result.State == "" {
			result.State = StateFailed
		}
		entry := &results[index]
		entry.State = string(result.State)
		entry.DurationMillis = result.DurationMillis
		stepUsage(workspace.Control, entry)
		if parked != nil && result.State == StateCancelled && ctx.Err() == nil {
			// The runner is stopping, or the fleet is paused, and the step had just saved
			// its state: its job resumes in this step, from there.
			entry.Error = "paused where the step last saved its state"
			output.State = StateCancelled
			output.FailedStep = step.Name
			output.Error = "paused in step " + step.Name + ", where it last saved its state"
			output.Checkpoint = parked
			break
		}
		if result.State != StateSucceeded {
			output.State = result.State
			output.FailedStep = step.Name
			if err != nil {
				entry.Error = err.Error()
			}
			// A failed step's own last word on stderr is usually why it failed.
			if said := stderr.String(); said != "" && result.State == StateFailed {
				entry.Error = strings.TrimPrefix(entry.Error+": "+said, ": ")
			}
			output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
			// Keep an explanation the failing step left in result.md.
			if result.State == StateFailed || result.State == StateTimedOut {
				summary := ""
				if said, readErr := readControlFile(workspace.Control, "result.md"); readErr == nil && said != "" && said != beforeResult {
					summary = said
					output.Report = &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: summary, FailedStep: step.Name}
				}
				// The hook runs before the checkpoint, so what it leaves for a
				// retry (a control file) is restored with the workspace.
				if request.OnFailure != nil && ctx.Err() == nil {
					output.Doctor = runOnFailure(ctx, request, workspace, dataDirectory, log, failure{
						Step:     step.Name,
						State:    string(result.State),
						Error:    entry.Error,
						Summary:  summary,
						Stages:   results[:index+1],
						Resuming: request.ResumeFromStep,
					})
				}
				if canCheckpointStep(request.Steps, index) {
					cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step.Name)
					if cpErr == nil {
						output.Checkpoint = cp
					} else {
						// No checkpoint means no retry from this step: say why,
						// where a person and the doctor will see it.
						_ = log.append("checkpoint.failed", "", step.Name+": "+cpErr.Error())
						_ = log.appendOutput("stderr", []byte("machinist: no checkpoint, so the job can't be retried from "+step.Name+": "+cpErr.Error()+"\n"))
						output.Error += "; no checkpoint: " + cpErr.Error()
					}
				}
			}
			break
		}
		// A step that finds the job has nothing left to do (the work is
		// already on main, say) ends the run here, succeeded, with its
		// reason as the summary; the steps after it are skipped.
		if finish, readErr := readControlFile(workspace.Control, protocol.FinishFile); readErr == nil && strings.TrimSpace(finish) != "" {
			output.Report = &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: strings.TrimSpace(finish)}
			_ = os.Remove(filepath.Join(workspace.Control, protocol.FinishFile))
			break
		}
		if resumeIdx >= 0 && index == checkoutIdx && index < resumeIdx && !restored {
			if restoreErr := restoreCheckpoint(ctx, workspace, request.Checkpoint, log); restoreErr != nil {
				output.State = StateFailed
				output.FailedStep = request.Steps[resumeIdx].Name
				output.Error = fmt.Sprintf("restore checkpoint: %v", restoreErr)
				break
			}
			restored = true
			// The resumed state is where the run stands now.
			saveStepCheckpoint(request, workspace, runDirectory, resumeIdx-1, log)
			continue
		}
		saveStepCheckpoint(request, workspace, runDirectory, index, log)
		ran = true
	}
	if output.State == StateSucceeded && output.Report == nil {
		output.Report, err = finalReport(workspace.Control)
		if err != nil {
			output.State, output.Error = StateFailed, err.Error()
		}
	}
	if output.State == StateSucceeded {
		var refused string
		output.Backlog, refused = readBacklog(workspace.Control)
		if refused != "" {
			// Never silent again: from 14 Dec the board kept a day-old
			// backlog while every newer one was dropped unsaid.
			_ = log.appendOutput("stderr", []byte("machinist: the jobs board keeps its last backlog: "+refused+"\n"))
		}
	}
	if err := log.close(); err != nil && output.Error == "" {
		output.Error = err.Error()
	}
	output.Stages = results
	output.Patch = savedPatch(workspace.Control)
	if output.State == StateSucceeded {
		output.Ship = handedOver(workspace.Control)
	}
	return output
}

// failure is what protocol.FailureFile tells a pipeline's on_failure hook.
type failure struct {
	Step     string                 `json:"step"`
	State    string                 `json:"state"`
	Error    string                 `json:"error,omitempty"`
	Summary  string                 `json:"summary,omitempty"`
	Stages   []protocol.StageResult `json:"stages,omitempty"`
	Resuming string                 `json:"resumed_from,omitempty"`
}

// runOnFailure runs the pipeline's on_failure hook after a step failed, with
// the failure in protocol.FailureFile, and returns what it left in
// protocol.DoctorFile. The hook has its own timeout, apart from the run's,
// so a step that used up the run's time can still be explained. Its exit
// status and output change nothing about the run.
func runOnFailure(ctx context.Context, request RunRequest, workspace Workspace, dataDirectory string, log *eventLog, failed failure) json.RawMessage {
	hook := *request.OnFailure
	_ = os.Remove(filepath.Join(workspace.Control, protocol.DoctorFile))
	body, err := json.Marshal(failed)
	if err != nil {
		return nil
	}
	if err := os.WriteFile(filepath.Join(workspace.Control, protocol.FailureFile), body, 0o600); err != nil {
		return nil
	}
	if hook.TimeoutMillis <= 0 {
		hook.TimeoutMillis = defaultOnFailureTimeout.Milliseconds()
	}
	// The hook runs after the run's own time is spent, so it keeps its own
	// limit and not the run's deadline.
	if _, err := runStep(ctx, request, hook, workspace, dataDirectory, log, time.Time{}, io.Discard); err != nil {
		_ = log.appendOutput("stderr", []byte("on_failure: "+err.Error()+"\n"))
	}
	return leftDoctor(workspace.Control)
}

// defaultOnFailureTimeout bounds a hook whose request carries no timeout.
const defaultOnFailureTimeout = 20 * time.Minute

// leftDoctor is the JSON object the hook left in protocol.DoctorFile, or nil.
func leftDoctor(control string) json.RawMessage {
	body, err := readControlFile(control, protocol.DoctorFile)
	if err != nil || body == "" || len(body) > protocol.MaxControlFileBytes {
		return nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &object) != nil {
		return nil
	}
	return json.RawMessage(body)
}

// leftBacklog is the backlog a step left in protocol.BacklogFile, or nil. A
// file that is not a JSON object, or is too large, leaves none.
func leftBacklog(control string) json.RawMessage {
	backlog, _ := readBacklog(control)
	return backlog
}

// readBacklog is leftBacklog, with why a file that is there was refused.
func readBacklog(control string) (json.RawMessage, string) {
	body, err := readControlFileUpTo(control, protocol.BacklogFile, protocol.MaxBacklogBytes)
	if err != nil {
		return nil, err.Error()
	}
	if body == "" {
		return nil, ""
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &object) != nil {
		return nil, protocol.BacklogFile + " is not a JSON object"
	}
	return json.RawMessage(body), ""
}

// handedOver is the pull request a step handed to the control plane in
// protocol.ShipFile, or nil. A file that is not valid hands over nothing, so
// the pull request stays open for a person.
func handedOver(control string) *protocol.Ship {
	body, err := readControlFile(control, protocol.ShipFile)
	if err != nil || body == "" {
		return nil
	}
	var request protocol.Ship
	if json.Unmarshal([]byte(body), &request) != nil {
		return nil
	}
	return &request
}

// savedPatch is the change a step saved in the control directory because it
// could not push it, or nil. The workspace is removed after the run, so this is
// the only copy. A patch over protocol.MaxPatchBytes, or one that is not a
// regular file, is not kept.
func savedPatch(control string) []byte {
	path := filepath.Join(control, protocol.PatchFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > protocol.MaxPatchBytes {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil || len(body) > protocol.MaxPatchBytes {
		return nil
	}
	return body
}

// stepUsage reads what the step's agent reported, which machinist agent
// leaves in the control directory: its tokens and cost, and the agent,
// harness and model that ran. It removes the file so the next step starts
// without it. A missing or unreadable file reports none.
func stepUsage(control string, entry *protocol.StageResult) {
	body, err := readControlFile(control, harness.UsageFile)
	_ = os.Remove(filepath.Join(control, harness.UsageFile))
	if err != nil || body == "" {
		return
	}
	var usage harness.Usage
	if json.Unmarshal([]byte(body), &usage) != nil {
		return
	}
	entry.Agents, entry.CreditPool = usage.Agents, usage.CreditPool
	if usage.Tokens < 0 || usage.Cost < 0 || (usage.Tokens == 0 && usage.Cost == 0) {
		return
	}
	entry.Tokens, entry.CostUnknown = &usage.Tokens, usage.CostUnknown
	// A harness that reports no cost leaves it unknown, not free.
	if usage.Cost > 0 || !usage.CostUnknown {
		entry.Cost = &usage.Cost
	}
}

// finalReport is the run's result: result.md, or a plain summary.
func finalReport(directory string) (*protocol.Report, error) {
	summary, err := readControlFile(directory, "result.md")
	if err != nil {
		return nil, err
	}
	if summary == "" {
		summary = defaultSummary
	}
	return &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: summary}, nil
}

// readControlFile reads a file a step left for Machinist. A missing file is empty.
func readControlFile(directory, name string) (string, error) {
	return readControlFileUpTo(directory, name, maxControlFile)
}

// readControlFileUpTo is readControlFile with its own size limit.
func readControlFileUpTo(directory, name string, limit int64) (string, error) {
	path := filepath.Join(directory, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() > limit {
		return "", fmt.Errorf("%s is larger than %d bytes", name, limit)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

// runStep starts one step with sh -c and waits for it. The step gets the
// prompt on stdin too, so a command such as claude -p can read it there.
// freshToken swaps a new GitHub token into the step environment, when the
// run's token came from the control plane and it can make another. If it
// cannot, the step keeps the token it had, which may still be valid.
func freshToken(ctx context.Context, request RunRequest, environment []string) []string {
	if request.GitHubToken == "" || request.RefreshToken == nil {
		return environment
	}
	token, err := request.RefreshToken(ctx)
	if err != nil || token == "" || strings.ContainsAny(token, "\r\n\x00") {
		return environment
	}
	fresh := make([]string, len(environment))
	for index, entry := range environment {
		switch {
		case strings.HasPrefix(entry, "GH_TOKEN="):
			entry = "GH_TOKEN=" + token
		case strings.HasPrefix(entry, "GITHUB_TOKEN="):
			entry = "GITHUB_TOKEN=" + token
		}
		fresh[index] = entry
	}
	return fresh
}

// stepOverrideEnvironment builds a step's environment from the workspace base,
// replacing any inherited MACHINIST_HARNESS or MACHINIST_MODEL with the step's
// own overrides (or omitting them when unset), and saying whether turbo mode
// is on. A step keeps what it started with.
func stepOverrideEnvironment(base []string, step Step, turbo bool) []string {
	env := make([]string, 0, len(base)+3)
	for _, entry := range base {
		if strings.HasPrefix(entry, "MACHINIST_HARNESS=") || strings.HasPrefix(entry, "MACHINIST_MODEL=") || strings.HasPrefix(entry, harness.TurboEnv+"=") {
			continue
		}
		env = append(env, entry)
	}
	if step.Harness != "" {
		env = append(env, "MACHINIST_HARNESS="+step.Harness)
	}
	if step.Model != "" {
		env = append(env, "MACHINIST_MODEL="+step.Model)
	}
	if turbo {
		env = append(env, harness.TurboEnv+"=1")
	}
	return env
}

// runStep runs one command step. Its time limit is the earlier of its own
// timeout and the run's deadline; with neither (a zero deadline means the run
// has none) it runs until it finishes. The idle watchdog applies either way.
func runStep(ctx context.Context, request RunRequest, step Step, workspace Workspace, dataDirectory string, log *eventLog, deadline time.Time, stderr io.Writer) (Result, error) {
	var timeout time.Duration
	if !deadline.IsZero() {
		timeout = time.Until(deadline)
		if timeout <= 0 {
			return Result{State: StateTimedOut}, errors.New("the run timed out before this step started")
		}
	}
	if step.TimeoutMillis > 0 {
		own := time.Duration(step.TimeoutMillis) * time.Millisecond
		if timeout == 0 || own < timeout {
			timeout = own
		}
	}
	idle := DefaultIdleTimeout
	if step.IdleTimeoutMillis > 0 {
		idle = time.Duration(step.IdleTimeoutMillis) * time.Millisecond
	}
	if timeout > 0 && idle >= timeout {
		idle = 0
	}
	if err := log.append("step.started", "", "name="+step.Name); err != nil {
		return Result{}, err
	}
	return Execute(ctx, Options{
		Environment:   stepOverrideEnvironment(workspace.Environment, step, request.turbo()),
		Prompt:        request.Prompt,
		RunID:         request.RunID,
		Command:       Command{Name: step.Name, Args: []string{"sh", "-e", "-c", step.Run}, Timeout: timeout, IdleTimeout: idle},
		Directory:     workspace.Directory,
		DataDirectory: dataDirectory,
		Stdout:        io.Discard,
		Stderr:        stderr,
		log:           log,
	})
}

const (
	// lastLineKept is how much of a step's stderr is kept to find its last line.
	lastLineKept = 4096
	// lastLineShown caps the last line a failed step's error carries.
	lastLineShown = 300
)

// lastLine keeps the end of what a step writes, so a failed step's error can
// carry the last line it wrote.
type lastLine struct {
	mu   sync.Mutex
	tail []byte
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tail = append(l.tail, p...)
	if extra := len(l.tail) - lastLineKept; extra > 0 {
		l.tail = append(l.tail[:0], l.tail[extra:]...)
	}
	return len(p), nil
}

// String is the last line that is not blank, or "" when there is none. A long
// line keeps its end, where a message usually says what went wrong.
func (l *lastLine) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := strings.TrimRight(string(l.tail), " \t\r\n")
	if index := strings.LastIndexByte(text, '\n'); index >= 0 {
		text = text[index+1:]
	}
	text = strings.TrimSpace(text)
	if len(text) > lastLineShown {
		text = "…" + strings.ToValidUTF8(text[len(text)-lastLineShown:], "")
	}
	return text
}

// parkBefore says whether the run should stop before step: its runner has
// been asked to park it (protocol.ParkFile), and the state the last step
// saved resumes from step. It returns that state, or nil to run the step: a
// run whose state after its last step wasn't saved goes on rather than lose
// the step's work.
func parkBefore(runDirectory, step string) *protocol.Checkpoint {
	if _, err := os.Stat(filepath.Join(runDirectory, protocol.ParkFile)); err != nil {
		return nil
	}
	cp, err := ReadStepCheckpoint(runDirectory)
	if err != nil || cp == nil || cp.FailedStep != step {
		return nil
	}
	return cp
}
