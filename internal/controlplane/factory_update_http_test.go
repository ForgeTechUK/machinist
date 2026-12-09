package controlplane

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (rf *reloadFixture) enableFactoryUpdate(t *testing.T) string {
	t.Helper()
	spool := filepath.Join(rf.dir, "factory-update")
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(rf.configPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, rf.configPath, strings.Replace(string(config), "  factory: factory\n", "  factory: factory\n  factory_update: factory-update\n", 1))
	if status, _, msg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("reload: %d %s", status, msg)
	}
	return spool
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
	if !view.Configured || view.Pending == nil || view.Pending.Ref != "main" || view.Pending.RequestedBy == "" {
		t.Fatalf("view = %+v", view)
	}
	written, err := os.ReadFile(filepath.Join(spool, "request.json"))
	if err != nil || !strings.Contains(string(written), `"ref":"main"`) {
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
