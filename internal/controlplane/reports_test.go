package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/githubapp"
	"github.com/owainlewis/machinist/internal/tickets"
)

type fakeReportApp struct {
	repos []string
	err   error
}

func (f *fakeReportApp) Identity(context.Context) (githubapp.Identity, error) {
	return githubapp.Identity{}, nil
}
func (f *fakeReportApp) Installed(context.Context, string) error { return nil }
func (f *fakeReportApp) CachedToken(_ context.Context, repo string) (string, error) {
	f.repos = append(f.repos, repo)
	return "ghs_report_token", f.err
}

// reportServer is a server with one report whose command is script, run
// from a factory directory of its own.
func reportServer(t *testing.T, script string, repository string) (*Server, config.Report) {
	t.Helper()
	factoryDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(factoryDir, "report.sh"), []byte("#!/bin/sh\nset -e\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	report, err := config.NewReportForTest(config.Report{Name: "build-map", Title: "Build map", Command: []string{"./report.sh"}, Repository: repository, Every: "20m", Dir: filepath.Join(t.TempDir(), "build-map")})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{log: io.Discard, reports: newReports(), now: time.Now}
	s.config.Server.Factory = factoryDir
	s.config.Server.Reports = []config.Report{report}
	return s, report
}

func TestAReportRunsInTheFactoryWithOnlyItsOwnEnvironmentAndATokenForItsRepository(t *testing.T) {
	t.Setenv("MACHINIST_DATABASE_URL", "postgres://secret")
	s, report := reportServer(t, `
echo "<p>$GITHUB_TOKEN $MACHINIST_REPORT_REPOSITORY</p>" > "$MACHINIST_REPORT_OUT/index.html"
env > "$MACHINIST_REPORT_STATE/env"
pwd > "$MACHINIST_REPORT_STATE/pwd"
`, "acme/app")
	app := &fakeReportApp{}
	s.app = app
	s.buildReport(context.Background(), report)

	page, err := os.ReadFile(filepath.Join(report.Dir, "site", "index.html"))
	if err != nil || !strings.Contains(string(page), "ghs_report_token acme/app") {
		t.Fatalf("page = %q, %v", page, err)
	}
	env, _ := os.ReadFile(filepath.Join(report.Dir, "state", "env"))
	if strings.Contains(string(env), "postgres://secret") {
		t.Fatalf("the report saw the control plane's secrets:\n%s", env)
	}
	if pwd, _ := os.ReadFile(filepath.Join(report.Dir, "state", "pwd")); strings.TrimSpace(string(pwd)) != s.config.Server.Factory {
		t.Fatalf("ran in %q, want the factory %q", pwd, s.config.Server.Factory)
	}
	if len(app.repos) != 1 || app.repos[0] != "acme/app" {
		t.Fatalf("tokens asked for %v", app.repos)
	}
	status := s.reportStatus(report)
	if !status.Ready || !status.OK || status.UpdatedAt == "" || status.NextAt == "" || status.Error != "" {
		t.Fatalf("status = %+v", status)
	}
}

func TestAReportGetsTheVariablesItsEnvNamesFromTheControlPlane(t *testing.T) {
	t.Setenv("MACHINIST_URL", "http://machinist.test")
	t.Setenv("MACHINIST_READ_TOKEN", "read-token")
	t.Setenv("MACHINIST_DATABASE_URL", "postgres://secret")
	s, report := reportServer(t, `
env > "$MACHINIST_REPORT_STATE/env"
echo x > "$MACHINIST_REPORT_OUT/index.html"
`, "")
	report.Env = []string{"MACHINIST_URL", "MACHINIST_READ_TOKEN", "MACHINIST_UNSET"}
	s.buildReport(context.Background(), report)

	env, err := os.ReadFile(filepath.Join(report.Dir, "state", "env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MACHINIST_URL=http://machinist.test\n", "MACHINIST_READ_TOKEN=read-token\n", "MACHINIST_REPORT=build-map\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("env lacks %q:\n%s", want, env)
		}
	}
	if strings.Contains(string(env), "postgres://secret") || strings.Contains(string(env), "MACHINIST_UNSET") {
		t.Fatalf("the report saw what it didn't name, or an unset name:\n%s", env)
	}
}

func TestAFailedReportKeepsTheLastGoodPageAndSaysWhy(t *testing.T) {
	s, report := reportServer(t, `
if [ -f "$MACHINIST_REPORT_STATE/ran" ]; then echo "GitHub said no" >&2; exit 3; fi
touch "$MACHINIST_REPORT_STATE/ran"
echo good > "$MACHINIST_REPORT_OUT/index.html"
`, "")
	s.buildReport(context.Background(), report)
	s.buildReport(context.Background(), report)

	if page, _ := os.ReadFile(filepath.Join(report.Dir, "site", "index.html")); strings.TrimSpace(string(page)) != "good" {
		t.Fatalf("page = %q, want the last good one", page)
	}
	status := s.reportStatus(report)
	if status.OK || !status.Ready || !strings.Contains(status.Error, "GitHub said no") || status.UpdatedAt == "" {
		t.Fatalf("status = %+v", status)
	}
}

func TestAReportThatWritesNoPageFails(t *testing.T) {
	s, report := reportServer(t, "echo nothing\n", "")
	s.buildReport(context.Background(), report)
	if status := s.reportStatus(report); status.OK || status.Ready || !strings.Contains(status.Error, "index.html") {
		t.Fatalf("status = %+v", status)
	}
}

func TestAReportNeedsAnAppWhenItNamesARepository(t *testing.T) {
	s, report := reportServer(t, "echo x > \"$MACHINIST_REPORT_OUT/index.html\"\n", "acme/app")
	s.buildReport(context.Background(), report)
	if status := s.reportStatus(report); status.OK || !strings.Contains(status.Error, "no GitHub App") {
		t.Fatalf("status = %+v", status)
	}
	s.app = &fakeReportApp{err: errors.New("not installed")}
	s.buildReport(context.Background(), report)
	if status := s.reportStatus(report); status.OK || !strings.Contains(status.Error, "not installed") {
		t.Fatalf("status = %+v", status)
	}
}

func TestAReportRunsWhenDueOrAskedAndNotTwiceAtOnce(t *testing.T) {
	_, report := reportServer(t, "", "")
	r := newReports()
	now := time.Now()
	if !r.start(report, now) {
		t.Fatal("a report that never ran is due")
	}
	if r.start(report, now) {
		t.Fatal("started twice at once")
	}
	r.finish(report.Name)
	if err := writeReportRecord(report.Dir, reportRecord{FinishedAt: now}); err != nil {
		t.Fatal(err)
	}
	if r.start(report, now.Add(time.Minute)) {
		t.Fatal("ran again before it was due")
	}
	if !r.start(report, now.Add(21*time.Minute)) {
		t.Fatal("not run when due")
	}
	r.finish(report.Name)
	r.ask(report.Name)
	if _, ok := r.askedFor(report.Name); !ok {
		t.Fatal("an asked-for report should be waiting")
	}
	if !r.start(report, now.Add(time.Minute)) {
		t.Fatal("an asked-for report should run at once")
	}
	r.finish(report.Name)
	if _, ok := r.askedFor(report.Name); ok {
		t.Fatal("the ask should be used up")
	}

	r.askAt(report.Name, now.Add(30*time.Minute))
	r.askAt(report.Name, now.Add(2*time.Minute))
	r.askAt(report.Name, now.Add(10*time.Minute))
	if at, _ := r.askedFor(report.Name); !at.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("the earliest ask should stand, got %s", at)
	}
	if r.start(report, now.Add(time.Minute)) {
		t.Fatal("started before the time it was asked for")
	}
	if !r.start(report, now.Add(3*time.Minute)) {
		t.Fatal("not started when its time came, though not otherwise due")
	}
}

func TestAnAfterMergeReportRebuildsShortlyAfterABatchMerges(t *testing.T) {
	batches := `{"history":[{"n":7,"outcome":"failed"},{"n":5,"outcome":"merged"}]}`
	queue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, batches)
	}))
	defer queue.Close()
	t.Setenv(mergeQueueURLEnv, queue.URL)
	s, report := reportServer(t, "", "")
	report.AfterMerge = true
	plain := report
	plain.Name, plain.AfterMerge = "plain", false
	s.config.Server.Reports = []config.Report{report, plain}
	now := time.Now()

	s.watchMerges(context.Background(), now)
	if _, ok := s.reports.askedFor(report.Name); ok {
		t.Fatal("the first read only notes where the queue is")
	}
	batches = `{"history":[{"n":8,"outcome":"merged"},{"n":7,"outcome":"failed"},{"n":5,"outcome":"merged"}]}`
	s.watchMerges(context.Background(), now.Add(30*time.Second))
	if _, ok := s.reports.askedFor(report.Name); ok {
		t.Fatal("read the queue again within a minute")
	}
	s.watchMerges(context.Background(), now.Add(61*time.Second))
	at, ok := s.reports.askedFor(report.Name)
	if !ok || !at.Equal(now.Add(61*time.Second+reportMergeSettle)) {
		t.Fatalf("after batch 8 merged: asked %v for %s", ok, at)
	}
	if _, ok := s.reports.askedFor("plain"); ok {
		t.Fatal("a report without after_merge was asked for")
	}
	s.now = func() time.Time { return now.Add(61 * time.Second) }
	if status := s.reportStatus(report); status.QueuedFor == "" || status.Running || !status.AfterMerge {
		t.Fatalf("status = %+v", status)
	}
}

func TestAnAfterJobsReportRebuildsSoonAfterAJobPublishesStopsForAPersonOrIsCancelled(t *testing.T) {
	s, report := reportServer(t, "", "")
	report.AfterJobs = true
	plain := report
	plain.Name, plain.AfterJobs = "plain", false
	s.config.Server.Reports = []config.Report{report, plain}
	now := time.Now()
	at := func(minutes int) time.Time { return now.Add(time.Duration(minutes) * time.Minute) }
	job := func(id, state string, updated time.Time) tickets.Ticket {
		return tickets.Ticket{ID: id, State: state, UpdatedAt: updated}
	}
	credit := job("t_credit", tickets.StateWaiting, at(2))
	credit.Gate = &tickets.Gate{Step: tickets.CreditGatePrefix + "build"}
	person := job("t_person", tickets.StateWaiting, at(3))
	person.Gate = &tickets.Gate{Step: "queue"}

	asked := func(t *testing.T, jobs []tickets.Ticket, when time.Time) bool {
		t.Helper()
		delete(s.reports.wanted, report.Name)
		s.noteJobs(jobs, when)
		at, ok := s.reports.askedFor(report.Name)
		if ok && !at.Equal(when.Add(reportJobSettle)) {
			t.Fatalf("asked for %s, want %s", at, when.Add(reportJobSettle))
		}
		if _, plainAsked := s.reports.askedFor("plain"); plainAsked {
			t.Fatal("a report without after_jobs was asked for")
		}
		return ok
	}

	// The first look only notes where the jobs are.
	if asked(t, []tickets.Ticket{job("t_old", tickets.StatePRReady, at(0))}, at(0)) {
		t.Fatal("the first look asked for a build")
	}
	if !asked(t, []tickets.Ticket{job("t_pub", tickets.StatePRReady, at(1)), job("t_old", tickets.StatePRReady, at(0))}, at(1)) {
		t.Fatal("a job that published asked for no build")
	}
	if asked(t, []tickets.Ticket{credit, job("t_pub", tickets.StatePRReady, at(1))}, at(2)) {
		t.Fatal("a wait for model credit asked for a build")
	}
	if !asked(t, []tickets.Ticket{person, job("t_pub", tickets.StatePRReady, at(1))}, at(3)) {
		t.Fatal("a job stopping for a person asked for no build")
	}
	if !asked(t, []tickets.Ticket{job("t_pub", tickets.StateCancelled, at(4)), person}, at(4)) {
		t.Fatal("a cancelled job asked for no build")
	}
	// Nothing new: a job seen already, and one older than the watermark
	// that only now comes into the list, ask for nothing.
	bumped := job("t_pub", tickets.StateCancelled, at(5))
	if asked(t, []tickets.Ticket{bumped, person, job("t_older", tickets.StateCancelled, at(-5))}, at(5)) {
		t.Fatal("asked for a build with no job moving")
	}
}

func TestTheJobWatcherReadsTheStoreForJobsThatMoved(t *testing.T) {
	s, report := reportServer(t, "", "")
	report.AfterJobs = true
	s.config.Server.Reports = []config.Report{report}
	s.store = openTestStore(t)
	created, _, err := s.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", SourceKey: "api:report-jobs", Repo: "acme/app", Title: "x", Body: "x", Agent: "default", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.watchJobs(t.Context(), now)
	if _, ok := s.reports.askedFor(report.Name); ok {
		t.Fatal("the first look asked for a build")
	}
	if _, err := s.store.Cancel(t.Context(), created.ID, "test"); err != nil {
		t.Fatal(err)
	}
	s.watchJobs(t.Context(), now.Add(reportTick))
	if at, ok := s.reports.askedFor(report.Name); !ok || !at.Equal(now.Add(reportTick+reportJobSettle)) {
		t.Fatalf("after a cancel: asked %v for %s", ok, at)
	}
}

func TestTheReportsLoopBuildsADueReport(t *testing.T) {
	s, report := reportServer(t, "echo hi > \"$MACHINIST_REPORT_OUT/index.html\"\n", "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runReports(ctx)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !s.reportStatus(report).Ready {
		if time.Now().After(deadline) {
			t.Fatal("the loop never built the report")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestReportsAreListedRefreshedAndServedFramedOnlyByThisServer(t *testing.T) {
	s, report := reportServer(t, "", "")
	site := filepath.Join(report.Dir, "site")
	if err := os.MkdirAll(filepath.Join(site, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("<h1>map</h1>"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "style.css"), []byte("h1{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(report.Dir, "secret"), []byte("no"), 0o640); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/reports", func(w http.ResponseWriter, r *http.Request) { s.listReports(w, r, "martyn") })
	mux.HandleFunc("POST /api/v1/reports/{name}/refresh", func(w http.ResponseWriter, r *http.Request) { s.refreshReport(w, r, "martyn") })
	mux.HandleFunc("GET /reports/{name}", func(w http.ResponseWriter, r *http.Request) { s.serveReport(w, r, "martyn") })
	mux.HandleFunc("GET /reports/{name}/{path...}", func(w http.ResponseWriter, r *http.Request) { s.serveReport(w, r, "martyn") })
	get := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}

	w := get(http.MethodGet, "/api/v1/reports")
	var list struct {
		Reports []ReportStatus `json:"reports"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Reports) != 1 || list.Reports[0].Title != "Build map" || !list.Reports[0].Ready || list.Reports[0].EverySecs != 1200 {
		t.Fatalf("list = %s (%v)", w.Body.String(), err)
	}

	w = get(http.MethodGet, "/reports/build-map/")
	if w.Code != http.StatusOK || w.Body.String() != "<h1>map</h1>" {
		t.Fatalf("index = %d %q", w.Code, w.Body.String())
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") || !strings.Contains(csp, "connect-src 'none'") || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("headers = %v", w.Header())
	}
	if w = get(http.MethodGet, "/reports/build-map/style.css"); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("style = %d %v", w.Code, w.Header())
	}
	if w = get(http.MethodGet, "/reports/build-map"); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/reports/build-map/" {
		t.Fatalf("no slash = %d %v", w.Code, w.Header())
	}
	for _, path := range []string{"/reports/build-map/sub", "/reports/build-map/../secret", "/reports/build-map/%2e%2e/secret", "/reports/other/", "/reports/build-map/missing.js"} {
		// ServeMux redirects a path with .. to its clean form, which is
		// another report's name; nothing outside site/ is ever served.
		if w = get(http.MethodGet, path); w.Code == http.StatusOK {
			t.Fatalf("%s = %d %q", path, w.Code, w.Body.String())
		}
	}

	if w = get(http.MethodPost, "/api/v1/reports/build-map/refresh"); w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"running":true`) {
		t.Fatalf("refresh = %d %s", w.Code, w.Body.String())
	}
	if w = get(http.MethodPost, "/api/v1/reports/other/refresh"); w.Code != http.StatusNotFound {
		t.Fatalf("refresh other = %d", w.Code)
	}
}

func TestTailBufferKeepsTheEnd(t *testing.T) {
	b := &tailBuffer{limit: 5}
	_, _ = b.Write([]byte("abc"))
	_, _ = b.Write([]byte("defgh"))
	if b.String() != "defgh" {
		t.Fatalf("tail = %q", b.String())
	}
}
