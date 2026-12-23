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

func TestRerunFromStepHTTP(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name: "default",
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "implement", Run: "true"},
					{Name: "review", Run: "true"},
					{Name: "publish", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}
	f.server.factory = loaded
	f.server.engine.Factory = loaded

	ticket := f.assign(t, "resume-1")
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run1, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run1 == nil {
		t.Fatalf("run1 = %+v, err = %v", run1, err)
	}

	// Complete run1 as failed at review with a checkpoint.
	completion := protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step review: exit 1",
		FailedStep: "review",
		Checkpoint: &protocol.Checkpoint{
			FailedStep:   "review",
			HeadSHA:      "1111111",
			Patch:        []byte("patch-data"),
			ControlFiles: map[string]string{"assumptions.md": "kept\n"},
		},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded"},
			{Name: "implement", Kind: "step", State: "succeeded"},
			{Name: "review", Kind: "step", State: "failed", Error: "exit 1"},
			{Name: "publish", Kind: "step", State: protocol.StageSkipped},
		},
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run1.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete status = %d: %s", resp.StatusCode, body)
	}

	// Ticket detail exposes failed_step and checkpoint=true on the run.
	resp, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get ticket status = %d: %s", resp.StatusCode, body)
	}
	var detail struct {
		Runs []tickets.Run `json:"runs"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Runs) != 1 || detail.Runs[0].FailedStep != "review" || !detail.Runs[0].Checkpoint {
		t.Fatalf("runs = %+v", detail.Runs)
	}

	rerunPath := "/api/v1/tickets/" + ticket.ID + "/rerun"

	// Invalid from_step values return 400 Bad Request.
	for _, tc := range []struct {
		step string
		want string
	}{
		{"checkout", "cannot resume from step"},
		{"nonexistent", "is not in pipeline"},
		{"publish", "after failed step"},
	} {
		resp, body := f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": tc.step})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), tc.want) {
			t.Fatalf("from_step=%q: status=%d body=%s", tc.step, resp.StatusCode, body)
		}
	}

	// Valid from_step="review" succeeds and queues a resumed run carrying the checkpoint.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "review", "note": "Use the agent-tables guest."})
	if resp.StatusCode != http.StatusOK || decodeTicket(t, body).State != tickets.StateWorking {
		t.Fatalf("rerun from_step status = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run2, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run2 == nil {
		t.Fatalf("run2 = %+v, err = %v", run2, err)
	}
	if !strings.Contains(run2.Prompt, "Use the agent-tables guest.") {
		t.Fatalf("prompt = %q, want the rerun's note", run2.Prompt)
	}
	if run2.ResumeFromStep != "review" || run2.Checkpoint == nil || string(run2.Checkpoint.Patch) != "patch-data" {
		t.Fatalf("run2 = %+v", run2)
	}

	// A run that fails at checkout saves no checkpoint of its own.
	failAtCheckout := func(runID string) {
		t.Helper()
		if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+runID+"/complete", f.token, protocol.Completion{
			State:      tickets.RunFailed,
			Error:      "step checkout: exit 1",
			FailedStep: "checkout",
		}); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("complete %s status = %d: %s", runID, resp.StatusCode, body)
		}
	}
	assign := func() *runner.RunRequest {
		t.Helper()
		if err := f.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		run, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
		if err != nil || run == nil {
			t.Fatalf("run = %+v, err = %v", run, err)
		}
		return run
	}
	failAtCheckout(run2.RunID)

	// It keeps the one it was resuming from, so from_step still works.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "review"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rerun from_step after a failed checkout = %d: %s", resp.StatusCode, body)
	}
	run3 := assign()
	if run3.ResumeFromStep != "review" || run3.Checkpoint == nil || string(run3.Checkpoint.Patch) != "patch-data" {
		t.Fatalf("run3 = %+v, want the checkpoint run2 was given", run3)
	}
	failAtCheckout(run3.RunID)

	// Calling POST /rerun with NO body preserves full-from-start rerun behavior.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, nil)
	if resp.StatusCode != http.StatusOK || decodeTicket(t, body).State != tickets.StateWorking {
		t.Fatalf("full rerun status = %d: %s", resp.StatusCode, body)
	}

	// A run from the start that fails at checkout has no checkpoint at all.
	run4 := assign()
	if run4.ResumeFromStep != "" || run4.Checkpoint != nil {
		t.Fatalf("run4 = %+v, want a run from the start", run4)
	}
	failAtCheckout(run4.RunID)
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "review"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "checkpoint") {
		t.Fatalf("expected 400 without checkpoint, got %d: %s", resp.StatusCode, body)
	}
}

func TestRerunWhileWaitingReturnsConflict(t *testing.T) {
	f := newFixture(t)
	ticket := f.assign(t, "waiting-rerun")
	if _, _, err := f.store.Apply(t.Context(), ticket.ID, tickets.StateWorking, tickets.Transition{
		State: tickets.StateWaiting,
		Gate:  &tickets.Gate{Step: "approve", Message: "Proceed?"},
	}); err != nil {
		t.Fatal(err)
	}

	rerunPath := "/api/v1/tickets/" + ticket.ID + "/rerun"
	if resp, body := f.call(t, http.MethodPost, rerunPath, f.token, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("full rerun while waiting: status=%d body=%s, want 409", resp.StatusCode, body)
	}
	if resp, body := f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "implement"}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("rerun from_step while waiting: status=%d body=%s, want 409", resp.StatusCode, body)
	}
}

// A fleet paused in mode "steps" tells each runner, on its heartbeat, to park
// its runs at the end of the current step. A run that stops there reports
// itself cancelled with the state its last step saved; its job stays working
// and, once the pause is lifted, resumes from the step it stopped before.
func TestAFleetPausedAtStepEndParksRunsAndResumesThem(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {Name: "default", Steps: []runner.Step{{Name: "checkout", Run: "true"}, {Name: "implement", Run: "true"}, {Name: "review", Run: "true"}}},
		},
		Files: map[string]string{},
	}
	f.server.factory = loaded
	f.server.engine.Factory = loaded
	ticket := f.assign(t, "park-1")
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run1, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run1 == nil {
		t.Fatalf("run1 = %+v, err = %v", run1, err)
	}
	beat := func() protocol.HeartbeatResponse {
		t.Helper()
		resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run1.RunID+"/heartbeat", f.token, struct{}{})
		var got protocol.HeartbeatResponse
		if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &got) != nil {
			t.Fatalf("heartbeat = %d: %s", resp.StatusCode, body)
		}
		return got
	}
	operator := f.newToken(t, "alice", tickets.RoleOperator)
	pause := func(mode string) (*http.Response, []byte) {
		return f.call(t, http.MethodPut, "/api/v1/fleet/pause", operator, map[string]string{"reason": "deploy", "mode": mode})
	}
	if resp, body := pause("later"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("pause with an unknown mode = %d: %s", resp.StatusCode, body)
	}
	if resp, body := pause(""); resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"mode":"runs"`) {
		t.Fatalf("pause = %d: %s", resp.StatusCode, body)
	}
	if beat().Park {
		t.Fatal("a pause of new runs parked a run going")
	}
	if resp, body := pause("steps"); resp.StatusCode != http.StatusOK {
		t.Fatalf("pause at step end = %d: %s", resp.StatusCode, body)
	}
	if got := beat(); !got.Park || got.Cancel {
		t.Fatalf("heartbeat while paused at step end = %+v, want park", got)
	}

	// The runner stops the run before review, with the state implement saved.
	parked := protocol.Completion{
		State:      tickets.RunCancelled,
		Error:      "paused before step review",
		FailedStep: "review",
		Checkpoint: &protocol.Checkpoint{FailedStep: "review", HeadSHA: "2222222", ControlFiles: map[string]string{"plan.md": "kept\n"}},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded"},
			{Name: "implement", Kind: "step", State: "succeeded"},
			{Name: "review", Kind: "step", State: protocol.StageSkipped},
		},
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run1.RunID+"/complete", f.token, parked); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = %d: %s", resp.StatusCode, body)
	}
	if got, err := f.store.Ticket(t.Context(), ticket.ID); err != nil || got.State != tickets.StateWorking {
		t.Fatalf("ticket = %+v, err = %v; want it still working", got, err)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	poll := protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, poll); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("poll while paused = %d: %s", resp.StatusCode, body)
	}

	if resp, body := f.call(t, http.MethodDelete, "/api/v1/fleet/pause", operator, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resume = %d: %s", resp.StatusCode, body)
	}
	resp, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, poll)
	var run2 runner.RunRequest
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &run2) != nil {
		t.Fatalf("poll after resuming = %d: %s", resp.StatusCode, body)
	}
	if run2.ResumeFromStep != "review" || run2.Checkpoint == nil || run2.Checkpoint.HeadSHA != "2222222" || run2.Checkpoint.ControlFiles["plan.md"] != "kept\n" {
		t.Fatalf("run2 = %+v, want it to resume from review with the parked state", run2)
	}
}
