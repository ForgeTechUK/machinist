package controlplane

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestPollReturnsNoContentWithoutWork(t *testing.T) {
	f := newFixture(t)
	response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("%d: %s", response.StatusCode, body)
	}
}

// A runner that holds its work, such as on a full disk, is given no run, and
// the fleet shows why.
func TestPollWithAHoldLeavesTheRunQueued(t *testing.T) {
	f := newFixture(t)
	if _, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "T", Body: "Do it", Agent: "default", CreatedBy: "alice", SourceKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	poll := protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}, Hold: "not enough free disk"}
	response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, poll)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("held poll = %d: %s", response.StatusCode, body)
	}
	_, body = f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil)
	if !strings.Contains(string(body), `"hold":"not enough free disk"`) {
		t.Fatalf("runners = %s", body)
	}
	poll.Hold = ""
	if response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, poll); response.StatusCode != http.StatusOK {
		t.Fatalf("poll after the hold = %d: %s", response.StatusCode, body)
	}
}

// A person can pause the fleet to deploy a new build: runners are given no
// new runs, so the ones going finish and each runner empties without a step
// being cut. Resuming gives them work again.
func TestAPausedFleetGivesNoNewRunsUntilResumed(t *testing.T) {
	f := newFixture(t)
	if _, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "T", Body: "Do it", Agent: "default", CreatedBy: "alice", SourceKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	operator := f.newToken(t, "alice", tickets.RoleOperator)
	if response, body := f.call(t, http.MethodPut, "/api/v1/fleet/pause", operator, map[string]string{"reason": "deploy 1fcccea2"}); response.StatusCode != http.StatusOK {
		t.Fatalf("pause = %d: %s", response.StatusCode, body)
	}
	poll := protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}}
	if response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, poll); response.StatusCode != http.StatusNoContent {
		t.Fatalf("poll while paused = %d: %s", response.StatusCode, body)
	}
	if _, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil); !strings.Contains(string(body), `"paused":"deploy 1fcccea2"`) {
		t.Fatalf("runners while paused = %s", body)
	}
	if response, body := f.call(t, http.MethodDelete, "/api/v1/fleet/pause", "", nil); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resume without a token = %d: %s", response.StatusCode, body)
	}
	if response, body := f.call(t, http.MethodDelete, "/api/v1/fleet/pause", operator, nil); response.StatusCode != http.StatusNoContent {
		t.Fatalf("resume = %d: %s", response.StatusCode, body)
	}
	if _, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil); strings.Contains(string(body), `"paused"`) {
		t.Fatalf("runners after resuming = %s", body)
	}
	if response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, poll); response.StatusCode != http.StatusOK {
		t.Fatalf("poll after resuming = %d: %s", response.StatusCode, body)
	}
}

// On 22 December the deploy that had paused the fleet restarted the control
// plane, which lifted the pause: the runners took nine jobs in the seconds
// before they were stopped, and cut them off.
func TestAFleetPauseSurvivesAControlPlaneRestart(t *testing.T) {
	f := newFixture(t)
	operator := f.newToken(t, "alice", tickets.RoleOperator)
	if response, body := f.call(t, http.MethodPut, "/api/v1/fleet/pause", operator, map[string]string{"reason": "deploy", "mode": "steps"}); response.StatusCode != http.StatusOK {
		t.Fatalf("pause = %d: %s", response.StatusCode, body)
	}
	restarted, err := New(testConfig(), f.store, testFactory(), "v1.2.4", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(restarted.Handler())
	t.Cleanup(web.Close)
	f.server, f.http = restarted, web
	if _, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil); !strings.Contains(string(body), `"pause_mode":"steps"`) || !strings.Contains(string(body), `"paused":"deploy"`) {
		t.Fatalf("runners after a restart = %s, want the fleet still paused", body)
	}
}

func TestPollRecordsRunnerAndNamesRunAfterToken(t *testing.T) {
	f := newFixture(t)
	run := f.queueRun(t)
	stored, err := f.store.Run(t.Context(), run.RunID)
	if err != nil || stored.Runner != "runner-1" {
		t.Fatalf("run = %+v, err = %v", stored, err)
	}
	response, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"runner-1"`) || !strings.Contains(string(body), `"harnesses":["steps"]`) {
		t.Fatalf("%d: %s", response.StatusCode, body)
	}
}

func TestRunnersListShowsSlotsJobsAndQueue(t *testing.T) {
	f := newFixture(t)
	run := f.queueRun(t)
	request := protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}, Kind: "kubernetes", Slots: 4}
	if response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, request); response.StatusCode != http.StatusNoContent {
		t.Fatalf("%d: %s", response.StatusCode, body)
	}
	waiting, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "Waiting", Body: "Wait", Agent: "default", CreatedBy: "alice", SourceKey: "api:waiting"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.QueueRun(t.Context(), waiting.ID, "codex"); err != nil {
		t.Fatal(err)
	}
	response, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil)
	var fleet struct {
		Runners []tickets.Runner `json:"runners"`
		Queue   tickets.Queue    `json:"queue"`
	}
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &fleet) != nil || len(fleet.Runners) != 1 {
		t.Fatalf("%d: %s", response.StatusCode, body)
	}
	got := fleet.Runners[0]
	if got.Kind != "kubernetes" || got.Slots != 4 {
		t.Fatalf("runner = %+v", got)
	}
	if len(got.Jobs) != 1 || got.Jobs[0].RunID != run.RunID || got.Jobs[0].TicketID != run.TicketID || got.Jobs[0].StartedAt.IsZero() {
		t.Fatalf("jobs = %+v", got.Jobs)
	}
	if fleet.Queue.Waiting != 1 || fleet.Queue.Oldest == nil {
		t.Fatalf("queue = %+v", fleet.Queue)
	}
}

func TestPollCarriesNoSecrets(t *testing.T) {
	f := newFixture(t)
	run := f.queueRun(t)
	body, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), f.token) || strings.Contains(strings.ToLower(string(body)), "gh_token") {
		t.Fatalf("run carries a secret: %s", body)
	}
}

func TestHeartbeatEventsCompleteLifecycle(t *testing.T) {
	f := newFixture(t)
	run := f.queueRun(t)
	path := "/api/v1/runs/" + run.RunID

	response, body := f.call(t, http.MethodPost, path+"/heartbeat", f.token, struct{}{})
	var beat protocol.HeartbeatResponse
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &beat) != nil || beat.Cancel {
		t.Fatalf("heartbeat = %d: %s", response.StatusCode, body)
	}

	event, _ := json.Marshal(protocol.RunEvent{Sequence: 1, Type: "agent.message"})
	response, body = f.call(t, http.MethodPost, path+"/events", f.token, protocol.RunEventBatch{Events: []json.RawMessage{event}})
	var page protocol.RunEventPage
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &page) != nil || page.Cursor != 1 {
		t.Fatalf("events = %d: %s", response.StatusCode, body)
	}

	// The state after a step: kept while the run runs; a bad one is refused.
	response, body = f.call(t, http.MethodPost, path+"/checkpoint", f.token, protocol.Checkpoint{FailedStep: "review", ControlFiles: map[string]string{"a.md": "x"}})
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("checkpoint = %d: %s", response.StatusCode, body)
	}
	if cp, err := f.store.RunCheckpoint(t.Context(), run.RunID); err != nil || cp.FailedStep != "review" {
		t.Fatalf("stored checkpoint = %+v, err = %v", cp, err)
	}
	response, body = f.call(t, http.MethodPost, path+"/checkpoint", f.token, protocol.Checkpoint{FailedStep: "review", ControlFiles: map[string]string{"../x": "x"}})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("checkpoint outside the control directory = %d: %s", response.StatusCode, body)
	}

	completion := protocol.Completion{State: tickets.RunSucceeded, Report: &protocol.Report{Outcome: "no_change", Summary: "Done"}}
	response, body = f.call(t, http.MethodPost, path+"/complete", f.token, completion)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = %d: %s", response.StatusCode, body)
	}
	assertTicketState(t, f, run, tickets.StateDone)

	if response, body = f.call(t, http.MethodPost, path+"/checkpoint", f.token, protocol.Checkpoint{FailedStep: "review"}); response.StatusCode != http.StatusConflict {
		t.Fatalf("checkpoint after end = %d: %s", response.StatusCode, body)
	}
	for _, suffix := range []string{"/heartbeat", "/complete"} {
		response, body = f.call(t, http.MethodPost, path+suffix, f.token, completion)
		if response.StatusCode != http.StatusConflict {
			t.Fatalf("%s after end = %d: %s", suffix, response.StatusCode, body)
		}
	}
	response, body = f.call(t, http.MethodPost, path+"/events", f.token, protocol.RunEventBatch{Events: []json.RawMessage{event}})
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("events after end = %d: %s", response.StatusCode, body)
	}
}

func assertTicketState(t *testing.T, f *fixture, run runner.RunRequest, want string) {
	t.Helper()
	ticket, err := f.store.Ticket(t.Context(), run.TicketID)
	if err != nil || ticket.State != want {
		t.Fatalf("ticket = %+v, err = %v", ticket, err)
	}
}

func TestRunRouteErrors(t *testing.T) {
	f := newFixture(t)
	if response, body := f.call(t, http.MethodPost, "/api/v1/runs/run_missing/heartbeat", f.token, struct{}{}); response.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown run = %d: %s", response.StatusCode, body)
	}
	run := f.queueRun(t)
	path := "/api/v1/runs/" + run.RunID
	if response, body := f.call(t, http.MethodPost, path+"/complete", f.token, protocol.Completion{State: "exploded"}); response.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad state = %d: %s", response.StatusCode, body)
	}
	bad, _ := json.Marshal(protocol.RunEvent{Sequence: 9, Type: "x"})
	if response, body := f.call(t, http.MethodPost, path+"/events", f.token, protocol.RunEventBatch{Events: []json.RawMessage{bad}}); response.StatusCode != http.StatusBadRequest {
		t.Fatalf("gap = %d: %s", response.StatusCode, body)
	}
	if response, body := f.call(t, http.MethodPost, path+"/complete", f.token, "not an object"); response.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad body = %d: %s", response.StatusCode, body)
	}
}

func TestHeartbeatTellsRunnerToCancel(t *testing.T) {
	f := newFixture(t)
	run := f.queueRun(t)
	if _, err := f.store.Cancel(t.Context(), run.TicketID, "alice"); err != nil {
		t.Fatal(err)
	}
	response, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/heartbeat", f.token, struct{}{})
	var beat protocol.HeartbeatResponse
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &beat) != nil || !beat.Cancel {
		t.Fatalf("heartbeat = %d: %s", response.StatusCode, body)
	}
}

// An operator can remove a runner that is offline and idle, such as an old
// laptop, but not one that is online or still holds a running job.
func TestRemoveRunnerForgetsOnlyAnIdleOfflineRunner(t *testing.T) {
	f := newFixture(t)
	run := f.queueRun(t)
	operator := f.newToken(t, "alice", tickets.RoleOperator)
	remove := func(name string) (*http.Response, []byte) {
		return f.call(t, http.MethodDelete, "/api/v1/runners/"+name, operator, nil)
	}
	if response, body := remove("runner-1"); response.StatusCode != http.StatusConflict || !strings.Contains(string(body), "online") {
		t.Fatalf("removing an online runner = %d: %s", response.StatusCode, body)
	}
	lastWeek := time.Now().Add(-7 * 24 * time.Hour)
	f.store.SetClock(func() time.Time { return lastWeek })
	for _, name := range []string{"runner-1", "old-laptop"} {
		if err := f.store.RecordRunner(t.Context(), name, "local", []string{protocol.StepsHarness}, nil, 1, true); err != nil {
			t.Fatal(err)
		}
	}
	f.store.SetClock(time.Now)
	if response, body := remove("runner-1"); response.StatusCode != http.StatusConflict || !strings.Contains(string(body), "running jobs") {
		t.Fatalf("removing a runner with run %s = %d: %s", run.RunID, response.StatusCode, body)
	}
	if response, body := remove("nobody"); response.StatusCode != http.StatusNotFound {
		t.Fatalf("removing an unknown runner = %d: %s", response.StatusCode, body)
	}
	if response, body := f.call(t, http.MethodDelete, "/api/v1/runners/old-laptop", "", nil); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("removing without a token = %d: %s", response.StatusCode, body)
	}
	response, body := remove("old-laptop")
	var fleet struct {
		Runners []tickets.Runner `json:"runners"`
	}
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &fleet) != nil || len(fleet.Runners) != 1 || fleet.Runners[0].Name != "runner-1" {
		t.Fatalf("removing an idle offline runner = %d: %s", response.StatusCode, body)
	}
}

// A queued job whose agents need a harness no online runner has says which
// one it waits for, on the Runners page and on the job.
func TestQueuedRunsSayWhichHarnessTheyWaitFor(t *testing.T) {
	f := newFixture(t)
	f.server.factory = &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {Name: "default", Steps: []runner.Step{{Name: "work", Run: "machinist agent implement"}}},
			"review":  {Name: "review", Steps: []runner.Step{{Name: "review", Run: "machinist agent review\n# machinist agent agy"}}},
		},
		Agents: map[string]harness.Agent{
			"implement": {Name: "implement", Harness: "claude"},
			"review":    {Name: "review", Harness: "codex"},
			"agy":       {Name: "agy", Harness: "agy"},
		},
	}
	f.server.engine.Factory = f.server.factory
	queue := func(key, preset string) tickets.Ticket {
		t.Helper()
		ticket, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: key, Body: "Do it", Agent: preset, CreatedBy: "alice", SourceKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return ticket
	}
	queue("first", "review")
	review := queue("second", "review")
	implement := queue("third", "default")
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	type fleetView struct {
		Queue tickets.Queue `json:"queue"`
	}
	blocked := func() []tickets.HarnessWait {
		t.Helper()
		response, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil)
		var fleet fleetView
		if response.StatusCode != http.StatusOK || json.Unmarshal(body, &fleet) != nil {
			t.Fatalf("%d: %s", response.StatusCode, body)
		}
		return fleet.Queue.Blocked
	}
	waitingFor := func(id string) []string {
		t.Helper()
		response, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+id, f.token, nil)
		var detail struct {
			WaitingFor []string `json:"waiting_for"`
		}
		if response.StatusCode != http.StatusOK || json.Unmarshal(body, &detail) != nil {
			t.Fatalf("%d: %s", response.StatusCode, body)
		}
		return detail.WaitingFor
	}
	if got := blocked(); len(got) != 0 {
		t.Fatalf("with no runner online the queue waits for any runner, not a harness: %+v", got)
	}
	if err := f.store.RecordRunner(t.Context(), "laptop", "local", []string{protocol.StepsHarness, "claude"}, nil, 1, true); err != nil {
		t.Fatal(err)
	}
	if got := blocked(); len(got) != 1 || !slices.Equal(got[0].Harnesses, []string{"codex"}) || got[0].Waiting != 2 {
		t.Fatalf("blocked = %+v", got)
	}
	if got := waitingFor(review.ID); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("waiting_for = %v", got)
	}
	if got := waitingFor(implement.ID); got != nil {
		t.Fatalf("a job an online runner can take waits for no harness: %v", got)
	}
	if err := f.store.RecordRunner(t.Context(), "laptop", "local", []string{protocol.StepsHarness, "claude", "codex"}, nil, 1, true); err != nil {
		t.Fatal(err)
	}
	if got := blocked(); len(got) != 0 {
		t.Fatalf("blocked = %+v", got)
	}
}

func TestBlockedQueueAccountsForTicketHarnessOverrides(t *testing.T) {
	f := newFixture(t)
	f.server.factory = &factory.Factory{
		Presets: map[string]factory.Preset{
			"claude-preset": {Name: "claude-preset", Steps: []runner.Step{{Name: "implement", Run: "machinist agent coder"}}},
			"codex-preset":  {Name: "codex-preset", Steps: []runner.Step{{Name: "review", Run: "machinist agent reviewer"}}},
		},
		Agents: map[string]harness.Agent{
			"coder":    {Name: "coder", Harness: "claude"},
			"reviewer": {Name: "reviewer", Harness: "codex"},
		},
	}
	f.server.engine.Factory = f.server.factory

	// Claude preset overridden to codex -> blocked when only claude runner is online.
	if _, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "schedule:override-to-codex", Origin: tickets.OriginSchedule, Repo: "owner/repo",
		Title: "override-to-codex", Body: "Run with codex", Agent: "claude-preset", Harness: "codex",
		CreatedBy: "alice", SourceKey: "override-to-codex",
	}); err != nil {
		t.Fatal(err)
	}
	// Codex preset overridden to claude -> NOT blocked when claude runner is online.
	if _, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "schedule:override-to-claude", Origin: tickets.OriginSchedule, Repo: "owner/repo",
		Title: "override-to-claude", Body: "Run with claude", Agent: "codex-preset", Harness: "claude",
		CreatedBy: "alice", SourceKey: "override-to-claude",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordRunner(t.Context(), "claude-only", "local", []string{protocol.StepsHarness, "claude"}, nil, 1, true); err != nil {
		t.Fatal(err)
	}

	response, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil)
	var fleet struct {
		Queue tickets.Queue `json:"queue"`
	}
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &fleet) != nil {
		t.Fatalf("%d: %s", response.StatusCode, body)
	}
	if len(fleet.Queue.Blocked) != 1 || !slices.Equal(fleet.Queue.Blocked[0].Harnesses, []string{"codex"}) || fleet.Queue.Blocked[0].Waiting != 1 {
		t.Fatalf("blocked = %+v, want 1 waiting for [codex]", fleet.Queue.Blocked)
	}
}

func TestMissingHarnessesNamesWhatTheClosestRunnerLacks(t *testing.T) {
	probed := func(harnesses ...string) tickets.Runner { return tickets.Runner{Harnesses: harnesses, Probed: true} }
	needs := []string{"agy", "claude", "codex"}
	for _, test := range []struct {
		name   string
		online []tickets.Runner
		want   []string
	}{
		{"no runner online", nil, nil},
		{"a runner has them all", []tickets.Runner{probed("claude"), probed("agy", "claude", "codex")}, nil},
		{"a runner that did not look may have them", []tickets.Runner{probed(), {}}, nil},
		{"the closest runner", []tickets.Runner{probed("claude"), probed("agy", "claude"), probed("codex")}, []string{"codex"}},
		{"the first of equals", []tickets.Runner{probed("claude"), probed("codex")}, []string{"agy", "codex"}},
	} {
		if got := missingHarnesses(test.online, needs); !slices.Equal(got, test.want) {
			t.Errorf("%s: missing = %v, want %v", test.name, got, test.want)
		}
	}
	if got := missingHarnesses([]tickets.Runner{probed()}, nil); got != nil {
		t.Errorf("a job that needs nothing: missing = %v", got)
	}
}

func TestPollRecordsLabelsAndSurfacesMissingRunsOnLabels(t *testing.T) {
	f := newFixture(t)
	f.server.factory = &factory.Factory{
		Presets: map[string]factory.Preset{
			"ios":     {Name: "ios", RunsOn: []string{"arm64", "macos"}, Steps: []runner.Step{{Name: "build", Run: "xcodebuild"}}},
			"default": {Name: "default", Steps: []runner.Step{{Name: "work", Run: "echo hi"}}},
		},
	}
	f.server.engine.Factory = f.server.factory

	// Poll rejects invalid labels.
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness},
		Labels:    []string{"bad label"},
	}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad labels poll = %d: %s", resp.StatusCode, body)
	}

	// Poll normalizes and records runner labels.
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness},
		Labels:    []string{" MacOS ", "macos"},
		Kind:      "local",
		Slots:     2,
		Probed:    true,
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("poll = %d: %s", resp.StatusCode, body)
	}

	iosTicket, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "api", Repo: "owner/repo", Title: "iOS build", Body: "Build", Agent: "ios", CreatedBy: "alice", SourceKey: "ios-blocked",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Runner only has [macos], so ios job (needs [arm64, macos]) is waiting for [arm64].
	resp, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil)
	var fleet struct {
		Runners []tickets.Runner `json:"runners"`
		Queue   tickets.Queue    `json:"queue"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &fleet) != nil {
		t.Fatalf("%d: %s", resp.StatusCode, body)
	}
	if len(fleet.Runners) != 1 || !slices.Equal(fleet.Runners[0].Labels, []string{"macos"}) {
		t.Fatalf("runners = %+v", fleet.Runners)
	}
	if len(fleet.Queue.Blocked) != 1 || !slices.Equal(fleet.Queue.Blocked[0].Labels, []string{"arm64"}) || len(fleet.Queue.Blocked[0].Harnesses) != 0 || fleet.Queue.Blocked[0].Waiting != 1 {
		t.Fatalf("blocked = %+v", fleet.Queue.Blocked)
	}

	resp, body = f.call(t, http.MethodGet, "/api/v1/tickets/"+iosTicket.ID, f.token, nil)
	var detail struct {
		RunsOn           []string `json:"runs_on"`
		WaitingFor       []string `json:"waiting_for"`
		WaitingForLabels []string `json:"waiting_for_labels"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &detail) != nil {
		t.Fatalf("%d: %s", resp.StatusCode, body)
	}
	if !slices.Equal(detail.RunsOn, []string{"arm64", "macos"}) || len(detail.WaitingFor) != 0 || !slices.Equal(detail.WaitingForLabels, []string{"arm64"}) {
		t.Fatalf("detail = %+v", detail)
	}

	// Once the runner advertises both labels, polling claims the job.
	resp, body = f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness},
		Labels:    []string{"macos", "arm64"},
		Kind:      "local",
		Slots:     2,
		Probed:    true,
	})
	var claimed runner.RunRequest
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &claimed) != nil || claimed.TicketID != iosTicket.ID {
		t.Fatalf("claim = %d: %s", resp.StatusCode, body)
	}
}

func TestDrainPRQueueModeReachesTheNextRun(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		method string
		on     bool
	}{{http.MethodGet, false}, {http.MethodPut, true}, {http.MethodDelete, false}} {
		response, body := f.call(t, tc.method, "/api/v1/fleet/drain", f.token, nil)
		var got tickets.Switch
		if err := json.Unmarshal(body, &got); response.StatusCode != http.StatusOK || err != nil || got.On != tc.on {
			t.Fatalf("%s drain = %d %s, err = %v; want on = %v", tc.method, response.StatusCode, body, err, tc.on)
		}
		f.assign(t, "drain-"+tc.method)
		if err := f.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		response, body = f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}, Slots: 1})
		var run runner.RunRequest
		if err := json.Unmarshal(body, &run); response.StatusCode != http.StatusOK || err != nil || run.Drain != tc.on || run.Turbo {
			t.Fatalf("poll after %s = %d %s, err = %v; want drain = %v and turbo off", tc.method, response.StatusCode, body, err, tc.on)
		}
	}
}

func TestAFleetSwitchReachesARunnersRunAndItsHeartbeats(t *testing.T) {
	for path, says := range map[string]struct {
		run  func(runner.RunRequest) bool
		beat func(protocol.HeartbeatResponse) bool
	}{
		"/api/v1/fleet/turbo": {
			func(run runner.RunRequest) bool { return run.Turbo && !run.SkipAgy },
			func(beat protocol.HeartbeatResponse) bool { return beat.Turbo && !beat.SkipAgy },
		},
		"/api/v1/fleet/skip-agy": {
			func(run runner.RunRequest) bool { return run.SkipAgy && !run.Turbo },
			func(beat protocol.HeartbeatResponse) bool { return beat.SkipAgy && !beat.Turbo },
		},
	} {
		t.Run(path, func(t *testing.T) { fleetSwitchReachesRunner(t, path, says.run, says.beat) })
	}
}

func fleetSwitchReachesRunner(t *testing.T, path string, inRun func(runner.RunRequest) bool, inBeat func(protocol.HeartbeatResponse) bool) {
	t.Helper()
	f := newFixture(t)
	state := func() (got tickets.Switch) {
		t.Helper()
		response, body := f.call(t, http.MethodGet, path, f.token, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("get the switch = %d: %s", response.StatusCode, body)
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if state().On {
		t.Fatal("the switch starts on")
	}
	if response, body := f.call(t, http.MethodPut, path, f.token, nil); response.StatusCode != http.StatusOK {
		t.Fatalf("turn on = %d: %s", response.StatusCode, body)
	}
	if got := state(); !got.On || got.By == "" || got.At == nil {
		t.Fatalf("the switch = %+v, want it on, with who and when", got)
	}
	// A run given out says so, and so does each heartbeat.
	f.assign(t, "switched")
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}, Slots: 1})
	var run runner.RunRequest
	if err := json.Unmarshal(body, &run); response.StatusCode != http.StatusOK || err != nil || !inRun(run) {
		t.Fatalf("poll = %d %s, err = %v; want a run that says the switch is on", response.StatusCode, body, err)
	}
	beat := func() bool {
		t.Helper()
		var reply protocol.HeartbeatResponse
		response, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/heartbeat", f.token, struct{}{})
		if err := json.Unmarshal(body, &reply); response.StatusCode != http.StatusOK || err != nil {
			t.Fatalf("heartbeat = %d: %s", response.StatusCode, body)
		}
		return inBeat(reply)
	}
	if !beat() {
		t.Fatal("the heartbeat does not say the switch is on")
	}
	if response, body := f.call(t, http.MethodDelete, path, f.token, nil); response.StatusCode != http.StatusOK {
		t.Fatalf("turn off = %d: %s", response.StatusCode, body)
	}
	if state().On || beat() {
		t.Fatal("the switch stayed on")
	}
}
