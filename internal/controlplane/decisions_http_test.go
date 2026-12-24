package controlplane

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/tickets"
)

const proposalNote = `{"owner":"person","needs_you":true,"action":{"kind":"propose","proposal":{"title":"Release web/a.test.ts?","why":"main changed it","commands":["/factory unlock-red web/a.test.ts main changed it"]}}}`

// decide answers a job's ask as someone signed in to the board.
func (f *fixture) decide(t *testing.T, session, id string, body map[string]any) (int, string) {
	t.Helper()
	encoded, _ := json.Marshal(body)
	request, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/v1/tickets/"+id+"/decision", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	response, err := f.http.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(data)
}

func (f *fixture) askOf(t *testing.T, id string) *tickets.Ask {
	t.Helper()
	ticket, err := f.store.Ticket(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ticket.Ask
}

func TestAPersonApprovesAProposalFromTheBoard(t *testing.T) {
	f := newFixture(t)
	ticket := f.failJob(t, "r1", proposalNote)
	ask := f.askOf(t, ticket.ID)
	if ask == nil || ask.Kind != tickets.AskProposal {
		t.Fatalf("ask = %+v", ask)
	}
	approve := map[string]any{"ask": ask.ID, "decision": "approve"}

	// A token can't answer for a person, however much it may do.
	if response, body := f.call(t, http.MethodPost, "/api/v1/tickets/"+ticket.ID+"/decision", f.token, approve); response.StatusCode != http.StatusForbidden {
		t.Fatalf("with a token = %d: %s", response.StatusCode, body)
	}
	// Nor can one that may only start runs get a session to do it with.
	if response, body := f.call(t, http.MethodPost, "/api/v1/session", "", map[string]string{"token": f.newScopedToken(t, "runs", tickets.ScopeRun)}); response.StatusCode != http.StatusForbidden {
		t.Fatalf("sign in with a run token = %d: %s", response.StatusCode, body)
	}

	person := f.signInCookie(t, f.newScopedToken(t, "martyn", tickets.ScopeAll)).Value
	for _, test := range []struct {
		body   map[string]any
		status int
	}{
		{map[string]any{"ask": "stale", "decision": "approve"}, http.StatusConflict},
		{map[string]any{"ask": ask.ID, "decision": "maybe"}, http.StatusBadRequest},
		{map[string]any{"ask": ask.ID, "decision": "approve", "standing": true}, http.StatusBadRequest},
	} {
		if status, body := f.decide(t, person, ticket.ID, test.body); status != test.status {
			t.Fatalf("%v = %d, want %d: %s", test.body, status, test.status, body)
		}
	}
	if status, body := f.decide(t, person, ticket.ID, approve); status != http.StatusOK {
		t.Fatalf("approve = %d: %s", status, body)
	}
	got, _ := f.store.Ticket(t.Context(), ticket.ID)
	_, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, f.token, nil)
	var detail struct{ Decisions []tickets.Decision }
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateWorking || len(detail.Decisions) != 1 || detail.Decisions[0].By != "martyn" || detail.Decisions[0].Decision != tickets.DecisionApproved || len(detail.Decisions[0].Commands) != 1 {
		t.Fatalf("after approving: %+v, decisions %+v", got, detail.Decisions)
	}
	if status, _ := f.decide(t, person, ticket.ID, approve); status != http.StatusConflict {
		t.Fatalf("approving twice = %d", status)
	}
}

func TestARejectedProposalLeavesTheJobFailed(t *testing.T) {
	f := newFixture(t)
	ticket := f.failJob(t, "r1", proposalNote)
	person := f.signInCookie(t, f.token).Value
	if status, body := f.decide(t, person, ticket.ID, map[string]any{"ask": f.askOf(t, ticket.ID).ID, "decision": "reject", "reason": "fix the code instead"}); status != http.StatusOK {
		t.Fatalf("reject = %d: %s", status, body)
	}
	got, _ := f.store.Ticket(t.Context(), ticket.ID)
	if got.State != tickets.StateFailed || got.Ask != nil || !strings.Contains(string(got.Doctor), "fix the code instead") {
		t.Fatalf("after rejecting: %+v, doctor %s", got, got.Doctor)
	}
}

func TestAnAnswerRunsTheJobAgain(t *testing.T) {
	f := newFixture(t)
	ticket := f.failJob(t, "r1", `{"owner":"person","needs_you":true,"action":{"kind":"ask","question":"Keep the old field?","options":["Keep it","Remove it"]}}`)
	person := f.signInCookie(t, f.token).Value
	ask := f.askOf(t, ticket.ID)
	if ask == nil || len(ask.Options) != 2 {
		t.Fatalf("ask = %+v", ask)
	}
	if status, _ := f.decide(t, person, ticket.ID, map[string]any{"ask": ask.ID, "decision": "answer"}); status != http.StatusBadRequest {
		t.Fatalf("an empty answer = %d", status)
	}
	if status, body := f.decide(t, person, ticket.ID, map[string]any{"ask": ask.ID, "decision": "answer", "reason": "Remove it"}); status != http.StatusOK {
		t.Fatalf("answer = %d: %s", status, body)
	}
	entries, _ := f.store.Entries(t.Context(), ticket.ID)
	if last := entries[len(entries)-1]; !strings.Contains(last.Body, "Answered on the board: Remove it") {
		t.Fatalf("last entry = %+v", last)
	}
}
