package engine

import (
	"context"
	"encoding/json"
	"fmt"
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

// doctorNoteOf reads the doctor's note Machinist kept on a job.
func doctorNoteOf(t *testing.T, e *Engine, id string) map[string]any {
	t.Helper()
	got, err := e.Store.Ticket(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	var note map[string]any
	if err := json.Unmarshal(got.Doctor, &note); err != nil {
		t.Fatalf("doctor %s: %v", got.Doctor, err)
	}
	return note
}

func TestADoctorRetryOfAQuotaFailureLeavesTheJobsRetries(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	for _, signature := range []string{"quota:claude", "rewind:red", "ci:flake", "red:bookkeeping"} {
		request := assignRun(t, e)
		doctor := json.RawMessage(`{"what":"a failure","action":{"kind":"retry","signature":"` + signature + `"}}`)
		if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step work: red", FailedStep: "work", Doctor: doctor}); err != nil {
			t.Fatal(err)
		}
		if got, _ := e.Store.Ticket(t.Context(), ticket.ID); got.State != tickets.StateWorking {
			t.Fatalf("after the retry of %s: %+v, doctor %s", signature, got, got.Doctor)
		}
	}
	got, _ := e.Store.Ticket(t.Context(), ticket.ID)
	if got.DoctorRetries != tickets.MaxDoctorRetries {
		t.Fatalf("doctor retries = %d, want %d", got.DoctorRetries, tickets.MaxDoctorRetries)
	}
}

// A retry Machinist refuses leaves the job to a person: the panel asks, and
// does not offer the retry.
func TestARefusedDoctorRetryAsksAPerson(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	doctor := json.RawMessage(`{"what":"a flake","needs_you":false,"action":{"kind":"retry","signature":"ci:flake","why":"a known flake"}}`)
	for range 2 {
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step ci: red", FailedStep: "work", Doctor: doctor}); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := e.Store.Ticket(t.Context(), ticket.ID); got.State != tickets.StateFailed {
		t.Fatalf("after the refused retry: %+v", got)
	}
	note := doctorNoteOf(t, e, ticket.ID)
	action, _ := note["action"].(map[string]any)
	if note["needs_you"] != true || action["kind"] != DoctorAsk || action["requested"] != DoctorRetry || action["signature"] != "ci:flake" ||
		!strings.Contains(action["question"].(string), "Retry it yourself") || !strings.HasPrefix(note["outcome"].(string), "Not retried") || note["what"] != "a flake" {
		t.Fatalf("doctor = %v", note)
	}
}

// fixJobs answers Trigger like Intake: a key it has seen returns its job, as
// the test last set it.
type fixJobs struct {
	keys []string
	jobs map[string]*tickets.Ticket
}

func (f *fixJobs) trigger(_ context.Context, req TriggerRequest) (tickets.Ticket, bool, error) {
	if job, ok := f.jobs[req.Key]; ok {
		return *job, false, nil
	}
	f.keys = append(f.keys, req.Key)
	job := &tickets.Ticket{ID: fmt.Sprintf("t_fix%d", len(f.keys)), State: tickets.StateWorking}
	f.jobs[req.Key] = job
	return *job, true, nil
}

func TestAFactoryBugGetsAnotherFixJobOnceTheLastEndsWithoutAFix(t *testing.T) {
	e := newEngine(t)
	e.Factory.Presets["factory-fix"] = testPreset()
	e.DoctorFix = DoctorFix{Repo: "owner/factory", Pipeline: "factory-fix"}
	fixes := &fixJobs{jobs: map[string]*tickets.Ticket{}}
	e.Trigger = fixes.trigger
	doctor := json.RawMessage(`{"what":"red.sh drops the lane","action":{"kind":"factory_bug","signature":"red:lane","title":"red.sh ignores lane.json","body":"..."}}`)
	failures := 0
	file := func() string {
		t.Helper()
		failures++
		job := newTicket(t, e, fmt.Sprintf("api%d", failures))
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step red: lane", FailedStep: "work", Doctor: doctor}); err != nil {
			t.Fatal(err)
		}
		outcome, _ := doctorNoteOf(t, e, job.ID)["outcome"].(string)
		return outcome
	}
	expect := func(when, outcome string, keys ...string) {
		t.Helper()
		got := file()
		if !strings.Contains(got, outcome) || strings.Join(fixes.keys, " ") != strings.Join(keys, " ") {
			t.Fatalf("%s: outcome %q, keys %v; want %q, keys %v", when, got, fixes.keys, outcome, keys)
		}
	}
	expect("first", "started fix job t_fix1", "doctor:red:lane")
	first := fixes.jobs["doctor:red:lane"]
	expect("while the first fix runs", "fix job t_fix1 has it already", "doctor:red:lane")
	first.State, first.PRNumber, first.PRState = tickets.StatePRReady, 7, tickets.PROpen
	expect("with the first fix's pull request open", "fix job t_fix1 has it already", "doctor:red:lane")
	first.State, first.PRState = tickets.StateFailed, tickets.PROpen
	expect("with the first fix failed but its pull request open", "fix job t_fix1 has it already", "doctor:red:lane")
	first.State, first.PRState = tickets.StateDone, tickets.PRClosed
	expect("after the first fix's pull request closed", "started fix job t_fix2", "doctor:red:lane", "doctor:red:lane:2")
	second := fixes.jobs["doctor:red:lane:2"]
	second.State = tickets.StateFailed
	expect("after the second fix failed with no pull request", "started fix job t_fix3", "doctor:red:lane", "doctor:red:lane:2", "doctor:red:lane:3")
	third := fixes.jobs["doctor:red:lane:3"]
	third.State, third.PRNumber, third.PRState = tickets.StateDone, 9, tickets.PRMerged
	expect("after the third fix merged", "fix job t_fix3 has it already", "doctor:red:lane", "doctor:red:lane:2", "doctor:red:lane:3")
	third.PRNumber, third.PRState = 0, ""
	expect("after the third fix found nothing to change", "fix job t_fix3 has it already", "doctor:red:lane", "doctor:red:lane:2", "doctor:red:lane:3")
	// A bug whose fix jobs all end without a fix is a person's, in the end.
	third.State = tickets.StateCancelled
	for range MaxFactoryFixJobs - 3 {
		file()
		fixes.jobs[fixes.keys[len(fixes.keys)-1]].State = tickets.StateCancelled
	}
	if len(fixes.keys) != MaxFactoryFixJobs {
		t.Fatalf("keys = %v", fixes.keys)
	}
	if got := file(); !strings.Contains(got, "for a person") || len(fixes.keys) != MaxFactoryFixJobs {
		t.Fatalf("after %d fix jobs: %q, keys %v", MaxFactoryFixJobs, got, fixes.keys)
	}
}
