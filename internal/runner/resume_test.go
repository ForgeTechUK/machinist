package runner

import (
	"path/filepath"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

// A run resumed from a gate by a call with a payload has the payload in
// resume.json in its control directory, for that run only: the next gate's
// checkpoint leaves it out.
func TestAResumedRunReadsTheCallsPayloadFromItsControlDirectory(t *testing.T) {
	data := t.TempDir()
	request := RunRequest{
		RunID:         "run_abcdef0123456789abcdef01",
		TicketID:      "t_queue",
		Preset:        "ship",
		Branch:        "machinist/t_queue",
		Prompt:        "Ship it",
		TimeoutMillis: 30_000,
		GitName:       "bot",
		GitEmail:      "bot@example.com",
		Steps: []Step{
			{Name: "publish", Run: `test ! -e "$MACHINIST_DIR/resume.json"`},
			{Name: "queue", Gate: &Gate{Message: "Waiting for the merge queue"}},
			{Name: "fix-1", Run: `cp "$MACHINIST_DIR/` + protocol.ResumeFile + `" "$MACHINIST_DIR/failures.json"`},
			{Name: "queue-2", Gate: &Gate{Message: "Waiting again"}},
			{Name: "last", Run: "true"},
		},
	}
	start := func(request RunRequest) RunResult {
		t.Helper()
		root := t.TempDir()
		workspace, err := PrepareWorkspace(WorkspaceOptions{Request: request, Root: root, Home: filepath.Join(root, "home")})
		if err != nil {
			t.Fatalf("PrepareWorkspace: %v", err)
		}
		return RunSteps(t.Context(), request, workspace, data)
	}

	first := start(request)
	if first.State != StateWaiting || first.GateStep != "queue" {
		t.Fatalf("first run = %+v", first)
	}

	payload := `{"failed":["TestFlaky"],"batch":12}`
	resumed := request
	resumed.RunID = "run_fedcba9876543210fedcba98"
	resumed.ResumeFromStep = "fix-1"
	resumed.Checkpoint = first.Checkpoint
	resumed.Resume = payload
	second := start(resumed)
	if second.State != StateWaiting || second.GateStep != "queue-2" {
		t.Fatalf("resumed run = %+v (error %q)", second, second.Error)
	}
	files := second.Checkpoint.ControlFiles
	if files["failures.json"] != payload {
		t.Fatalf("fix-1 read %q, want the payload", files["failures.json"])
	}
	if _, kept := files[protocol.ResumeFile]; kept {
		t.Fatalf("checkpoint kept %s: %v", protocol.ResumeFile, files)
	}
}
