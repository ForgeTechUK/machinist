package tickets

import (
	"testing"
	"time"
)

func TestPruneQuietJobsKeepsFailuresAndTheNewest(t *testing.T) {
	ctx := t.Context()
	store := openStore(t)
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	clock := start
	store.now = func() time.Time { return clock }

	job := func(source, key, state string) Ticket {
		t.Helper()
		clock = clock.Add(time.Minute)
		ticket, created, err := store.CreateTicket(ctx, NewTicket{Source: source, Repo: "o/r", Title: key, Body: "Run", Agent: "default", CreatedBy: "sched", SourceKey: key})
		if err != nil || !created {
			t.Fatalf("create %s: created=%v err=%v", key, created, err)
		}
		claim := claimRun(t, store, ticket)
		completeRun(t, store, claim.Run.ID, state)
		return ticket
	}
	oldDone := job("schedule:dispatch", "d1", StateDone)
	oldFailed := job("schedule:dispatch", "d2", StateFailed)
	otherDone := job("schedule:retro", "r1", StateDone)
	clock = clock.Add(30 * time.Minute)
	recentDone := job("schedule:dispatch", "d3", StateDone)
	newestDone := job("schedule:dispatch", "d4", StateDone)
	clock = clock.Add(5 * time.Minute)

	n, err := store.PruneQuietJobs(ctx, []string{"dispatch"}, 20*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("PruneQuietJobs = %d, %v; want 1", n, err)
	}
	for id, want := range map[string]bool{oldDone.ID: false, oldFailed.ID: true, otherDone.ID: true, recentDone.ID: true, newestDone.ID: true} {
		_, err := store.Ticket(ctx, id)
		if exists := err == nil; exists != want {
			t.Errorf("ticket %s exists = %v, want %v (err %v)", id, exists, want, err)
		}
	}

	// An hour on, the older one goes too, but the newest stays for the
	// Automations page.
	clock = clock.Add(time.Hour)
	if n, err := store.PruneQuietJobs(ctx, []string{"dispatch"}, 20*time.Minute); err != nil || n != 1 {
		t.Fatalf("second PruneQuietJobs = %d, %v; want 1", n, err)
	}
	if _, err := store.Ticket(ctx, newestDone.ID); err != nil {
		t.Fatalf("newest dispatch job was removed: %v", err)
	}
}
