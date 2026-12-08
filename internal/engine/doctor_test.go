package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestADoctorRetryRunsTheFailedJobAgainOnce(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	request := assignRun(t, e)
	doctor := json.RawMessage(`{"what":"the fuzzer hit a false positive","action":{"kind":"retry","signature":"ci:FuzzStartExportRequest","why":"a known flake"}}`)
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step ci: red", FailedStep: "work", Doctor: doctor}); err != nil {
		t.Fatal(err)
	}
	got, _ := e.Store.Ticket(t.Context(), ticket.ID)
	if got.State != tickets.StateWorking || got.DoctorRetries != 1 {
		t.Fatalf("after the doctor's retry: %+v", got)
	}
	// The same failure again is a person's.
	request = assignRun(t, e)
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step ci: red", FailedStep: "work", Doctor: doctor}); err != nil {
		t.Fatal(err)
	}
	got, _ = e.Store.Ticket(t.Context(), ticket.ID)
	if got.State != tickets.StateFailed || !strings.Contains(string(got.Doctor), "Not retried") || !strings.Contains(string(got.Doctor), "false positive") {
		t.Fatalf("the same failure twice: %+v, doctor %s", got, got.Doctor)
	}
}

func TestADoctorFactoryBugStartsOneFixJob(t *testing.T) {
	e := newEngine(t)
	e.Factory.Presets["factory-fix"] = testPreset()
	e.DoctorFix = DoctorFix{Repo: "owner/factory", Pipeline: "factory-fix"}
	var started []TriggerRequest
	e.Trigger = func(_ context.Context, req TriggerRequest) (tickets.Ticket, bool, error) {
		for _, before := range started {
			if before.Key == req.Key {
				return tickets.Ticket{ID: "t_fix"}, false, nil
			}
		}
		started = append(started, req)
		return tickets.Ticket{ID: "t_fix"}, true, nil
	}
	doctor := json.RawMessage(`{"what":"red.sh drops the lane","action":{"kind":"factory_bug","signature":"red:lane","title":"red.sh ignores lane.json","body":"..."}}`)
	for range 2 {
		ticket := newTicket(t, e, "api"+string(rune('a'+len(started))))
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step red: lane", FailedStep: "work", Doctor: doctor}); err != nil {
			t.Fatal(err)
		}
		got, _ := e.Store.Ticket(t.Context(), ticket.ID)
		if got.State != tickets.StateFailed || !strings.Contains(string(got.Doctor), "t_fix") {
			t.Fatalf("job %s: %+v, doctor %s", ticket.ID, got, got.Doctor)
		}
	}
	if len(started) != 1 || started[0].Repo != "owner/factory" || started[0].Preset != "factory-fix" || !strings.Contains(started[0].Prompt, "red.sh ignores lane.json") {
		t.Fatalf("fix jobs = %+v", started)
	}
}
