package engine

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// CUJ 10: another runner takes over after the lost runner's lease expires.
func TestLostLeaseInterruptsRunAndQueuesANewOne(t *testing.T) {
	e := newEngine(t)
	now := time.Now()
	e.now = func() time.Time { return now.Add(-LeaseDuration - time.Minute) }
	ticket := newTicket(t, e, "api")
	lost := assignRun(t, e)
	e.now = time.Now

	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run, err := e.Store.Run(t.Context(), lost.RunID)
	if err != nil || run.Status != tickets.RunInterrupted {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state = %s", got)
	}
	replacement, err := e.Assign(t.Context(), "runner-2", []string{"steps"}, nil, false)
	if err != nil || replacement == nil || replacement.RunID == lost.RunID || replacement.Branch != lost.Branch {
		t.Fatalf("replacement = %+v, err = %v", replacement, err)
	}
	if err := e.Complete(t.Context(), lost.RunID, succeed("no_change", "Late")); err == nil {
		t.Fatal("expired run completed")
	}
}

func TestHeartbeatKeepsLease(t *testing.T) {
	e := newEngine(t)
	newTicket(t, e, "api")
	now := time.Now()
	e.now = func() time.Time { return now.Add(-LeaseDuration + time.Minute) }
	request := assignRun(t, e)
	e.now = time.Now
	if _, err := e.Heartbeat(t.Context(), request.RunID); err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run, _ := e.Store.Run(t.Context(), request.RunID)
	if run.Status != tickets.RunRunning {
		t.Fatalf("status = %s", run.Status)
	}
}

func TestLeasesSurviveControlPlaneRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tickets.db")
	store, err := tickets.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	presets := map[string]factory.Preset{"default": testPreset()}
	options := Options{Store: store, Factory: &factory.Factory{Presets: presets}, RunTimeout: time.Hour, Handle: "bot"}
	first := New(options)
	if _, _, err = store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "o/r", Title: "T", Body: "B", Agent: "default", CreatedBy: "a", SourceKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err = first.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err := first.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil || request == nil {
		t.Fatalf("request = %v, err = %v", request, err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := tickets.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	options.Store = reopened
	second := New(options)
	if err = second.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = second.Heartbeat(t.Context(), request.RunID); err != nil {
		t.Fatalf("lease lost in restart: %v", err)
	}
	if err = second.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunSucceeded, Report: &protocol.Report{Outcome: "no_change", Summary: "Done"}}); err != nil {
		t.Fatal(err)
	}
}

// #99: a run that saved the state after a step and then lost its runner
// resumes from the step after it, with that state, not from the start.
func TestALostRunResumesFromTheStepAfterItsLastSavedOne(t *testing.T) {
	e := newEngine(t)
	now := time.Now()
	e.now = func() time.Time { return now.Add(-LeaseDuration - time.Minute) }
	ticket := newTicket(t, e, "api")
	lost := assignRun(t, e)
	e.now = time.Now

	if err := e.SaveStepCheckpoint(t.Context(), lost.RunID, protocol.Checkpoint{FailedStep: ""}); err == nil {
		t.Fatal("a checkpoint naming no step was kept")
	}
	if err := e.SaveStepCheckpoint(t.Context(), lost.RunID, protocol.Checkpoint{FailedStep: "review", ControlFiles: map[string]string{"../escape": "x"}}); err == nil {
		t.Fatal("a checkpoint with a control file outside the control directory was kept")
	}
	first := protocol.Checkpoint{FailedStep: "implement", HeadSHA: "aaa", ControlFiles: map[string]string{"plan.md": "one\n"}}
	second := protocol.Checkpoint{FailedStep: "review", HeadSHA: "bbb", ControlFiles: map[string]string{"plan.md": "two\n", "notes/a.json": "{}"}}
	for _, cp := range []protocol.Checkpoint{first, second} {
		if err := e.SaveStepCheckpoint(t.Context(), lost.RunID, cp); err != nil {
			t.Fatal(err)
		}
	}

	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state = %s", got)
	}
	resumed, err := e.Assign(t.Context(), "runner-2", []string{"steps"}, nil, false)
	if err != nil || resumed == nil {
		t.Fatalf("resumed = %+v, err = %v", resumed, err)
	}
	if resumed.ResumeFromStep != "review" || resumed.Checkpoint == nil || resumed.Checkpoint.HeadSHA != "bbb" ||
		resumed.Checkpoint.ControlFiles["notes/a.json"] != "{}" {
		t.Fatalf("resumed from %q with %+v; want review with the last state saved", resumed.ResumeFromStep, resumed.Checkpoint)
	}
	// A run that is over keeps no step checkpoint.
	if err := e.SaveStepCheckpoint(t.Context(), lost.RunID, second); err == nil {
		t.Fatal("an interrupted run saved a checkpoint")
	}
	if err := e.Complete(t.Context(), resumed.RunID, succeed("no_change", "Done")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.RunCheckpoint(t.Context(), resumed.RunID); err == nil {
		t.Fatal("a succeeded run kept its step checkpoint")
	}
}

// F42: a runner that stops (a restart, or its drain limit passing) reports
// the run it cut short as cancelled, with no checkpoint of its own. The job
// resumes from the step after the last one that finished, as it does when
// the run loses its lease, not from checkout.
func TestARunItsRunnerStoppedResumesFromTheStepAfterItsLastSavedOne(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	stopped := assignRun(t, e)
	saved := protocol.Checkpoint{FailedStep: "review", HeadSHA: "bbb", ControlFiles: map[string]string{"plan.md": "two\n"}}
	if err := e.SaveStepCheckpoint(t.Context(), stopped.RunID, saved); err != nil {
		t.Fatal(err)
	}

	if err := e.Complete(t.Context(), stopped.RunID, protocol.Completion{State: tickets.RunCancelled, Error: "step review: run cancelled", FailedStep: "review"}); err != nil {
		t.Fatal(err)
	}
	if run, err := e.Store.Run(t.Context(), stopped.RunID); err != nil || run.Status != tickets.RunInterrupted {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state = %s", got)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resumed, err := e.Assign(t.Context(), "runner-2", []string{"steps"}, nil, false)
	if err != nil || resumed == nil {
		t.Fatalf("resumed = %+v, err = %v", resumed, err)
	}
	if resumed.ResumeFromStep != "review" || resumed.Checkpoint == nil || resumed.Checkpoint.HeadSHA != "bbb" ||
		resumed.Checkpoint.ControlFiles["plan.md"] != "two\n" {
		t.Fatalf("resumed from %q with %+v; want review with the last state saved", resumed.ResumeFromStep, resumed.Checkpoint)
	}
}
