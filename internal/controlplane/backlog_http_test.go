package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/tickets"
)

const sampleBacklog = `{"generated_at":"2026-12-07T10:00:00Z","queued":[
 {"number":11,"title":"First","next":true},
 {"number":12,"title":"Second","next":true},
 {"number":13,"title":"Third","epic":4}],
 "blocked":[{"number":20,"title":"Waits","reason":"blocked by #11","blocked_by":[11]}],
 "human":[{"number":30,"title":"Mine","reason":"claimed by someone","claimed":true}]}`

func TestBacklogsKeepExtraFieldsAndSurviveARestart(t *testing.T) {
	database := filepath.Join(t.TempDir(), "machinist.db")
	b := newBacklogs(database)
	if err := b.put("Acme/App", "schedule:dispatch", json.RawMessage(sampleBacklog)); err != nil {
		t.Fatal(err)
	}
	again := newBacklogs(database)
	got := again.list()
	if len(got) != 1 || got[0].Repo != "Acme/App" || len(got[0].Queued) != 3 || len(got[0].Blocked) != 1 || len(got[0].Human) != 1 {
		t.Fatalf("reloaded backlog = %+v", got)
	}
	body, err := json.Marshal(got[0].Blocked[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"title":"Waits"`, `"reason":"blocked by #11"`, `"blocked_by":[11]`, `"number":20`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("blocked item %s lost %s", body, want)
		}
	}
	if human, _ := json.Marshal(got[0].Human[0]); !strings.Contains(string(human), `"claimed":true`) {
		t.Fatalf("human item %s lost claimed", human)
	}
}

func TestPrioritiseMovesAnIssueToTheTopAndKeepsTheNextUpCount(t *testing.T) {
	b := newBacklogs("")
	if err := b.put("acme/app", "", json.RawMessage(sampleBacklog)); err != nil {
		t.Fatal(err)
	}
	if !b.prioritise("ACME/app", 13) {
		t.Fatal("prioritise(13) = false, want true")
	}
	if b.prioritise("acme/app", 20) {
		t.Fatal("a blocked issue was prioritised")
	}
	queued := b.list()[0].Queued
	numbers := [3]int{queued[0].Number, queued[1].Number, queued[2].Number}
	if numbers != [3]int{13, 11, 12} {
		t.Fatalf("order = %v, want [13 11 12]", numbers)
	}
	if !queued[0].Priority || !queued[0].Next || !queued[1].Next || queued[2].Next {
		t.Fatalf("flags = %+v", queued)
	}
}

func TestBypassLetsAnIssueThroughInItsPlace(t *testing.T) {
	b := newBacklogs("")
	if err := b.put("acme/app", "", json.RawMessage(sampleBacklog)); err != nil {
		t.Fatal(err)
	}
	if !b.bypass("ACME/app", 13) || b.bypass("acme/app", 20) || b.bypass("other/app", 13) {
		t.Fatal("want 13 let through, and neither a blocked issue nor another repository's")
	}
	queued := b.list()[0].Queued
	if queued[2].Number != 13 || !queued[2].Bypass || !queued[2].Next || queued[0].Bypass {
		t.Fatalf("queued = %+v, want 13 marked in its place", queued)
	}
	if body, _ := json.Marshal(queued[2]); !strings.Contains(string(body), `"bypass":true`) {
		t.Fatalf("item %s does not say it was let through", body)
	}
}

func TestMarkingAnIssueThatIsNotQueuedIsRefused(t *testing.T) {
	s := &Server{config: config.Config{GitHub: config.GitHub{Repositories: []string{"acme/app"}}}, backlog: newBacklogs("")}
	if err := s.backlog.put("acme/app", "", json.RawMessage(sampleBacklog)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"repo":"other/app","number":11}`, http.StatusBadRequest},
		{`{"repo":"acme/app","number":0}`, http.StatusBadRequest},
		{`{"repo":"acme/app","number":20}`, http.StatusNotFound},
	} {
		for name, mark := range map[string]func(http.ResponseWriter, *http.Request, string){"next": s.doNext, "bypass": s.bypassDrain} {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/backlog/"+name, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			mark(w, r, "test")
			if w.Code != tc.want {
				t.Fatalf("%s %s: status %d, want %d (%s)", name, tc.body, w.Code, tc.want, w.Body)
			}
		}
	}
}

func TestTheBoardSeesTheLastDispatchAndCanLeaveItsJobsOut(t *testing.T) {
	store := openTestStore(t)
	ctx := t.Context()
	for _, intake := range []string{"schedule:dispatch", "api"} {
		if _, _, err := store.CreateTicket(ctx, tickets.NewTicket{Source: intake, Repo: "acme/app", Title: intake, Body: "Run", Agent: "default", CreatedBy: "test", SourceKey: intake}); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{store: store, backlog: newBacklogs("")}
	if err := s.backlog.put("acme/app", "schedule:dispatch", json.RawMessage(sampleBacklog)); err != nil {
		t.Fatal(err)
	}
	got := s.withLastRuns(httptest.NewRequest(http.MethodGet, "/api/v1/backlog", nil), s.backlog.list())
	if got[0].LastRun == nil || got[0].LastRun.State != tickets.StateWorking {
		t.Fatalf("last run = %+v", got[0].LastRun)
	}
	page, err := store.ListTicketsPage(ctx, tickets.TicketFilter{ExcludeIntakes: []string{tickets.ScheduleIntake("dispatch")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Tickets) != 1 || page.Tickets[0].Source != "api" {
		t.Fatalf("tickets = %+v", page.Tickets)
	}
}
