package controlplane

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// factoryMain is the head of main in the fake factory repository.
var factoryMain = strings.Repeat("e5", 20)

// enableFactoryUpdate turns on Update factory for owner/factory, whose main
// the fake GitHub has at factoryMain with green CI, and makes the CI wait
// quick.
func (rf *reloadFixture) enableFactoryUpdate(t *testing.T) string {
	t.Helper()
	return rf.enableFactoryUpdateFor(t, "owner/factory")
}

func (rf *reloadFixture) enableFactoryUpdateFor(t *testing.T, repository string) string {
	t.Helper()
	spool := filepath.Join(rf.dir, "factory-update")
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(rf.configPath)
	if err != nil {
		t.Fatal(err)
	}
	keys := "  factory: factory\n  factory_update: factory-update\n"
	if repository != "" {
		keys += "  factory_repository: " + repository + "\n"
	}
	writeFile(t, rf.configPath, strings.Replace(string(config), "  factory: factory\n", keys, 1))
	if status, _, msg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("reload: %d %s", status, msg)
	}
	rf.github.SetHead(factoryMain)
	rf.setFactoryCI(t, map[string]any{"name": "test", "status": "completed", "conclusion": "success"})
	gate := &rf.server.factoryCI
	gate.mu.Lock()
	gate.poll, gate.limit = 10*time.Millisecond, 2*time.Second
	gate.mu.Unlock()
	return spool
}

func (rf *reloadFixture) setFactoryCI(t *testing.T, runs ...map[string]any) {
	t.Helper()
	rf.github.SetCheckRuns(runs)
}

func (rf *reloadFixture) factoryUpdate(t *testing.T) FactoryUpdateView {
	t.Helper()
	resp, body := rf.call(t, http.MethodGet, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get = %d %s", resp.StatusCode, body)
	}
	return decodeFactoryUpdate(t, body)
}

// awaitFactoryUpdate polls the panel until done says so.
func (rf *reloadFixture) awaitFactoryUpdate(t *testing.T, done func(FactoryUpdateView) bool) FactoryUpdateView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		view := rf.factoryUpdate(t)
		if done(view) {
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("view = %+v", view)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readRequest(t *testing.T, spool string) (FactoryUpdateRequest, bool) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(spool, "request.json"))
	if os.IsNotExist(err) {
		return FactoryUpdateRequest{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var request FactoryUpdateRequest
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("request.json = %s: %v", body, err)
	}
	return request, true
}

func decodeFactoryUpdate(t *testing.T, body []byte) FactoryUpdateView {
	t.Helper()
	var view FactoryUpdateView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return view
}

func TestFactoryUpdateIsOffUntilConfigured(t *testing.T) {
	rf := newReloadFixture(t)
	resp, body := rf.call(t, http.MethodGet, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusOK || decodeFactoryUpdate(t, body).Configured {
		t.Fatalf("get = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "server.factory_update") {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
}

func TestFactoryUpdateDropsOneRequestAndShowsTheUpdatersStatus(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)

	resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
	view := decodeFactoryUpdate(t, body)
	if !view.Configured || view.Repository != "owner/factory" || view.Pending == nil || view.Pending.Ref != "main" || view.Pending.SHA != factoryMain || view.Pending.RequestedBy == "" || view.CI != nil {
		t.Fatalf("view = %+v", view)
	}
	// The updater is asked for the green commit, not whatever main is by then.
	written, err := os.ReadFile(filepath.Join(spool, "request.json"))
	if err != nil || !strings.Contains(string(written), `"ref":"main"`) || !strings.Contains(string(written), `"sha":"`+factoryMain+`"`) {
		t.Fatalf("request.json = %s (%v)", written, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(spool, ".request-*")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}

	// A second press while the first waits is refused.
	resp, body = rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second post = %d %s", resp.StatusCode, body)
	}

	// The updater picks it up and reports it running: still refused.
	if err := os.Remove(filepath.Join(spool, "request.json")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(spool, "status.json"), `{"state":"running","requested_by":"alice"}`)
	resp, _ = rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("post while running = %d", resp.StatusCode)
	}

	// Done: the panel shows what changed, and a new request is accepted.
	writeFile(t, filepath.Join(spool, "status.json"), `{"state":"done","sha":"eb0e50b","previous_sha":"fad7637","changed":["factory/scripts/gates.py"],"message":"Installed eb0e50b and reloaded.","reload":"script updated: gates.py"}`)
	resp, body = rf.call(t, http.MethodGet, "/api/v1/factory/update", rf.token, nil)
	view = decodeFactoryUpdate(t, body)
	if resp.StatusCode != http.StatusOK || view.Status == nil || view.Status.SHA != "eb0e50b" || len(view.Status.Changed) != 1 || view.Pending != nil {
		t.Fatalf("get = %d %+v", resp.StatusCode, view)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("post after done = %d %s", resp.StatusCode, body)
	}
}

func TestFactoryUpdateReportsAnUnreadableStatus(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)
	writeFile(t, filepath.Join(spool, "status.json"), "{not json")
	resp, body := rf.call(t, http.MethodGet, "/api/v1/factory/update", rf.token, nil)
	if view := decodeFactoryUpdate(t, body); resp.StatusCode != http.StatusOK || !strings.Contains(view.Error, "status.json") {
		t.Fatalf("get = %d %s", resp.StatusCode, body)
	}
	resp, _ = rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("post with a broken status = %d", resp.StatusCode)
	}
}

func TestFactoryUpdateNeedsTheFactoryRepository(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdateFor(t, "")
	resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "server.factory_repository") {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
	if _, found := readRequest(t, spool); found {
		t.Fatal("an update was asked for with no CI to check")
	}
}

// Red CI on main refuses the update and names the failing checks.
func TestFactoryUpdateRefusesRedCI(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)
	rf.setFactoryCI(t,
		map[string]any{"name": "test", "status": "completed", "conclusion": "success"},
		map[string]any{"name": "lint", "status": "completed", "conclusion": "failure"},
		map[string]any{"name": "scripts", "status": "completed", "conclusion": "timed_out"},
	)
	resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "CI failed on main at e5e5e5e") || !strings.Contains(string(body), "lint, scripts") {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
	if _, found := readRequest(t, spool); found {
		t.Fatal("red CI was installed")
	}
	view := rf.factoryUpdate(t)
	if view.CI == nil || view.CI.State != factoryCIFailed || !slices.Equal(view.CI.Failing, []string{"lint", "scripts"}) || view.CI.SHA != factoryMain {
		t.Fatalf("ci = %+v", view.CI)
	}

	// Once main is green again, the next press goes through.
	rf.setFactoryCI(t, map[string]any{"name": "test", "status": "completed", "conclusion": "success"})
	resp, body = rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusAccepted || decodeFactoryUpdate(t, body).CI != nil {
		t.Fatalf("post when green = %d %s", resp.StatusCode, body)
	}
	if request, found := readRequest(t, spool); !found || request.SHA != factoryMain {
		t.Fatalf("request = %+v, found = %v", request, found)
	}
}

// Checks still running hold the update, which goes ahead by itself once
// they pass.
func TestFactoryUpdateWaitsForPendingCI(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)
	rf.setFactoryCI(t,
		map[string]any{"name": "test", "status": "completed", "conclusion": "success"},
		map[string]any{"name": "e2e", "status": "in_progress"},
	)
	resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
	view := decodeFactoryUpdate(t, body)
	if view.CI == nil || view.CI.State != factoryCIWaiting || view.CI.SHA != factoryMain || !slices.Equal(view.CI.Pending, []string{"e2e"}) || view.CI.Until == "" || view.Pending != nil {
		t.Fatalf("view = %+v", view)
	}
	if _, found := readRequest(t, spool); found {
		t.Fatal("an update was asked for before CI finished")
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "already waiting for CI on main at e5e5e5e") {
		t.Fatalf("second post = %d %s", resp.StatusCode, body)
	}

	rf.setFactoryCI(t,
		map[string]any{"name": "test", "status": "completed", "conclusion": "success"},
		map[string]any{"name": "e2e", "status": "completed", "conclusion": "success"},
	)
	view = rf.awaitFactoryUpdate(t, func(view FactoryUpdateView) bool { return view.Pending != nil })
	if view.CI != nil || view.Pending.SHA != factoryMain {
		t.Fatalf("view = %+v", view)
	}
}

// A check that fails while the update waits ends the wait with its name.
func TestFactoryUpdateStopsWaitingWhenCIGoesRed(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)
	rf.setFactoryCI(t, map[string]any{"name": "e2e", "status": "queued"})
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
	rf.setFactoryCI(t, map[string]any{"name": "e2e", "status": "completed", "conclusion": "failure"})
	view := rf.awaitFactoryUpdate(t, func(view FactoryUpdateView) bool { return view.CI != nil && view.CI.State == factoryCIFailed })
	if !slices.Equal(view.CI.Failing, []string{"e2e"}) || !strings.Contains(view.CI.Message, "CI failed on main at e5e5e5e (e2e)") {
		t.Fatalf("ci = %+v", view.CI)
	}
	if _, found := readRequest(t, spool); found {
		t.Fatal("red CI was installed")
	}
}

// A commit CI has not reached yet waits like a running check, and a wait
// that outlasts its limit gives up and says to try again.
func TestFactoryUpdateGivesUpWhenCINeverFinishes(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)
	rf.setFactoryCI(t)
	gate := &rf.server.factoryCI
	gate.mu.Lock()
	gate.limit = 100 * time.Millisecond
	gate.mu.Unlock()
	resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if view := decodeFactoryUpdate(t, body); resp.StatusCode != http.StatusAccepted || view.CI == nil || view.CI.State != factoryCIWaiting {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
	view := rf.awaitFactoryUpdate(t, func(view FactoryUpdateView) bool { return view.CI != nil && view.CI.State == factoryCIFailed })
	if !strings.Contains(view.CI.Message, "did not finish within 100ms") {
		t.Fatalf("ci = %+v", view.CI)
	}
	if _, found := readRequest(t, spool); found {
		t.Fatal("an update was asked for with no CI")
	}
}

// A refusal stops showing once an update runs after it.
func TestFactoryUpdateForgetsARefusalOnceAnUpdateRuns(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)
	rf.setFactoryCI(t, map[string]any{"name": "lint", "status": "completed", "conclusion": "failure"})
	if resp, _ := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("post = %d", resp.StatusCode)
	}
	if view := rf.factoryUpdate(t); view.CI == nil {
		t.Fatal("the refusal is not shown")
	}
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	writeFile(t, filepath.Join(spool, "status.json"), `{"state":"done","sha":"eb0e50b","started_at":"`+later+`","finished_at":"`+later+`"}`)
	if view := rf.factoryUpdate(t); view.CI != nil || view.Status == nil {
		t.Fatalf("view = %+v", view)
	}
}

func TestFactoryUpdateSaysWhenGitHubCannotBeRead(t *testing.T) {
	rf := newReloadFixture(t)
	spool := rf.enableFactoryUpdate(t)
	rf.github.FailOn("commits/main", "gh: Server Error (HTTP 502)")
	resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "could not read main of owner/factory") {
		t.Fatalf("post = %d %s", resp.StatusCode, body)
	}
	if _, found := readRequest(t, spool); found {
		t.Fatal("an update was asked for unchecked")
	}
	// The press is over: the next one is not refused as already waiting.
	rf.github.Recover()
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/factory/update", rf.token, nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("post after recovery = %d %s", resp.StatusCode, body)
	}
}
