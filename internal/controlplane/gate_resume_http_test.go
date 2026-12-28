package controlplane

import (
	"bytes"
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

	// The job's detail says the gate takes no approval, so the page offers none.
	detailResp, detailBody := f.call(t, http.MethodGet, "/api/v1/tickets/"+waiting.ID, f.token, nil)
	if detailResp.StatusCode != http.StatusOK || !strings.Contains(string(detailBody), `"no_approve":true`) {
		t.Fatalf("detail = %d: %s, want the queue step marked no_approve", detailResp.StatusCode, detailBody)
	}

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

func TestResumeCallResumesAJobAtANamedStepWithAPayload(t *testing.T) {
	f := newFixture(t)
	var auditBuf bytes.Buffer
	f.server.auditLog = newAuditLogger(&auditBuf)
	f.useFactory(queueFactory())
	queueToken := f.newScopedToken(t, "merge-queue", tickets.ScopeRun)
	waiting := pauseAt(t, f, "queue-resume", "queue")

	payload := map[string]any{"failed": []string{"TestFlaky"}, "batch": 12}
	resp, body := f.call(t, http.MethodPost, "/machinist/jobs/"+waiting.ID+"/resume", queueToken, map[string]any{
		"step": "fix-1", "payload": payload, "reason": "batch 12 failed",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume = %d: %s", resp.StatusCode, body)
	}
	resumed := decodeJob(t, body)
	if resumed.State != JobQueued || resumed.Gate == nil || resumed.Gate.DecidedBy != "merge-queue" || resumed.Gate.Reason != "batch 12 failed" {
		t.Fatalf("resumed job = %+v gate %+v", resumed, resumed.Gate)
	}
	if _, err := f.store.QueueRun(t.Context(), waiting.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	runReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || runReq == nil || runReq.TicketID != waiting.ID {
		t.Fatalf("assign = %+v, %v", runReq, err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(runReq.Resume), &got); err != nil {
		t.Fatalf("run payload %q: %v", runReq.Resume, err)
	}
	if runReq.ResumeFromStep != "fix-1" || got["batch"] != float64(12) {
		t.Fatalf("run resumes from %q with %v", runReq.ResumeFromStep, got)
	}
	entries, err := f.store.Entries(t.Context(), waiting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if last := entries[len(entries)-1]; last.Author != "merge-queue" || last.Body != `Resumed gate "queue" at step "fix-1": batch 12 failed` {
		t.Fatalf("timeline = %+v", last)
	}
	if !hasAudit(parseAuditRecords(t, auditBuf.String()), "gate.resumed", waiting.ID, "merge-queue") {
		t.Fatalf("no gate.resumed audit by merge-queue: %s", auditBuf.String())
	}
}

// The merge queue kept its own list of which step each gate sends a conflict
// to, and a pipeline that gained steps left it behind: a job's first conflict
// went to the step that gives up. A label leaves the choice to the gate.
func TestResumeCallWithALabelTakesTheGatesOwnStep(t *testing.T) {
	f := newFixture(t)
	f.useFactory(queueFactory())
	queueToken := f.newScopedToken(t, "merge-queue", tickets.ScopeRun)
	waiting := pauseAt(t, f, "queue-label", "queue")

	resp, body := f.call(t, http.MethodPost, "/machinist/jobs/"+waiting.ID+"/resume", queueToken, map[string]any{
		"label": "queue:failed", "payload": map[string]any{"batch": 12}, "reason": "batch 12 failed",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume = %d: %s", resp.StatusCode, body)
	}
	if _, err := f.store.QueueRun(t.Context(), waiting.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	runReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || runReq == nil || runReq.ResumeFromStep != "fix-1" || runReq.Resume != `{"batch":12}` {
		t.Fatalf("assign = %+v, %v; want fix-1 with the payload", runReq, err)
	}
}

func TestResumeCallEndsAJobDoneOrCancelled(t *testing.T) {
	f := newFixture(t)
	var auditBuf bytes.Buffer
	f.server.auditLog = newAuditLogger(&auditBuf)
	f.useFactory(queueFactory())
	queueToken := f.newScopedToken(t, "merge-queue", tickets.ScopeRun)

	merged := pauseAt(t, f, "queue-merged", "queue")
	resp, body := f.call(t, http.MethodPost, "/machinist/jobs/"+merged.ID+"/resume", queueToken, map[string]any{"end": "done", "reason": "merged in batch 12"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("end done = %d: %s", resp.StatusCode, body)
	}
	if job := decodeJob(t, body); job.State != JobDone {
		t.Fatalf("ended job = %+v", job)
	}

	closed := pauseAt(t, f, "queue-closed", "queue")
	resp, body = f.call(t, http.MethodPost, "/api/v1/tickets/"+closed.ID+"/resume", queueToken, map[string]any{"end": "cancelled", "reason": "closed"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("end cancelled = %d: %s", resp.StatusCode, body)
	}
	if ticket := decodeTicket(t, body); ticket.State != tickets.StateCancelled || ticket.Gate == nil || ticket.Gate.DecidedBy != "merge-queue" {
		t.Fatalf("ended ticket = %+v", ticket)
	}
	records := parseAuditRecords(t, auditBuf.String())
	if !hasAudit(records, "gate.ended", merged.ID, "merge-queue") || !hasAudit(records, "gate.ended", closed.ID, "merge-queue") {
		t.Fatalf("no gate.ended audits by merge-queue: %s", auditBuf.String())
	}
}

func TestResumeCallIsRefusedClearlyAndChangesNothing(t *testing.T) {
	f := newFixture(t)
	var auditBuf bytes.Buffer
	f.server.auditLog = newAuditLogger(&auditBuf)
	f.useFactory(queueFactory())
	queueToken := f.newScopedToken(t, "merge-queue", tickets.ScopeRun)
	waiting := pauseAt(t, f, "queue-refused", "queue")
	working := f.run(t, "queue-working")

	for _, tc := range []struct {
		name   string
		id     string
		body   map[string]any
		status int
		want   string
	}{
		{"not at a gate", working.ID, map[string]any{"step": "fix-1"}, http.StatusConflict, "is not waiting at a gate"},
		{"missing job", "t_missing", map[string]any{"step": "fix-1"}, http.StatusNotFound, "not found"},
		{"unknown step", waiting.ID, map[string]any{"step": "fix-9"}, http.StatusBadRequest, `step "fix-9" is not in pipeline "default"`},
		{"earlier step", waiting.ID, map[string]any{"step": "checkout"}, http.StatusBadRequest, `step "checkout" does not come after gate "queue"`},
		{"step and end", waiting.ID, map[string]any{"step": "fix-1", "end": "done"}, http.StatusBadRequest, "give one of step, label or end"},
		{"step and label", waiting.ID, map[string]any{"step": "fix-1", "label": "queue:failed"}, http.StatusBadRequest, "give one of step, label or end"},
		{"a label the gate has no step for", waiting.ID, map[string]any{"label": "queue:conflict"}, http.StatusConflict, `gate "queue" has no resume_on for "queue:conflict"`},
		{"neither", waiting.ID, map[string]any{"reason": "?"}, http.StatusBadRequest, "give one of step, label or end"},
		{"unknown end", waiting.ID, map[string]any{"end": "merged"}, http.StatusBadRequest, `end must be "done" or "cancelled"`},
		{"payload with end", waiting.ID, map[string]any{"end": "done", "payload": map[string]any{"a": 1}}, http.StatusBadRequest, "payload goes with step"},
		{"payload too large", waiting.ID, map[string]any{"step": "fix-1", "payload": strings.Repeat("a", protocol.MaxControlFileBytes)}, http.StatusBadRequest, "payload is larger than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := f.call(t, http.MethodPost, "/machinist/jobs/"+tc.id+"/resume", queueToken, tc.body)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d: %s, want %d", resp.StatusCode, body, tc.status)
			}
			if message := errorMessage(t, body); !strings.Contains(message, tc.want) {
				t.Fatalf("error = %q, want %q", message, tc.want)
			}
		})
	}
	after, err := f.store.Ticket(t.Context(), waiting.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != tickets.StateWaiting || after.Gate == nil || after.Gate.Step != "queue" || !after.UpdatedAt.Equal(waiting.UpdatedAt) {
		t.Fatalf("job after refusals = %+v, want unchanged", after)
	}
	refused := 0
	for _, record := range parseAuditRecords(t, auditBuf.String()) {
		if record.Action == "gate.resume" && record.Outcome == "refused" && record.ActorName == "merge-queue" {
			refused++
		}
	}
	if refused != 11 {
		t.Fatalf("refused audits = %d, want 11: %s", refused, auditBuf.String())
	}
}

func TestResumeCallNeedsAnAPITokenWithRunScope(t *testing.T) {
	f := newFixture(t)
	f.useFactory(queueFactory())
	waiting := pauseAt(t, f, "queue-auth", "queue")
	path := "/machinist/jobs/" + waiting.ID + "/resume"
	body := map[string]any{"step": "fix-1"}

	if resp, raw := f.call(t, http.MethodPost, path, "", body); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token = %d: %s", resp.StatusCode, raw)
	}
	reader := f.newScopedToken(t, "reader", tickets.ScopeRead)
	if resp, raw := f.call(t, http.MethodPost, path, reader, body); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("read token = %d: %s", resp.StatusCode, raw)
	}
	// A browser session is a person, not the queue: the call wants the token itself.
	cookie := f.signInCookie(t, f.token)
	if resp := f.withCookie(t, http.MethodPost, path, cookie.Value); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("session cookie = %d, want 403", resp.StatusCode)
	}
	if after, err := f.store.Ticket(t.Context(), waiting.ID); err != nil || after.State != tickets.StateWaiting {
		t.Fatalf("job after refused calls = %+v, %v", after, err)
	}
}

func TestResumeCallIsRefusedForAWaitForModelCredit(t *testing.T) {
	f := newFixture(t)
	f.useFactory(queueFactory())
	waiting := pauseAt(t, f, "queue-credit", tickets.CreditGatePrefix+"fix-1")
	resp, body := f.call(t, http.MethodPost, "/machinist/jobs/"+waiting.ID+"/resume", f.token, map[string]any{"step": "fix-1"})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(errorMessage(t, body), "waits for model credit") {
		t.Fatalf("resume a credit wait = %d: %s", resp.StatusCode, body)
	}
}

func TestAskPersonMarksAFailedJobForTheBoard(t *testing.T) {
	f := newFixture(t)
	f.useFactory(queueFactory())
	waiting := pauseAt(t, f, "ask-person", "queue")
	path := "/api/v1/tickets/" + waiting.ID + "/ask-person"
	if resp, body := f.call(t, http.MethodPost, path, f.token, map[string]string{"question": "Which guest?"}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("a waiting job = %d: %s, want 409", resp.StatusCode, body)
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/tickets/"+waiting.ID+"/deny", f.token, map[string]string{"reason": "no"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("deny = %d: %s", resp.StatusCode, body)
	}
	if _, err := f.store.Rerun(t.Context(), waiting.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Apply(t.Context(), waiting.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateFailed}); err != nil {
		t.Fatal(err)
	}
	if resp, body := f.call(t, http.MethodPost, path, f.token, map[string]string{"question": "  "}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an empty question = %d: %s, want 400", resp.StatusCode, body)
	}
	if resp, body := f.call(t, http.MethodPost, path, f.token, map[string]string{"question": "Which guest?"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("ask = %d: %s, want 204", resp.StatusCode, body)
	}
	if _, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+waiting.ID, f.token, nil); !strings.Contains(string(body), `"for_person":`) {
		t.Fatalf("detail = %s, want the question", body)
	}
	if resp, body := f.call(t, http.MethodDelete, path, f.token, map[string]string{"note": "The issue is closed."}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("settle = %d: %s, want 204", resp.StatusCode, body)
	}
	page, err := f.store.ListBoardTickets(t.Context(), tickets.TicketFilter{}, 20)
	if err != nil || page.DoneTotal == nil || *page.DoneTotal != 1 {
		t.Fatalf("board = %+v, err = %v; want the settled job in Done", page, err)
	}
}
