package dockerguard

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeDocker is a Docker API on a unix socket: objects with labels, and a
// record of what reached it.
type fakeDocker struct {
	mu      sync.Mutex
	labels  map[string]map[string]string // "containers/abc" -> labels
	reached []string
	created map[string]any
	query   url.Values
}

func startFakeDocker(t *testing.T) (*fakeDocker, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "dg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "docker.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDocker{labels: map[string]map[string]string{}}
	server := &http.Server{Handler: f}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return f, path
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := versionPrefix.ReplaceAllString(r.URL.Path, "")
	f.reached = append(f.reached, r.Method+" "+path)
	f.query = r.URL.Query()
	object := func(kind, name string) (map[string]string, bool) {
		labels, ok := f.labels[kind+"/"+name]
		return labels, ok
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/create"):
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.created = body
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"new"}`)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/json") && strings.HasPrefix(path, "/containers/") && path != "/containers/json":
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
		labels, ok := object("containers", name)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Config": map[string]any{"Labels": labels}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/"):
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
		labels, ok := object("images", name)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Config": map[string]any{"Labels": labels}})
	case r.Method == http.MethodGet && (strings.HasPrefix(path, "/networks/") || strings.HasPrefix(path, "/volumes/")):
		kind, name, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		labels, ok := object(kind, name)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Labels": labels})
	case r.Method == http.MethodGet && path == "/containers/json":
		var out []map[string]any
		for key, labels := range f.labels {
			if name, ok := strings.CutPrefix(key, "containers/"); ok && matches(labels, r.URL.Query().Get("filters")) {
				out = append(out, map[string]any{"Id": name})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && path == "/networks":
		var out []map[string]any
		for key, labels := range f.labels {
			if name, ok := strings.CutPrefix(key, "networks/"); ok && matches(labels, r.URL.Query().Get("filters")) {
				out = append(out, map[string]any{"Id": name})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && path == "/volumes":
		var out []map[string]any
		for key, labels := range f.labels {
			if name, ok := strings.CutPrefix(key, "volumes/"); ok && matches(labels, r.URL.Query().Get("filters")) {
				out = append(out, map[string]any{"Name": name})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": out})
	case r.Method == http.MethodDelete:
		key := strings.TrimPrefix(path, "/")
		delete(f.labels, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func matches(labels map[string]string, filters string) bool {
	var parsed struct{ Label []string }
	_ = json.Unmarshal([]byte(filters), &parsed)
	for _, want := range parsed.Label {
		key, value, _ := strings.Cut(want, "=")
		if labels[key] != value {
			return false
		}
	}
	return true
}

func (f *fakeDocker) seen(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, reached := range f.reached {
		if reached == call {
			return true
		}
	}
	return false
}

func guarded(t *testing.T, upstream string) *http.Client {
	t.Helper()
	path := filepath.Join(filepath.Dir(upstream), "run.sock")
	guard, err := Start(upstream, path, "run_a", "devvm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guard.Close)
	return Client(path)
}

func call(t *testing.T, client *http.Client, method, path, body string) int {
	t.Helper()
	request, err := http.NewRequest(method, "http://docker"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

func TestARunLabelsWhatItCreatesAndRemovesOnlyThat(t *testing.T) {
	docker, upstream := startFakeDocker(t)
	docker.labels["containers/mine"] = map[string]string{RunLabel: "run_a"}
	docker.labels["containers/theirs"] = map[string]string{RunLabel: "run_b"}
	docker.labels["containers/unlabelled"] = map[string]string{}
	docker.labels["volumes/shared"] = map[string]string{}
	docker.labels["images/nats:2.10"] = map[string]string{}
	docker.labels["images/registry.local/built:1"] = map[string]string{RunLabel: "run_a"}
	client := guarded(t, upstream)

	if code := call(t, client, http.MethodPost, "/v1.47/containers/create?name=db", `{"Image":"nats","Labels":{"org.testcontainers":"true"}}`); code != http.StatusCreated {
		t.Fatalf("create = %d", code)
	}
	labels := docker.created["Labels"].(map[string]any)
	if labels[RunLabel] != "run_a" || labels[RunnerLabel] != "devvm" || labels["org.testcontainers"] != "true" {
		t.Fatalf("created with labels %v", labels)
	}

	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodDelete, "/v1.47/containers/mine?force=1", http.StatusNoContent},
		{http.MethodDelete, "/v1.47/containers/theirs?force=1", http.StatusForbidden},
		{http.MethodPost, "/v1.47/containers/theirs/kill", http.StatusForbidden},
		{http.MethodDelete, "/v1.47/containers/unlabelled", http.StatusForbidden},
		{http.MethodDelete, "/v1.47/volumes/shared", http.StatusForbidden},
		{http.MethodDelete, "/v1.47/images/nats:2.10", http.StatusForbidden},
		{http.MethodDelete, "/v1.47/images/registry.local/built:1", http.StatusNoContent},
		{http.MethodPost, "/v1.47/images/prune", http.StatusForbidden},
		{http.MethodDelete, "/v1.47/containers/gone", http.StatusNoContent},
		{http.MethodGet, "/v1.47/containers/theirs/json", http.StatusOK},
	} {
		if got := call(t, client, c.method, c.path, ""); got != c.want {
			t.Errorf("%s %s = %d; want %d", c.method, c.path, got, c.want)
		}
	}
	if docker.seen("DELETE /containers/theirs") || docker.seen("DELETE /images/nats:2.10") {
		t.Fatal("a refused removal reached Docker")
	}

	call(t, client, http.MethodPost, "/v1.47/containers/prune", "")
	if f := docker.query.Get("filters"); !strings.Contains(f, RunLabel+"=run_a") {
		t.Fatalf("container prune filters = %q; want this run's label", f)
	}
	call(t, client, http.MethodPost, "/v1.47/build?t=x&labels=%7B%22a%22%3A%22b%22%7D", "")
	built := map[string]string{}
	_ = json.Unmarshal([]byte(docker.query.Get("labels")), &built)
	if built["a"] != "b" || built[RunLabel] != "run_a" {
		t.Fatalf("build labels = %v", built)
	}
}

func TestSweepRemovesOnlyTheRunnersOwnLeftovers(t *testing.T) {
	docker, upstream := startFakeDocker(t)
	docker.labels["containers/c1"] = map[string]string{RunLabel: "run_a", RunnerLabel: "devvm"}
	docker.labels["containers/c2"] = map[string]string{RunLabel: "run_b", RunnerLabel: "devvm"}
	docker.labels["containers/other"] = map[string]string{RunLabel: "run_c", RunnerLabel: "dispatch"}
	docker.labels["networks/n1"] = map[string]string{RunLabel: "run_a", RunnerLabel: "devvm"}
	docker.labels["volumes/v1"] = map[string]string{RunLabel: "run_a", RunnerLabel: "devvm"}
	docker.labels["volumes/shared"] = map[string]string{}

	removed, err := Sweep(t.Context(), upstream, "devvm", "run_a")
	if err != nil || removed != 3 {
		t.Fatalf("swept %d, %v; want run_a's container, network and volume", removed, err)
	}
	if _, ok := docker.labels["containers/c2"]; !ok {
		t.Fatal("a run's sweep removed another run's container")
	}
	removed, err = Sweep(t.Context(), upstream, "devvm", "")
	if err != nil || removed != 1 {
		t.Fatalf("the runner's start sweep removed %d, %v; want its one leftover", removed, err)
	}
	for _, key := range []string{"containers/other", "volumes/shared"} {
		if _, ok := docker.labels[key]; !ok {
			t.Fatalf("%s was swept, but isn't this runner's", key)
		}
	}
}
