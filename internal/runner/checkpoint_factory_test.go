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
// scripts, a name and a body no checkpoint can keep.
func TestCheckpointLeavesOutPythonsBytecodeCache(t *testing.T) {
	control := t.TempDir()
	writeControl(t, control, "scripts/__pycache__/forge_publish.cpython-312.pyc", "\x00\xff")
	writeControl(t, control, "scripts/stale.pyc", "\x00\xff")
	writeControl(t, control, "scripts/gates.py", "print(1)\n")
	files, err := readCheckpointControlFiles(control)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files["scripts/gates.py"] != "print(1)\n" {
		t.Fatalf("the checkpoint kept %v, want only scripts/gates.py", files)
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
