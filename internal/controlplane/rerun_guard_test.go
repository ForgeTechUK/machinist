package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// failJob runs a job that fails, with the note its on_failure hook left.
func (f *fixture) failJob(t *testing.T, id, doctor string) tickets.Ticket {
	t.Helper()
	ticket := f.assign(t, id)
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run == nil {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
	completion := protocol.Completion{State: tickets.RunFailed, Error: "step green: exit 1", FailedStep: "green"}
	if doctor != "" {
		completion.Doctor = json.RawMessage(doctor)
	}
	if err := f.server.engine.Complete(t.Context(), run.RunID, completion); err != nil {
		t.Fatal(err)
	}
	return ticket
}

type fakeMain struct {
	state  string
	others []ghclient.CommitCheck
	err    error
}

func (m fakeMain) BranchHead(context.Context, string, string) (string, error) {
	return factoryMain, m.err
}

func (m fakeMain) CommitChecks(context.Context, string, string) ([]ghclient.CommitCheck, error) {
	return append([]ghclient.CommitCheck{{Name: "ci", State: m.state}}, m.others...), nil
}

func TestAFailedJobRunsAgainOnlyOnceSomethingChanged(t *testing.T) {
	red, green := fakeMain{state: ghclient.CheckFailed}, fakeMain{state: ghclient.CheckPassed}
	for _, test := range []struct {
		name    string
		doctor  string
		main    fakeMain
		refused string
	}{
		{"the work", `{"owner":"work"}`, green, "Nothing has changed since this job failed at green."},
		{"the factory", `{"owner":"factory"}`, green, "no newer factory is installed yet"},
		{"a person", `{"owner":"person"}`, green, "for a person's decision"},
		{"a note from before owners", `{"cause":"work"}`, green, "Nothing has changed"},
		{"the machine", `{"owner":"machine"}`, green, ""},
		{"credit", `{"owner":"credit"}`, green, ""},
		{"a red main", `{"owner":"main"}`, red, "Main's CI is still red"},
		{"a main that is green again", `{"owner":"main"}`, green, ""},
		{"a main with a check still queued", `{"owner":"main"}`, fakeMain{state: ghclient.CheckPassed, others: []ghclient.CommitCheck{{Name: "board", State: ghclient.CheckPending}}}, ""},
		{"a main with a cancelled check", `{"owner":"main"}`, fakeMain{state: ghclient.CheckPassed, others: []ghclient.CommitCheck{{Name: "board", State: ghclient.CheckFailed, Cancelled: true}}}, ""},
		{"a red main with a check still queued", `{"owner":"main"}`, fakeMain{state: ghclient.CheckFailed, others: []ghclient.CommitCheck{{Name: "board", State: ghclient.CheckPending}}}, "Main's CI is still red"},
		{"a main GitHub can't show", `{"owner":"main"}`, fakeMain{state: ghclient.CheckFailed, err: errors.New("502")}, ""},
		{"no note at all", "", green, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			f.server.factoryCI.reader = test.main
			ticket := f.failJob(t, "r1", test.doctor)
			path := "/machinist/jobs/" + ticket.ID + "/rerun"
			response, body := f.call(t, http.MethodPost, path, f.token, nil)
			if test.refused == "" {
				if response.StatusCode != http.StatusOK {
					t.Fatalf("rerun = %d: %s", response.StatusCode, body)
				}
				return
			}
			var refusal struct{ Error, Code string }
			if err := json.Unmarshal(body, &refusal); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusConflict || refusal.Code != "nothing_changed" || !strings.Contains(refusal.Error, test.refused) {
				t.Fatalf("rerun = %d: %s", response.StatusCode, body)
			}
			// Blank is not a note; what changed, or the answer, is.
			if response, body := f.call(t, http.MethodPost, path, f.token, map[string]string{"note": "  "}); response.StatusCode != http.StatusConflict {
				t.Fatalf("rerun with a blank note = %d: %s", response.StatusCode, body)
			}
			if response, body := f.call(t, http.MethodPost, path, f.token, map[string]string{"note": "Use the other table."}); response.StatusCode != http.StatusOK {
				t.Fatalf("rerun with a note = %d: %s", response.StatusCode, body)
			}
		})
	}
}

func TestANewerFactoryLetsAFailedJobRunAgain(t *testing.T) {
	for _, test := range []struct {
		name     string
		state    string
		previous string
		finished time.Duration
		want     int
	}{
		{"installed since", "done", "old", time.Hour, http.StatusOK},
		{"installed before", "done", "old", -time.Hour, http.StatusConflict},
		{"the same commit again", "done", "new", time.Hour, http.StatusConflict},
		{"rolled back", "failed", "old", time.Hour, http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			ticket := f.failJob(t, "r1", `{"owner":"factory"}`)
			spool := t.TempDir()
			f.server.config.Server.FactoryUpdate = spool
			status, err := json.Marshal(FactoryUpdateStatus{State: test.state, SHA: "new", PreviousSHA: test.previous,
				FinishedAt: f.server.clock().Add(test.finished).UTC().Format(time.RFC3339)})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(spool, factoryUpdateStatusFile), status, 0o600); err != nil {
				t.Fatal(err)
			}
			if response, body := f.call(t, http.MethodPost, "/machinist/jobs/"+ticket.ID+"/rerun", f.token, nil); response.StatusCode != test.want {
				t.Fatalf("rerun = %d: %s, want %d", response.StatusCode, body, test.want)
			}
		})
	}
}

func TestTheRerunToolTakesWhatChanged(t *testing.T) {
	f := newFixture(t)
	ticket := f.failJob(t, "r1", `{"owner":"work"}`)
	if result := f.mcpTool(t, f.token, "rerun_job", map[string]any{"job_id": ticket.ID}); !result.IsError || !strings.Contains(result.Content[0].Text, "Nothing has changed") {
		t.Fatalf("result = %+v", result)
	}
	if result := f.mcpTool(t, f.token, "rerun_job", map[string]any{"job_id": ticket.ID, "note": "The table was renamed."}); result.IsError {
		t.Fatalf("result = %+v", result)
	}
}
