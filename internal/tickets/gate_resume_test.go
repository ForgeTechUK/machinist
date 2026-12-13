package tickets

import (
	"errors"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// claimResumed queues and claims the job's next run, which resumes from a gate.
func claimResumed(t *testing.T, store *Store, ticket Ticket) *Claim {
	t.Helper()
	if _, err := store.QueueRun(t.Context(), ticket.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimRun(t.Context(), "runner-1", []string{protocol.StepsHarness}, store.now().Add(time.Hour), func(cand Ticket) bool {
		return cand.ID == ticket.ID
	})
	if err != nil || claim == nil {
		t.Fatalf("ClaimRun = (%+v, %v)", claim, err)
	}
	return claim
}

func TestResumeGateAtANamedStepCarriesItsPayloadToThatRunOnly(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	ticket := createTicket(t, store, "api:resume-gate")
	pauseAtGate(t, store, ticket, Gate{Step: "queue", Message: "Waiting for the merge queue"}, nil, true)

	payload := `{"failed":["TestFlaky"]}`
	resumed, err := store.ResumeGate(ctx, GateResume{
		TicketID: ticket.ID, GateStep: "queue", NextStep: "fix-1",
		By: "merge-queue", Reason: "batch 12 failed", Payload: payload,
	})
	if err != nil {
		t.Fatalf("ResumeGate: %v", err)
	}
	if resumed.State != StateWorking || resumed.Gate == nil || resumed.Gate.Step != "" ||
		resumed.Gate.DecidedBy != "merge-queue" || resumed.Gate.Decision != GateDecisionApproved || resumed.Gate.Reason != "batch 12 failed" {
		t.Fatalf("resumed = %+v gate %+v", resumed, resumed.Gate)
	}
	entries, err := store.Entries(ctx, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if last := entries[len(entries)-1]; last.Author != "merge-queue" || last.Body != `Resumed gate "queue" at step "fix-1": batch 12 failed` {
		t.Fatalf("last entry = %+v", last)
	}
	claim := claimResumed(t, store, ticket)
	if claim.Run.ResumeFromStep != "fix-1" || claim.ResumePayload != payload {
		t.Fatalf("claim run %+v payload %q", claim.Run, claim.ResumePayload)
	}

	// A wait for model credit is no new resume, so the step gets it again.
	waitAt := func(claim *Claim, gate string) {
		t.Helper()
		if _, _, err := store.CompleteRun(ctx, RunCompletion{RunID: claim.Run.ID, Status: RunWaiting, Checkpoint: &protocol.Checkpoint{FailedStep: gate, HeadSHA: "beef"}}, func(Ticket, string) Transition {
			return Transition{State: StateWaiting, Gate: &Gate{Step: gate, Message: "Waiting"}}
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitAt(claim, CreditGatePrefix+"fix-1")
	if _, err := store.ApproveGate(ctx, ticket.ID, "machinist", "model credit is due back", "fix-1"); err != nil {
		t.Fatal(err)
	}
	claim = claimResumed(t, store, ticket)
	if claim.Run.ResumeFromStep != "fix-1" || claim.ResumePayload != payload {
		t.Fatalf("claim after credit run %+v payload %q", claim.Run, claim.ResumePayload)
	}

	// The payload belongs to that resume: the next gate's resume carries none.
	waitAt(claim, "queue-2")
	if _, err := store.ApproveGate(ctx, ticket.ID, "machinist", "labelled queue:failed", "fix-2"); err != nil {
		t.Fatal(err)
	}
	if claim := claimResumed(t, store, ticket); claim.Run.ResumeFromStep != "fix-2" || claim.ResumePayload != "" {
		t.Fatalf("second claim run %+v payload %q, want no payload", claim.Run, claim.ResumePayload)
	}
}

func TestResumeGateRefusesAJobNotAtThatGateAndChangesNothing(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	ticket := createTicket(t, store, "api:resume-refused")
	if _, err := store.ResumeGate(ctx, GateResume{TicketID: ticket.ID, GateStep: "queue", NextStep: "fix-1", By: "merge-queue"}); !errors.Is(err, ErrNotWaiting) {
		t.Fatalf("ResumeGate while working = %v, want ErrNotWaiting", err)
	}
	paused, _ := pauseAtGate(t, store, ticket, Gate{Step: "queue-2", Message: "Waiting"}, nil, true)
	if _, err := store.ResumeGate(ctx, GateResume{TicketID: ticket.ID, GateStep: "queue", NextStep: "fix-1", By: "merge-queue"}); !errors.Is(err, ErrGateChanged) {
		t.Fatalf("ResumeGate at another gate = %v, want ErrGateChanged", err)
	}
	if _, err := store.EndGate(ctx, GateEnd{TicketID: ticket.ID, GateStep: "queue", State: StateDone, By: "merge-queue"}); !errors.Is(err, ErrGateChanged) {
		t.Fatalf("EndGate at another gate = %v, want ErrGateChanged", err)
	}
	if after := reload(t, store, ticket.ID); after.State != StateWaiting || after.Gate == nil || after.Gate.Step != "queue-2" || !after.UpdatedAt.Equal(paused.UpdatedAt) {
		t.Fatalf("after refusals = %+v, want unchanged %+v", after, paused)
	}
}

func TestEndGateDoneRecordsTheMergeAndCancelledEndsTheJob(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return now })

	merged := createTicket(t, store, "api:end-done")
	paused, _ := pauseAtGate(t, store, merged, Gate{Step: "queue", Message: "Waiting"}, nil, true)
	if _, same, err := store.SetPRState(ctx, paused, PRUpdate{Number: 42, State: PROpen, At: now}); err != nil || !same {
		t.Fatalf("SetPRState = %v, %v", same, err)
	}
	done, err := store.EndGate(ctx, GateEnd{TicketID: merged.ID, GateStep: "queue", State: StateDone, By: "merge-queue", Reason: "merged in batch 12"})
	if err != nil {
		t.Fatalf("EndGate done: %v", err)
	}
	if done.State != StateDone || done.PRState != PRMerged || done.MergedAt == nil || !done.MergedAt.Equal(now) ||
		done.Gate == nil || done.Gate.Step != "" || done.Gate.Decision != GateDecisionApproved || done.Gate.DecidedBy != "merge-queue" {
		t.Fatalf("done = %+v gate %+v", done, done.Gate)
	}
	if _, cp, err := store.LatestCheckpoint(ctx, merged.ID); !errors.Is(err, ErrNoCheckpoint) {
		t.Fatalf("checkpoint after done = %+v, %v, want none", cp, err)
	}

	closed := createTicket(t, store, "api:end-cancelled")
	pauseAtGate(t, store, closed, Gate{Step: "queue", Message: "Waiting"}, nil, true)
	if _, err := store.EndGate(ctx, GateEnd{TicketID: closed.ID, GateStep: "queue", State: StateFailed, By: "merge-queue"}); !errors.Is(err, ErrInvalidGateEnd) {
		t.Fatalf("EndGate to failed = %v, want ErrInvalidGateEnd", err)
	}
	cancelled, err := store.EndGate(ctx, GateEnd{TicketID: closed.ID, GateStep: "queue", State: StateCancelled, By: "merge-queue", Reason: "closed"})
	if err != nil {
		t.Fatalf("EndGate cancelled: %v", err)
	}
	if cancelled.State != StateCancelled || cancelled.Gate == nil || cancelled.Gate.Decision != GateDecisionDenied || cancelled.Gate.DecidedBy != "merge-queue" || cancelled.MergedAt != nil {
		t.Fatalf("cancelled = %+v gate %+v", cancelled, cancelled.Gate)
	}
}
