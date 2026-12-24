package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

func failWith(t *testing.T, e *Engine, doctor string) {
	t.Helper()
	request := assignRun(t, e)
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step coverage: held", FailedStep: "work", Doctor: json.RawMessage(doctor)}); err != nil {
		t.Fatal(err)
	}
}

func proposal(command, class string) string {
	return `{"what":"a line has no test","action":{"kind":"propose","proposal":{"title":"Ship line 12 before its lab run?","commands":["` + command + `"],"class":"` + class + `","class_label":"lab runs"}}}`
}

func TestAProposalWaitsForAPersonUnlessAnAnswerStands(t *testing.T) {
	e := newEngine(t)
	first := newTicket(t, e, "one")
	failWith(t, e, proposal("/factory ship-unproven 12 the lab run follows", "ship-unproven:lab"))
	got, _ := e.Store.Ticket(t.Context(), first.ID)
	if got.State != tickets.StateFailed || got.Ask == nil || got.Ask.Kind != tickets.AskProposal || got.Ask.Class == "" || !strings.Contains(string(got.Doctor), `"for_person":"Ship line 12`) {
		t.Fatalf("a proposal with no standing answer: %+v, doctor %s", got.Ask, got.Doctor)
	}
	stands, err := e.Store.AddDecision(t.Context(), tickets.Decision{TicketID: first.ID, Decision: tickets.DecisionApproved, Title: got.Ask.Title, Commands: got.Ask.Commands, By: "martyn", Class: got.Ask.Class, ClassLabel: got.Ask.ClassLabel, Standing: true})
	if err != nil {
		t.Fatal(err)
	}

	second := newTicket(t, e, "two")
	failWith(t, e, proposal("/factory ship-unproven 30 the lab run follows", "ship-unproven:lab"))
	got, _ = e.Store.Ticket(t.Context(), second.ID)
	given, _ := e.Store.Decisions(t.Context(), second.ID)
	if got.State != tickets.StateWorking || len(given) != 1 || given[0].UnderID != stands.ID || given[0].By != "martyn" || given[0].Standing {
		t.Fatalf("under a standing answer: %+v, decisions %+v", got, given)
	}
	// The same commands did not help, so a person is asked.
	failWith(t, e, proposal("/factory ship-unproven 30 the lab run follows", "ship-unproven:lab"))
	if got, _ = e.Store.Ticket(t.Context(), second.ID); got.State != tickets.StateFailed || got.Ask == nil {
		t.Fatalf("the same proposal again: %+v", got)
	}

	if err := e.Store.WithdrawDecision(t.Context(), stands.ID); err != nil {
		t.Fatal(err)
	}
	third := newTicket(t, e, "three")
	failWith(t, e, proposal("/factory ship-unproven 7 the lab run follows", "ship-unproven:lab"))
	if got, _ = e.Store.Ticket(t.Context(), third.ID); got.State != tickets.StateFailed {
		t.Fatalf("after the answer was withdrawn: %+v", got)
	}
}

func TestOnlyAShippedLineMayStand(t *testing.T) {
	for _, test := range []struct{ command, class string }{
		{"/factory unlock-red web/a.test.ts", "unlock-red:main"},
		{"/factory allow no-skip web/a.test.ts", "ship-unproven:lab"},
		{"/factory ship-unproven 3", "ship-unproven:"},
	} {
		e := newEngine(t)
		ticket := newTicket(t, e, "one")
		failWith(t, e, proposal(test.command, test.class))
		got, _ := e.Store.Ticket(t.Context(), ticket.ID)
		if got.Ask == nil || got.Ask.Kind != tickets.AskProposal || got.Ask.Class != "" {
			t.Errorf("%s as %s: %+v", test.command, test.class, got.Ask)
		}
	}
}

func TestAProposalACardCannotShowBecomesAQuestion(t *testing.T) {
	for _, command := range []string{"rm -rf /", `/factory allow a\nb`} {
		e := newEngine(t)
		ticket := newTicket(t, e, "one")
		failWith(t, e, proposal(command, ""))
		got, _ := e.Store.Ticket(t.Context(), ticket.ID)
		if got.Ask == nil || got.Ask.Kind != tickets.AskQuestion || len(got.Ask.Commands) != 0 {
			t.Errorf("%q: %+v", command, got.Ask)
		}
	}
}

func TestTheDoctorOverrulesACheckOncePerJobAndFilesItsBug(t *testing.T) {
	e := newEngine(t)
	e.Factory.Presets["factory-fix"] = testPreset()
	e.DoctorFix = DoctorFix{Repo: "owner/factory", Pipeline: "factory-fix"}
	filed := 0
	e.Trigger = func(_ context.Context, req TriggerRequest) (tickets.Ticket, bool, error) {
		filed++
		return tickets.Ticket{ID: "t_fix"}, true, nil
	}
	ticket := newTicket(t, e, "api")
	doctor := `{"what":"the line says a released criterion twice","action":{"kind":"overrule","check":"coverage-line","title":"Line 9 is criterion 2 again","why":"it restates criterion 2","data":{"line":9,"same_as":4},"bug":{"signature":"coverage:twice","title":"coverage holds a line twice"}}}`
	failWith(t, e, doctor)
	got, _ := e.Store.Ticket(t.Context(), ticket.ID)
	given, _ := e.Store.Decisions(t.Context(), ticket.ID)
	if got.State != tickets.StateWorking || got.DoctorRetries != 0 || filed != 1 || len(given) != 1 || given[0].Decision != tickets.DecisionOverruled || given[0].By != "doctor" || !strings.Contains(string(given[0].Data), "same_as") {
		t.Fatalf("after an overrule: %+v, filed %d, decisions %+v", got, filed, given)
	}
	failWith(t, e, doctor)
	got, _ = e.Store.Ticket(t.Context(), ticket.ID)
	if got.State != tickets.StateFailed || got.Ask == nil || !strings.Contains(string(got.Doctor), "already overruled") {
		t.Fatalf("the same check again: %+v, doctor %s", got, got.Doctor)
	}
	if given, _ = e.Store.Decisions(t.Context(), ticket.ID); len(given) != 1 {
		t.Fatalf("decisions = %+v", given)
	}
}
