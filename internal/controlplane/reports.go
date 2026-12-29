package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/tickets"
)

// Reports are pages the control plane keeps up to date by running a command
// from the factory directory on a timer (server.reports). The command gets a
// GitHub App token for the report's repository as GITHUB_TOKEN, writes a
// static site to $MACHINIST_REPORT_OUT and may keep what it likes in
// $MACHINIST_REPORT_STATE. A run that succeeds and wrote index.html replaces
// the served site in one rename, so a failed run leaves the last good page.
// The site is served at /reports/<name>/ behind the usual sign-in, and the
// web UI shows each report as a page of its own.

const (
	reportSiteDir    = "site"
	reportNextDir    = "site.next"
	reportOldDir     = "site.old"
	reportStateDir   = "state"
	reportStatusFile = "status.json"
	reportOutputTail = 4 << 10
	reportTick       = 15 * time.Second
	reportWaitDelay  = 10 * time.Second
	reportCSP        = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
)

// reportEnvKeep are the control plane's own variables a report command
// inherits. Everything else (database URLs, OAuth secrets) stays out.
var reportEnvKeep = []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR"}

// ReportStatus is one report as the web UI sees it.
type ReportStatus struct {
	Name      string `json:"name"`
	Title     string `json:"title"`
	EverySecs int    `json:"every_seconds"`
	Ready     bool   `json:"ready"`
	Running   bool   `json:"running"`
	// QueuedFor is when a build that was asked for (after a merge) starts.
	QueuedFor  string `json:"queued_for,omitempty"`
	AfterMerge bool   `json:"after_merge,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
	NextAt     string `json:"next_at,omitempty"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
}

// reportRecord is what status.json keeps between restarts.
type reportRecord struct {
	StartedAt  time.Time `json:"started_at,omitzero"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
}

type reportTokenSource interface {
	CachedToken(ctx context.Context, repository string) (string, error)
}

// reports schedules and runs the configured reports. Only the leader runs
// them; any replica can serve the last site and status from disk.
type reports struct {
	mu      sync.Mutex
	running map[string]bool
	// wanted holds reports asked for, with when to start them.
	wanted map[string]time.Time
	wake   chan struct{}
	// lastMerge is the newest merged batch the merge queue reported, and
	// when it was last read.
	lastMerge     int
	lastMergeRead time.Time
	// jobsLooked is whether the job watcher has looked once; jobsMark is the
	// newest change it has seen to a job in reportJobStates, and jobs each
	// listed job's state as it saw it (reportJobState), so a job counts once.
	jobsLooked bool
	jobsMark   time.Time
	jobs       map[string]string
}

func newReports() *reports {
	return &reports{running: map[string]bool{}, wanted: map[string]time.Time{}, wake: make(chan struct{}, 1)}
}

const (
	// reportMergeRead is how often the merge queue is read for a new merge.
	reportMergeRead = time.Minute
	// reportMergeSettle is how long after a merge to rebuild: GitHub's
	// search, which reports read, takes a little while to see a merge.
	reportMergeSettle = 2 * time.Minute
	// reportJobSettle is how long after a job moves to rebuild: a moment for
	// the pull request, label or comment it made to show on GitHub.
	reportJobSettle = 15 * time.Second
	// reportJobsListed is how many of the latest changed jobs each look reads.
	reportJobsListed = 100
	// reportJobsGrace reaches back before the watermark, for a change whose
	// transaction took its time stamp before one already seen and committed
	// after it.
	reportJobsGrace = time.Minute
)

// reportJobStates are the states a job moving into asks an after_jobs report
// to rebuild: it published its pull request, stopped for a person (a wait for
// model credit aside, which clears by itself) or was cancelled.
var reportJobStates = []string{tickets.StatePRReady, tickets.StateWaiting, tickets.StateCancelled}

func (s *Server) reportConfig(name string) (config.Report, bool) {
	for _, report := range s.state().config.Server.Reports {
		if report.Name == name {
			return report, true
		}
	}
	return config.Report{}, false
}

// runReports rebuilds each report when it is due or someone asked, one run
// per report at a time, until ctx ends.
func (s *Server) runReports(ctx context.Context) {
	if s.reports == nil {
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ticker := time.NewTicker(reportTick)
	defer ticker.Stop()
	for {
		now := s.clock()
		s.watchMerges(ctx, now)
		s.watchJobs(ctx, now)
		for _, report := range s.state().config.Server.Reports {
			if !s.reports.start(report, now) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer s.reports.finish(report.Name)
				s.buildReport(ctx, report)
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.reports.wake:
		}
	}
}

// start marks report running when it is due (or was asked for) and not
// already running.
func (r *reports) start(report config.Report, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running[report.Name] {
		return false
	}
	at, asked := r.wanted[report.Name]
	if asked && now.Before(at) {
		return false
	}
	if !asked {
		record, _ := readReportRecord(report.Dir)
		if !record.FinishedAt.IsZero() && now.Before(record.FinishedAt.Add(report.Interval())) {
			return false
		}
	}
	delete(r.wanted, report.Name)
	r.running[report.Name] = true
	return true
}

func (r *reports) finish(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, name)
}

func (r *reports) isRunning(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[name]
}

// askedFor is when an asked-for build of name starts, if one is waiting.
func (r *reports) askedFor(name string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.wanted[name]
	return at, ok
}

func (r *reports) ask(name string) { r.askAt(name, time.Time{}) }

// askAt asks for a build of name no sooner than at. An earlier ask stands.
func (r *reports) askAt(name string, at time.Time) {
	r.mu.Lock()
	if previous, ok := r.wanted[name]; !ok || at.Before(previous) {
		r.wanted[name] = at
	}
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// watchMerges reads the merge queue service, at most once a minute, and asks
// for an after_merge report's build a little after a new batch merged. The
// first read only notes where the queue is.
func (s *Server) watchMerges(ctx context.Context, now time.Time) {
	after := s.reportNames(func(report config.Report) bool { return report.AfterMerge })
	if len(after) == 0 || mergeQueueBase() == "" || now.Sub(s.reports.lastMergeRead) < reportMergeRead {
		return
	}
	s.reports.lastMergeRead = now
	merged, err := s.latestMergedBatch(ctx)
	if err != nil {
		s.logf("machinist: reports: reading the merge queue: %v\n", err)
		return
	}
	previous := s.reports.lastMerge
	s.reports.lastMerge = merged
	if previous == 0 || merged <= previous {
		return
	}
	for _, name := range after {
		s.reports.askAt(name, now.Add(reportMergeSettle))
	}
	s.logf("machinist: batch %d merged; rebuilding %s at %s\n", merged, strings.Join(after, ", "), now.Add(reportMergeSettle).UTC().Format(time.RFC3339))
}

// watchJobs reads the jobs that changed lately, each report tick, and asks
// for an after_jobs report's build soon after one publishes, stops for a
// person or is cancelled. The first look only notes where the jobs are.
func (s *Server) watchJobs(ctx context.Context, now time.Time) {
	if s.store == nil || len(s.afterJobsReports()) == 0 {
		return
	}
	jobs, err := s.store.ListTickets(ctx, tickets.TicketFilter{States: reportJobStates, Sort: "updated", Limit: reportJobsListed})
	if err != nil {
		s.logf("machinist: reports: reading jobs: %v\n", err)
		return
	}
	s.noteJobs(jobs, now)
}

func (s *Server) afterJobsReports() []string {
	return s.reportNames(func(report config.Report) bool { return report.AfterJobs })
}

// reportNames names the configured reports that match.
func (s *Server) reportNames(match func(config.Report) bool) []string {
	var names []string
	for _, report := range s.state().config.Server.Reports {
		if match(report) {
			names = append(names, report.Name)
		}
	}
	return names
}

// noteJobs asks for each after_jobs report's build at now+reportJobSettle
// when a job in jobs has moved since the last look: changed after the
// watermark (less reportJobsGrace), into a state it wasn't seen in. The
// watermark keeps an old job that only now comes into the list, as newer
// ones leave these states, from counting.
func (s *Server) noteJobs(jobs []tickets.Ticket, now time.Time) {
	r := s.reports
	seen := make(map[string]string, len(jobs))
	var moved []string
	for _, job := range jobs {
		state := reportJobState(job)
		if state == "" {
			continue
		}
		seen[job.ID] = state
		if r.jobsLooked && job.UpdatedAt.After(r.jobsMark.Add(-reportJobsGrace)) && r.jobs[job.ID] != state {
			moved = append(moved, job.ID+" "+state)
		}
		if job.UpdatedAt.After(r.jobsMark) {
			r.jobsMark = job.UpdatedAt
		}
	}
	r.jobs, r.jobsLooked = seen, true
	if len(moved) == 0 {
		return
	}
	after := s.afterJobsReports()
	for _, name := range after {
		r.askAt(name, now.Add(reportJobSettle))
	}
	s.logf("machinist: jobs moved (%s); rebuilding %s at %s\n", strings.Join(moved, ", "), strings.Join(after, ", "), now.Add(reportJobSettle).UTC().Format(time.RFC3339))
}

// reportJobState is the state of job an after_jobs report cares about,
// with the gate a waiting job stops at; "" for a wait for model credit or tests.
func reportJobState(job tickets.Ticket) string {
	if job.State != tickets.StateWaiting || job.Gate == nil {
		return job.State
	}
	if _, parked := job.Gate.ParkedStep(); parked {
		return ""
	}
	return job.State + ":" + job.Gate.Step
}

// latestMergedBatch is the number of the newest batch the merge queue
// service says merged, or 0 when none has.
func (s *Server) latestMergedBatch(ctx context.Context) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mergeQueueBase()+"/status.json", nil)
	if err != nil {
		return 0, err
	}
	resp, err := mergeQueueClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("answered %d", resp.StatusCode)
	}
	var view struct {
		History []struct {
			N       int    `json:"n"`
			Outcome string `json:"outcome"`
		} `json:"history"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, mergeQueueMaxBody)).Decode(&view); err != nil {
		return 0, err
	}
	latest := 0
	for _, batch := range view.History {
		if batch.Outcome == "merged" && batch.N > latest {
			latest = batch.N
		}
	}
	return latest, nil
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// buildReport runs one report and records how it went.
func (s *Server) buildReport(ctx context.Context, report config.Report) {
	record, _ := readReportRecord(report.Dir)
	record.StartedAt = s.clock().UTC()
	record.Error = ""
	if err := writeReportRecord(report.Dir, record); err != nil {
		s.logf("machinist: report %s: %v\n", report.Name, err)
		return
	}
	err := s.runReportCommand(ctx, report)
	record.FinishedAt = s.clock().UTC()
	record.OK = err == nil
	if err != nil {
		record.Error = err.Error()
		s.logf("machinist: report %s failed: %v\n", report.Name, err)
	} else {
		record.UpdatedAt = record.FinishedAt
	}
	if err := writeReportRecord(report.Dir, record); err != nil {
		s.logf("machinist: report %s: %v\n", report.Name, err)
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.log != nil {
		fmt.Fprintf(s.log, format, args...)
	}
}

func (s *Server) runReportCommand(ctx context.Context, report config.Report) error {
	next := filepath.Join(report.Dir, reportNextDir)
	state := filepath.Join(report.Dir, reportStateDir)
	if err := os.RemoveAll(next); err != nil {
		return err
	}
	for _, dir := range []string{next, state} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	env := reportEnv(os.Getenv, report.Env)
	env = append(env, "MACHINIST_REPORT="+report.Name, "MACHINIST_REPORT_OUT="+next, "MACHINIST_REPORT_STATE="+state)
	if report.Repository != "" {
		token, err := s.reportToken(ctx, report.Repository)
		if err != nil {
			return err
		}
		env = append(env, "GITHUB_TOKEN="+token, "MACHINIST_REPORT_REPOSITORY="+report.Repository)
	}
	runCtx, cancel := context.WithTimeout(ctx, report.Deadline())
	defer cancel()
	cmd := exec.CommandContext(runCtx, report.Command[0], report.Command[1:]...)
	cmd.Dir = s.state().config.Server.Factory
	cmd.Env = env
	cmd.WaitDelay = reportWaitDelay
	output := &tailBuffer{limit: reportOutputTail}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		if runCtx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("took longer than %s", report.Deadline())
		}
		return withTail(err, output.String())
	}
	if _, err := os.Stat(filepath.Join(next, "index.html")); err != nil {
		return withTail(errors.New("the command finished without writing index.html to $MACHINIST_REPORT_OUT"), output.String())
	}
	return swapReportSite(report.Dir)
}

func (s *Server) reportToken(ctx context.Context, repository string) (string, error) {
	app, ok := s.state().app.(reportTokenSource)
	if !ok || app == nil {
		return "", fmt.Errorf("no GitHub App is set, so there is no token for %s", repository)
	}
	token, err := app.CachedToken(ctx, repository)
	if err != nil {
		return "", fmt.Errorf("GitHub App token for %s: %w", repository, err)
	}
	return token, nil
}

// reportEnv is the command's environment from the control plane's own:
// reportEnvKeep and the report's env, those that are set.
func reportEnv(getenv func(string) string, named []string) []string {
	env := []string{}
	for _, key := range append(slices.Clone(reportEnvKeep), named...) {
		if value := getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func withTail(err error, tail string) error {
	tail = strings.TrimSpace(tail)
	if tail == "" {
		return err
	}
	return fmt.Errorf("%w\n%s", err, tail)
}

// swapReportSite puts site.next in site's place.
func swapReportSite(dir string) error {
	site, next, old := filepath.Join(dir, reportSiteDir), filepath.Join(dir, reportNextDir), filepath.Join(dir, reportOldDir)
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if err := os.Rename(site, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(next, site); err != nil {
		return err
	}
	return os.RemoveAll(old)
}

func readReportRecord(dir string) (reportRecord, error) {
	var record reportRecord
	body, err := os.ReadFile(filepath.Join(dir, reportStatusFile))
	if errors.Is(err, fs.ErrNotExist) {
		return record, nil
	}
	if err != nil {
		return record, err
	}
	return record, json.Unmarshal(body, &record)
}

func writeReportRecord(dir string, record reportRecord) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, reportStatusFile+".tmp")
	if err := os.WriteFile(tmp, body, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, reportStatusFile))
}

func (s *Server) reportStatus(report config.Report) ReportStatus {
	status := ReportStatus{Name: report.Name, Title: report.Title, EverySecs: int(report.Interval() / time.Second), AfterMerge: report.AfterMerge}
	if s.reports != nil {
		status.Running = s.reports.isRunning(report.Name)
		if at, ok := s.reports.askedFor(report.Name); ok {
			if at.After(s.clock()) {
				status.QueuedFor = at.UTC().Format(time.RFC3339)
			} else {
				status.Running = true
			}
		}
	}
	if _, err := os.Stat(filepath.Join(report.Dir, reportSiteDir, "index.html")); err == nil {
		status.Ready = true
	}
	record, err := readReportRecord(report.Dir)
	if err != nil {
		status.Error = err.Error()
		return status
	}
	stamp := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	status.StartedAt, status.FinishedAt, status.UpdatedAt = stamp(record.StartedAt), stamp(record.FinishedAt), stamp(record.UpdatedAt)
	status.OK, status.Error = record.OK, record.Error
	if !record.FinishedAt.IsZero() {
		status.NextAt = stamp(record.FinishedAt.Add(report.Interval()))
	}
	return status
}

// listReports serves GET /api/v1/reports.
func (s *Server) listReports(w http.ResponseWriter, _ *http.Request, _ string) {
	list := []ReportStatus{}
	for _, report := range s.state().config.Server.Reports {
		list = append(list, s.reportStatus(report))
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": list})
}

// refreshReport serves POST /api/v1/reports/{name}/refresh.
func (s *Server) refreshReport(w http.ResponseWriter, r *http.Request, who string) {
	report, ok := s.reportConfig(r.PathValue("name"))
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("no such report"))
		return
	}
	if s.reports == nil {
		writeError(w, http.StatusConflict, errors.New("reports are not running on this server"))
		return
	}
	s.reports.ask(report.Name)
	s.logf("machinist: %s asked for report %s\n", who, report.Name)
	writeJSON(w, http.StatusAccepted, s.reportStatus(report))
}

// serveReport serves GET /reports/{name}/{path...}: the report's last good
// site, framed only by this server's own pages.
func (s *Server) serveReport(w http.ResponseWriter, r *http.Request, _ string) {
	report, ok := s.reportConfig(r.PathValue("name"))
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("no such report"))
		return
	}
	rel := r.PathValue("path")
	if rel == "" {
		if !strings.HasSuffix(r.URL.Path, "/") {
			http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
			return
		}
		rel = "index.html"
	}
	rel = path.Clean("/" + rel)[1:]
	if rel == "" || !fs.ValidPath(rel) {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	site := os.DirFS(filepath.Join(report.Dir, reportSiteDir))
	info, err := fs.Stat(site, rel)
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	file, err := site.Open(rel)
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	defer file.Close()
	header := w.Header()
	header.Set("Content-Security-Policy", reportCSP)
	header.Set("X-Frame-Options", "SAMEORIGIN")
	header.Set("Cache-Control", "no-cache")
	reader, ok := file.(interface {
		Read([]byte) (int, error)
		Seek(int64, int) (int64, error)
	})
	if !ok {
		writeError(w, http.StatusInternalServerError, errors.New("report file cannot be read"))
		return
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), reader)
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if over := len(t.data) - t.limit; over > 0 {
		t.data = append([]byte(nil), t.data[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}
