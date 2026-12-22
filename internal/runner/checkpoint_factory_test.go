package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func writeControl(t *testing.T, control, name, body string) {
	t.Helper()
	path := filepath.Join(control, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A pipeline's steps pass state in control files Machinist doesn't know by
// name (the factory's spec.json, conflict.json, red-lock-blobs/...). A step
// resumed later must find every one, or it fails on a file that silently
// wasn't saved.
func TestCheckpointKeepsEveryStateFileWhateverItsName(t *testing.T) {
	control := t.TempDir()
	for _, name := range []string{"ticket.json", "spec.json", "conflict.json", "pr-body.md", "red-lock-blobs/78b7be43"} {
		writeControl(t, control, name, `{"x":1}`)
	}
	big := strings.Repeat("y", protocol.MaxControlFileBytes+1)
	writeControl(t, control, "review.json", big)
	files, err := readCheckpointControlFiles(control)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ticket.json", "spec.json", "conflict.json", "pr-body.md", "red-lock-blobs/78b7be43"} {
		if files[name] != `{"x":1}` {
			t.Fatalf("the checkpoint has no %s: %v", name, files)
		}
	}
	if files["review.json"] != big {
		t.Fatal("the checkpoint dropped a review.json over 64 KB")
	}
}

func TestCheckpointLeavesOutMachinistsOwnAndHiddenFiles(t *testing.T) {
	control := t.TempDir()
	for _, name := range append([]string{".checks-running", ".cache/x"}, protocol.CheckpointSkipFiles...) {
		writeControl(t, control, name, "x")
	}
	writeControl(t, control, "lane.json", "{}")
	files, err := readCheckpointControlFiles(control)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files["lane.json"] != "{}" {
		t.Fatalf("the checkpoint kept %v, want only lane.json", files)
	}
}

// t_46b000bd (#3931) couldn't pause at its queue gate: Python had written
// scripts/__pycache__/forge_publish.cpython-312.pyc beside the factory's
// scripts, a name and a body no checkpoint can keep. The factory's scripts are
// now left out whole, so this checks a cache beside a step's own Python.
func TestCheckpointLeavesOutPythonsBytecodeCache(t *testing.T) {
	control := t.TempDir()
	writeControl(t, control, "tools/__pycache__/helper.cpython-312.pyc", "\x00\xff")
	writeControl(t, control, "tools/stale.pyc", "\x00\xff")
	writeControl(t, control, "tools/helper.py", "print(1)\n")
	files, err := readCheckpointControlFiles(control)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files["tools/helper.py"] != "print(1)\n" {
		t.Fatalf("the checkpoint kept %v, want only tools/helper.py", files)
	}
}

func TestCheckpointKeepsTheEndOfALongLog(t *testing.T) {
	control := t.TempDir()
	writeControl(t, control, "lint.log", strings.Repeat("a", protocol.CheckpointLogTail)+"the end\n")
	files, err := readCheckpointControlFiles(control)
	if err != nil {
		t.Fatal(err)
	}
	got := files["lint.log"]
	if !strings.HasPrefix(got, protocol.CheckpointLogCut) || !strings.HasSuffix(got, "the end\n") {
		t.Fatalf("the log's end, marked, is not what was kept: %q...", got[:80])
	}
}

func TestCheckpointRefusesAFileItCannotKeep(t *testing.T) {
	control := t.TempDir()
	writeControl(t, control, "blob.bin", "\xff\xfe\x00")
	if _, err := readCheckpointControlFiles(control); err == nil || !strings.Contains(err.Error(), "blob.bin") {
		t.Fatalf("a file that isn't text must fail the checkpoint, naming it: %v", err)
	}
}

func TestRestoreWritesStateBackInItsFolders(t *testing.T) {
	control := t.TempDir()
	cp := &protocol.Checkpoint{ControlFiles: map[string]string{"red-lock-blobs/78b7be43": "blob", "spec.json": "{}",
		"../escape": "no", "a/../../escape": "no"}}
	if err := restoreCheckpoint(t.Context(), Workspace{Control: control}, cp, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"red-lock-blobs/78b7be43": "blob", "spec.json": "{}"} {
		got, err := os.ReadFile(filepath.Join(control, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(control), "escape")); err == nil {
		t.Fatal("a checkpoint wrote outside the control directory")
	}
}

// #4109 and #3929 were rerun from revise after the fix for their bug was
// deployed, and failed the same way: the checkpoint had kept the factory's
// scripts and the restore wrote the old revise.py back over the new one.
func TestCheckpointLeavesOutTheFactorysFiles(t *testing.T) {
	control := t.TempDir()
	for _, name := range []string{"scripts/revise.py", "agents/revise.md", "prompts/ui.md"} {
		writeControl(t, control, name, "v1")
	}
	writeControl(t, control, "review.json", "{}")
	files, err := readCheckpointControlFiles(control)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files["review.json"] != "{}" {
		t.Fatalf("the checkpoint kept %v, want only review.json", files)
	}
}

// A job checkpointed on factory v1 and resumed after v2 is deployed runs v2,
// even from a checkpoint taken before the factory's files were left out.
func TestRestoreKeepsTheFactoryThisRunInstalled(t *testing.T) {
	control := t.TempDir()
	request := RunRequest{Files: map[string]string{"scripts/revise.py": "v2", "agents/revise.md": "v2"}}
	if err := writeFiles(control, request.Files); err != nil {
		t.Fatal(err)
	}
	cp := &protocol.Checkpoint{ControlFiles: map[string]string{
		"scripts/revise.py": "v1", "agents/revise.md": "v1", "prompts/old.md": "v1", "review.json": "{}",
	}}
	if err := restoreCheckpoint(t.Context(), Workspace{Control: control}, cp, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"scripts/revise.py": "v2", "agents/revise.md": "v2", "review.json": "{}"} {
		got, err := os.ReadFile(filepath.Join(control, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v, want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(control, "prompts", "old.md")); err == nil {
		t.Fatal("the restore brought back a factory file the live factory doesn't have")
	}
}

// #3911, #2007 and #3449 were answered and rerun from a step, and asked the
// same questions again: the restore wrote the checkpoint's old prompt over the
// one that held the answers.
func TestARerunFromAStepSeesTheRepliesSinceItsCheckpoint(t *testing.T) {
	workspace, err := PrepareWorkspace(WorkspaceOptions{
		Root: t.TempDir(), Home: t.TempDir(), Request: RunRequest{Prompt: "Fix it.\n\nYes, ship it."},
	})
	if err != nil {
		t.Fatal(err)
	}
	cp := &protocol.Checkpoint{ControlFiles: map[string]string{protocol.PromptFile: "Fix it.", "review.json": "{}"}}
	if err := restoreCheckpoint(t.Context(), workspace, cp, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(workspace.Control, protocol.PromptFile))
	if err != nil || string(got) != "Fix it.\n\nYes, ship it." {
		t.Fatalf("the rerun's prompt is %q, %v, want the one with the reply", got, err)
	}
}
