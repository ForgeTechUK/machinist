// Package dockerguard gives each run its own Docker socket, a proxy in front
// of the machine's, so jobs that share one Docker can't remove each other's
// work. Everything a run creates through it is labelled with the run and the
// runner. A run may remove, stop or prune only what carries its own label,
// and never an image it didn't build. When the run ends, however it ends, the
// runner removes everything labelled with it; at start it removes what its
// runs left before a crash.
package dockerguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// RunLabel holds the run that created a Docker object.
	RunLabel = "machinist.run"
	// RunnerLabel holds the runner whose run created it, so one runner's
	// sweep never touches another's on the same machine.
	RunnerLabel = "machinist.runner"
)

// DefaultSocket is the machine's Docker socket.
const DefaultSocket = "/var/run/docker.sock"

var errNotFound = errors.New("no such object")

// maxBody caps a create request's body the proxy reads to add its labels.
const maxBody = 8 << 20

var (
	versionPrefix = regexp.MustCompile(`^/v[0-9.]+`)
	objectPath    = regexp.MustCompile(`^/(containers|networks|volumes)/([^/]+)(/[a-z]+)?$`)
)

// Guard is one run's proxy.
type Guard struct {
	upstream string
	run      string
	runner   string
	listener net.Listener
	server   *http.Server
	client   *http.Client
	done     sync.WaitGroup
}

// Start serves a guarded socket at path for run, in front of the Docker
// socket upstream.
func Start(upstream, path, run, runner string) (*Guard, error) {
	if run == "" || runner == "" {
		return nil, errors.New("dockerguard: a run and a runner are needed to label what the run creates")
	}
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("dockerguard: listen on %s: %w", path, err)
	}
	// Containers the run starts may mount the socket (testcontainers' Ryuk),
	// and they run as another user.
	_ = os.Chmod(path, 0o666)
	g := &Guard{upstream: upstream, run: run, runner: runner, listener: listener, client: Client(upstream)}
	target, _ := url.Parse("http://docker")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = g.client.Transport
	proxy.FlushInterval = -1
	proxy.ErrorLog = nil
	g.server = &http.Server{Handler: g.handler(proxy), ReadHeaderTimeout: 30 * time.Second}
	g.done.Add(1)
	go func() {
		defer g.done.Done()
		_ = g.server.Serve(listener)
	}()
	return g, nil
}

// Close stops serving. Connections still open are cut.
func (g *Guard) Close() {
	if g == nil {
		return
	}
	_ = g.server.Close()
	g.done.Wait()
}

// Client talks to the Docker socket at path.
func Client(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", path)
		},
		DisableCompression: true,
	}}
}

func (g *Guard) handler(proxy *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reason := g.check(r); reason != "" {
			deny(w, reason)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

func deny(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "machinist: " + reason})
}

// check labels what the request creates and says why it is refused, or "".
func (g *Guard) check(r *http.Request) string {
	path := versionPrefix.ReplaceAllString(r.URL.Path, "")
	switch {
	case r.Method == http.MethodPost && (path == "/containers/create" || path == "/networks/create" || path == "/volumes/create"):
		if err := g.labelBody(r); err != nil {
			return err.Error()
		}
		return ""
	case r.Method == http.MethodPost && path == "/build":
		g.labelBuild(r)
		return ""
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/prune"):
		if path == "/images/prune" || path == "/build/prune" || path == "/system/prune" {
			return "a job may not prune images or the build cache: other jobs use them"
		}
		g.filterPrune(r)
		return ""
	}
	var kind, name, action string
	if rest, ok := strings.CutPrefix(path, "/images/"); ok {
		// An image name holds slashes (registry/repo:tag); only removing one
		// matters here.
		if r.Method != http.MethodDelete {
			return ""
		}
		kind, name = "images", rest
	} else if m := objectPath.FindStringSubmatch(path); m != nil {
		kind, name, action = m[1], m[2], m[3]
	} else {
		return ""
	}
	removing := r.Method == http.MethodDelete && action == ""
	stopping := r.Method == http.MethodPost && kind == "containers" &&
		(action == "/stop" || action == "/kill" || action == "/restart" || action == "/pause" || action == "/update" || action == "/rename")
	disconnecting := r.Method == http.MethodPost && kind == "networks" && action == "/disconnect"
	if !removing && !stopping && !disconnecting {
		return ""
	}
	owner, err := g.owner(r.Context(), kind, name)
	if errors.Is(err, errNotFound) {
		return "" // Docker answers that itself.
	}
	if err != nil {
		return fmt.Sprintf("couldn't tell who created %s %s, so it stays: %v", strings.TrimSuffix(kind, "s"), name, err)
	}
	if owner != g.run {
		what := strings.TrimSuffix(kind, "s")
		if kind == "images" {
			return fmt.Sprintf("image %s wasn't built by this job; other jobs use it, so it stays", name)
		}
		return fmt.Sprintf("%s %s wasn't created by this job, so it may not change or remove it", what, name)
	}
	return ""
}

// owner reads the run label of the named object from Docker. An object that
// doesn't exist gives an error, and Docker answers the request itself.
func (g *Guard) owner(ctx context.Context, kind, name string) (string, error) {
	inspect := map[string]string{"containers": "/containers/%s/json", "networks": "/networks/%s", "volumes": "/volumes/%s", "images": "/images/%s/json"}[kind]
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+fmt.Sprintf(inspect, url.PathEscape(name)), nil)
	if err != nil {
		return "", err
	}
	response, err := g.client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return "", errNotFound
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("inspect %s %s: %s", kind, name, response.Status)
	}
	var body struct {
		Labels map[string]string
		Config struct{ Labels map[string]string }
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxBody)).Decode(&body); err != nil {
		return "", err
	}
	if run := body.Config.Labels[RunLabel]; run != "" {
		return run, nil
	}
	return body.Labels[RunLabel], nil
}

func (g *Guard) labels() map[string]string {
	return map[string]string{RunLabel: g.run, RunnerLabel: g.runner}
}

// labelBody adds the run's labels to a create request's JSON body.
func (g *Guard) labelBody(r *http.Request) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	_ = r.Body.Close()
	if err != nil {
		return fmt.Errorf("read the create request: %v", err)
	}
	if len(raw) > maxBody {
		return errors.New("the create request is too large")
	}
	body := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			return fmt.Errorf("the create request isn't JSON: %v", err)
		}
	}
	labels, _ := body["Labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
	}
	for key, value := range g.labels() {
		labels[key] = value
	}
	body["Labels"] = labels
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(encoded))
	r.ContentLength = int64(len(encoded))
	r.Header.Set("Content-Length", fmt.Sprint(len(encoded)))
	r.Header.Set("Content-Type", "application/json")
	return nil
}

// labelBuild adds the run's labels to an image build, so the run may remove
// what it built.
func (g *Guard) labelBuild(r *http.Request) {
	query := r.URL.Query()
	labels := map[string]string{}
	_ = json.Unmarshal([]byte(query.Get("labels")), &labels)
	for key, value := range g.labels() {
		labels[key] = value
	}
	encoded, _ := json.Marshal(labels)
	query.Set("labels", string(encoded))
	r.URL.RawQuery = query.Encode()
}

// filterPrune narrows a prune to what the run created.
func (g *Guard) filterPrune(r *http.Request) {
	query := r.URL.Query()
	filters := map[string]any{}
	_ = json.Unmarshal([]byte(query.Get("filters")), &filters)
	filters["label"] = []string{RunLabel + "=" + g.run}
	encoded, _ := json.Marshal(filters)
	query.Set("filters", string(encoded))
	r.URL.RawQuery = query.Encode()
}

// Sweep removes every container, network and volume labelled with the
// runner and, when run is not empty, with that run, through the socket at
// path. It is the cleanup for a run that ended, or for a runner starting
// after a crash. It returns how many it removed.
func Sweep(ctx context.Context, path, runner, run string) (int, error) {
	client := Client(path)
	label := []string{RunnerLabel + "=" + runner}
	if run != "" {
		label = append(label, RunLabel+"="+run)
	}
	filter, _ := json.Marshal(map[string][]string{"label": label})
	removed := 0
	var problems []error
	for _, kind := range []struct{ list, field, remove string }{
		{"/containers/json?all=1&filters=", "Id", "/containers/%s?force=1&v=1"},
		{"/networks?filters=", "Id", "/networks/%s"},
		{"/volumes?filters=", "Name", "/volumes/%s?force=1"},
	} {
		names, err := list(ctx, client, kind.list+url.QueryEscape(string(filter)), kind.field)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, name := range names {
			if err := do(ctx, client, http.MethodDelete, fmt.Sprintf(kind.remove, url.PathEscape(name))); err != nil {
				problems = append(problems, err)
				continue
			}
			removed++
		}
	}
	return removed, errors.Join(problems...)
}

func list(ctx context.Context, client *http.Client, path, field string) ([]string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker %s: %s", path, response.Status)
	}
	var raw json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&raw); err != nil {
		return nil, err
	}
	// Volumes come wrapped: {"Volumes": [...]}.
	var wrapped struct{ Volumes []map[string]any }
	var items []map[string]any
	if json.Unmarshal(raw, &items) != nil {
		if err := json.Unmarshal(raw, &wrapped); err != nil {
			return nil, err
		}
		items = wrapped.Volumes
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		if name, _ := item[field].(string); name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

func do(ctx context.Context, client *http.Client, method, path string) error {
	request, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode >= 300 && response.StatusCode != http.StatusNotFound {
		return fmt.Errorf("docker %s %s: %s", method, path, response.Status)
	}
	return nil
}
