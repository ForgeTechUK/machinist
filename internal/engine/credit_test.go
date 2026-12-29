package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

// A step that runs out of model credit parks the job until credit is due
// back, with its run budget paused, and the job resumes from that step then
// instead of failing.
func TestOutOfCreditParksTheJobAndResumesWhenCreditIsBack(t *testing.T) {
	e := newEngine(t)
	e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
		"default": {
			Name:    "default",
			Timeout: 60 * time.Minute,
			Steps: []runner.Step{
				{Name: "checkout", Run: "checkout.sh"},
				{Name: "implement", Run: "implement.sh"},
				{Name: "review", Run: "review.sh"},
			},
		},
	}}
	now := time.Date(2026, 12, 10, 19, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })

	ticket := newTicket(t, e, "api")
	req := assignRun(t, e)

	now = now.Add(20 * time.Minute)
	back := time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)
	said := "machinist: " + harness.CreditWaitError("implementer", back, nil)
	if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step implement: exit status 75: " + said,
		Checkpoint: &protocol.Checkpoint{FailedStep: "implement", HeadSHA: "abc123", BaseRef: "origin/main"},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: tickets.RunSucceeded},
			{Name: "implement", Kind: "step", State: tickets.RunFailed, Error: "exit status 75: " + said},
		},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	parked, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parked.State != tickets.StateWaiting || parked.Gate == nil {
		t.Fatalf("parked = %+v, want waiting at a gate", parked)
	}
	if step, ok := parked.Gate.ParkedStep(); !ok || step != "implement" {
		t.Fatalf("gate step = %q, want a credit gate for implement", parked.Gate.Step)
	}
	if parked.Gate.TimeoutAt == nil || !parked.Gate.TimeoutAt.Equal(back) {
		t.Fatalf("gate resumes at %v, want %v", parked.Gate.TimeoutAt, back)
	}
	if want := (40 * time.Minute).Milliseconds(); parked.RemainingTimeoutMillis == nil || *parked.RemainingTimeoutMillis != want {
		t.Fatalf("RemainingTimeoutMillis = %v, want %d", parked.RemainingTimeoutMillis, want)
	}
	if needsPerson(parked) {
		t.Fatal("a job waiting for credit should not need a person")
	}

	// Before credit is back the job stays parked and nothing is queued.
	now = back.Add(-time.Minute)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWaiting {
		t.Fatalf("state before reset = %q, want waiting", got)
	}

	// Once credit is due back the gate neither times out nor cancels the
	// job: it resumes from the step that ran out, with the paused budget.
	now = back.Add(time.Minute)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state after reset = %q, want working", got)
	}
	resumed := assignRun(t, e)
	if resumed.ResumeFromStep != "implement" || resumed.Checkpoint == nil || resumed.Checkpoint.HeadSHA != "abc123" {
		t.Fatalf("resumed run = %+v, want a resume from implement", resumed)
	}
	if want := (40 * time.Minute).Milliseconds(); resumed.TimeoutMillis != want {
		t.Fatalf("resumed TimeoutMillis = %d, want %d", resumed.TimeoutMillis, want)
	}
}

// A failure that isn't about credit still fails the job.
func TestOrdinaryStepFailureStillFails(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	req := assignRun(t, e)
	if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step implement: machinist: agent implementer exited with status 1",
		Checkpoint: &protocol.Checkpoint{FailedStep: "implement", HeadSHA: "abc123"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateFailed {
		t.Fatalf("ticket = %+v, want failed", got)
	}
}

// A step whose tests still run elsewhere parks the job the same way, and says
// it waits for tests, never for credit.
func TestAStepWaitingForTestsParksTheJobAndLooksAgain(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })
	ticket := newTicket(t, e, "api")
	req := assignRun(t, e)
	again := now.Add(20 * time.Minute)
	said := "exit status 75: machinist: waiting for tests until " + again.Format(time.RFC3339)
	if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step implement: " + said,
		Checkpoint: &protocol.Checkpoint{FailedStep: "implement", HeadSHA: "abc123", BaseRef: "origin/main"},
		Stages:     []protocol.StageResult{{Name: "implement", Kind: "step", State: tickets.RunFailed, Error: said}},
	}); err != nil {
		t.Fatal(err)
	}
	parked, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if parked.State != tickets.StateWaiting || parked.Gate == nil || parked.Gate.Step != "tests:implement" {
		t.Fatalf("parked = %+v, want a wait for tests", parked)
	}
	if strings.Contains(parked.Gate.Message, "credit") || needsPerson(parked) {
		t.Fatalf("gate = %+v, want no word of credit and nobody asked", parked.Gate)
	}
	now = again.Add(-time.Minute)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWaiting {
		t.Fatalf("state before = %q, want waiting", got)
	}
	now = again.Add(time.Minute)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state after = %q, want working", got)
	}
	if resumed := assignRun(t, e); resumed.ResumeFromStep != "implement" {
		t.Fatalf("resumed = %+v, want a resume from implement", resumed)
	}
}
