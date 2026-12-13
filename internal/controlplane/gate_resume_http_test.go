package controlplane

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

// queueFactory is a factory pipeline that hands its pull request to a merge
// queue and waits at a queue gate only the queue resumes.
func queueFactory() *factory.Factory {
	return &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name: "default",
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "publish", Run: "true"},
					{Name: "queue", Gate: &runner.Gate{
						Message:   "Waiting for the merge queue",
						ResumeOn:  map[string]string{"queue:failed": "fix-1"},
						NoApprove: true,
					}},
					{Name: "conflict-1", Run: "true"},
					{Name: "fix-1", Run: "true"},
					{Name: "queue-2", Gate: &runner.Gate{Message: "Waiting for the merge queue, after a fix", NoApprove: true}},
					{Name: "last", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}
}

// useFactory makes loaded the factory of both the server and its engine.
func (f *fixture) useFactory(loaded *factory.Factory) {
	f.server.factory = loaded
	f.server.engine.Factory = loaded
}

// pauseAt runs a new job and completes its run waiting at gateStep, with a
// checkpoint to resume from.
func pauseAt(t *testing.T, f *fixture, key, gateStep string) tickets.Ticket {
	t.Helper()
	created := f.run(t, key)
	if _, err := f.store.QueueRun(t.Context(), created.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	runReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || runReq == nil || runReq.TicketID != created.ID {
		t.Fatalf("assign = %+v (want ticket %s), err = %v", runReq, created.ID, err)
	}
	completion := protocol.Completion{
		State:    tickets.RunWaiting,
		GateStep: gateStep,
		Checkpoint: &protocol.Checkpoint{
			FailedStep: gateStep,
			HeadSHA:    "1111111",
			BaseRef:    "origin/main",
			BaseSHA:    "0000000",
			Patch:      []byte("patch"),
		},
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+runReq.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete waiting status = %d: %s", resp.StatusCode, body)
	}
	waiting, err := f.store.Ticket(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if waiting.State != tickets.StateWaiting || waiting.Gate == nil || waiting.Gate.Step != gateStep {
		t.Fatalf("job = %+v, want waiting at %s", waiting, gateStep)
	}
	return waiting
}

func errorMessage(t *testing.T, body []byte) string {
	t.Helper()
	var decoded struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode error body %s: %v", body, err)
	}
	return decoded.Error
}

func TestApproveIsRefusedAtAGateThatSaysApproveFalse(t *testing.T) {
	f := newFixture(t)
	f.useFactory(queueFactory())
	waiting := pauseAt(t, f, "queue-approve", "queue")

	for _, path := range []string{
		"/api/v1/tickets/" + waiting.ID + "/approve",
		"/machinist/jobs/" + waiting.ID + "/approve",
	} {
		resp, body := f.call(t, http.MethodPost, path, f.token, map[string]string{"reason": "looks fine"})
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("%s = %d: %s, want 409", path, resp.StatusCode, body)
		}
		if message := errorMessage(t, body); !strings.Contains(message, `gate "queue" does not take a person's approval`) {
			t.Fatalf("%s error = %q", path, message)
		}
	}
	if res := f.mcpTool(t, f.token, "approve_job", map[string]any{"id": waiting.ID}); !res.IsError || !strings.Contains(res.Content[0].Text, "does not take a person's approval") {
		t.Fatalf("MCP approve_job = %+v, want refused", res)
	}
	after, err := f.store.Ticket(t.Context(), waiting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != tickets.StateWaiting || after.Gate == nil || after.Gate.Step != "queue" {
		t.Fatalf("job after refused approvals = %+v, want still waiting at queue", after)
	}

	// Deny still ends the job: a person can always stop it.
	resp, body := f.call(t, http.MethodPost, "/machinist/jobs/"+waiting.ID+"/deny", f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("deny = %d: %s", resp.StatusCode, body)
	}
}
