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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
)

// "Update factory" hands a factory update to a privileged updater through a
// spool directory (server.factory_update). The control plane runs as an
// unprivileged user and the factory files are not its to write, so it only
// drops request.json there and reports the updater's status.json. The
// updater fetches the factory, installs it, runs machinist reload and rolls
// back if the reload fails. docs/configuration.md ("Updating the factory from
// the UI") describes the contract.
//
// Only a main commit whose CI is green is asked for. The control plane reads
// the head of main in server.factory_repository and the checks on it: green,
// it drops the request for that commit; red, it refuses and names the failing
// checks; still running, it waits for them (up to factoryCIWaitLimit) and
// drops the request once they pass.

const (
	factoryUpdateRequestFile = "request.json"
	factoryUpdateStatusFile  = "status.json"
	factoryUpdateStatusLimit = 64 << 10
)

// FactoryUpdateRequest is what the control plane asks the updater for.
type FactoryUpdateRequest struct {
	Ref string `json:"ref"`
	// SHA is the commit on Ref whose CI passed. The updater installs it, not
	// whatever Ref has moved on to by the time it runs.
	SHA         string `json:"sha,omitempty"`
	RequestedBy string `json:"requested_by"`
	RequestedAt string `json:"requested_at"`
}

// The states of FactoryCI.
const (
	factoryCIWaiting = "waiting"
	factoryCIFailed  = "failed"
)

// FactoryCI is what "Update factory" knows of the CI on the main commit it
// means to install: that it is waiting for checks still running, or why it
// did not ask the updater for it.
type FactoryCI struct {
	// State is waiting while checks run, or failed when one failed, they did
	// not finish in time, or the request could not be made.
	State       string   `json:"state"`
	SHA         string   `json:"sha,omitempty"`
	Pending     []string `json:"pending,omitempty"`
	Failing     []string `json:"failing,omitempty"`
	Message     string   `json:"message,omitempty"`
	RequestedBy string   `json:"requested_by,omitempty"`
	Since       string   `json:"since"`
	// Until is when a wait gives up.
	Until string `json:"until,omitempty"`
}

// FactoryUpdateStatus is the updater's last report, as it wrote it.
type FactoryUpdateStatus struct {
	State       string   `json:"state"`
	SHA         string   `json:"sha,omitempty"`
	PreviousSHA string   `json:"previous_sha,omitempty"`
	Changed     []string `json:"changed,omitempty"`
	Message     string   `json:"message,omitempty"`
	Reload      string   `json:"reload,omitempty"`
	RequestedBy string   `json:"requested_by,omitempty"`
	StartedAt   string   `json:"started_at,omitempty"`
	FinishedAt  string   `json:"finished_at,omitempty"`
}

// FactoryUpdateView is Settings → Pipelines' "Update factory" panel.
type FactoryUpdateView struct {
	// Configured is false when server.factory_update is unset: no button.
	Configured bool `json:"configured"`
	// Repository is server.factory_repository, whose main's CI must be green.
	// Empty, the button refuses.
	Repository string `json:"repository,omitempty"`
	// CI is a wait for green CI, or why the last update was not asked for.
	CI *FactoryCI `json:"ci,omitempty"`
	// Pending is a request the updater hasn't picked up yet.
	Pending *FactoryUpdateRequest `json:"pending,omitempty"`
	// Status is the updater's last report, if it has written one.
	Status *FactoryUpdateStatus `json:"status,omitempty"`
	// Error says why the spool couldn't be read, if it couldn't.
	Error string `json:"error,omitempty"`
}

const (
	factoryUpdateRef = "main"
	// factoryCIPollInterval is how often a wait reads the checks again.
	factoryCIPollInterval = 30 * time.Second
	// factoryCIWaitLimit is how long a wait lasts before it gives up.
	factoryCIWaitLimit = 30 * time.Minute
)

var errFactoryUpdateBusy = errors.New("a factory update is already waiting or running")

// factoryCIReader reads the head of a branch and the CI on a commit: the
// control plane's GitHub client, or a fake in tests.
type factoryCIReader interface {
	BranchHead(ctx context.Context, repository, branch string) (string, error)
	CommitChecks(ctx context.Context, repository, sha string) ([]ghclient.CommitCheck, error)
}

// factoryCIGate holds the one wait for green CI there can be, and what the
// last update that was not asked for says.
type factoryCIGate struct {
	reader factoryCIReader

	mu sync.Mutex
	// poll and limit override factoryCIPollInterval and factoryCIWaitLimit.
	poll, limit time.Duration
	// busy is true from a press until its request is dropped or refused.
	busy bool
	last *FactoryCI
}

// begin claims the gate for one press, unless another holds it.
func (g *factoryCIGate) begin() (*FactoryCI, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy {
		return cloneFactoryCI(g.last), false
	}
	g.busy = true
	return nil, true
}

// wait shows a wait for checks still running. The gate stays claimed.
func (g *factoryCIGate) wait(ci FactoryCI) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.last = &ci
}

// end releases the gate. A nil ci clears it: the request was dropped.
func (g *factoryCIGate) end(ci *FactoryCI) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.busy = false
	g.last = ci
}

func (g *factoryCIGate) snapshot() *FactoryCI {
	g.mu.Lock()
	defer g.mu.Unlock()
	return cloneFactoryCI(g.last)
}

func cloneFactoryCI(ci *FactoryCI) *FactoryCI {
	if ci == nil {
		return nil
	}
	copied := *ci
	copied.Pending = slices.Clone(ci.Pending)
	copied.Failing = slices.Clone(ci.Failing)
	return &copied
}

func (g *factoryCIGate) pollInterval() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.poll > 0 {
		return g.poll
	}
	return factoryCIPollInterval
}

func (g *factoryCIGate) waitLimit() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.limit > 0 {
		return g.limit
	}
	return factoryCIWaitLimit
}

// judgeCI sorts a commit's checks into the failing and the still running.
// A commit with none has not been reached by CI yet, so it is not green.
func judgeCI(checks []ghclient.CommitCheck) (failing, pending []string, green bool) {
	for _, check := range checks {
		switch check.State {
		case ghclient.CheckPassed:
		case ghclient.CheckPending:
			pending = append(pending, check.Name)
		default:
			failing = append(failing, check.Name)
		}
	}
	slices.Sort(failing)
	slices.Sort(pending)
	return failing, pending, len(checks) > 0 && len(failing) == 0 && len(pending) == 0
}

func shortSHA(sha string) string { return sha[:min(len(sha), 7)] }

func (s *Server) factoryUpdateView() FactoryUpdateView {
	serverConfig := s.state().config.Server
	view := readFactoryUpdate(serverConfig.FactoryUpdate)
	if !view.Configured {
		return view
	}
	view.Repository = serverConfig.FactoryRepository
	view.CI = s.factoryCI.snapshot()
	// A refusal is news only until an update runs after it, say from the
	// updater's own command line.
	if ci := view.CI; ci != nil && ci.State == factoryCIFailed && view.Status != nil {
		since, sinceErr := time.Parse(time.RFC3339, ci.Since)
		started, startedErr := time.Parse(time.RFC3339, view.Status.StartedAt)
		if sinceErr == nil && startedErr == nil && started.After(since) {
			view.CI = nil
		}
	}
	return view
}

func (s *Server) getFactoryUpdate(w http.ResponseWriter, _ *http.Request, _ string) {
	writeJSON(w, http.StatusOK, s.factoryUpdateView())
}

func (s *Server) requestFactoryUpdate(w http.ResponseWriter, r *http.Request, tokenName string) {
	serverConfig := s.state().config.Server
	dir, repository := serverConfig.FactoryUpdate, serverConfig.FactoryRepository
	if dir == "" {
		writeError(w, http.StatusConflict, errors.New("factory updates are not set up: set server.factory_update to the updater's spool directory"))
		return
	}
	if repository == "" {
		writeError(w, http.StatusConflict, errors.New("set server.factory_repository to the factory's GitHub repository, so Update factory can check that main's CI is green before it installs it"))
		return
	}
	if s.factoryCI.reader == nil {
		writeError(w, http.StatusConflict, errors.New("the control plane has no GitHub client to read the factory's CI with"))
		return
	}
	if waiting, ok := s.factoryCI.begin(); !ok {
		message := "a factory update is already waiting for CI"
		if waiting != nil && waiting.SHA != "" {
			message += " on main at " + shortSHA(waiting.SHA)
		}
		writeError(w, http.StatusConflict, errors.New(message))
		return
	}
	// Until the press settles in a refusal, a wait or a request, a return
	// gives the gate back as it was.
	settled := false
	defer func() {
		if !settled {
			s.factoryCI.end(s.factoryCI.snapshot())
		}
	}()
	switch view := readFactoryUpdate(dir); {
	case view.Error != "":
		writeError(w, http.StatusInternalServerError, errors.New(view.Error))
		return
	case view.Pending != nil || (view.Status != nil && view.Status.State == "running"):
		writeError(w, http.StatusConflict, errFactoryUpdateBusy)
		return
	}
	sha, err := s.factoryCI.reader.BranchHead(r.Context(), repository, factoryUpdateRef)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("could not read main of %s from GitHub: %w", repository, err))
		return
	}
	checks, err := s.factoryCI.reader.CommitChecks(r.Context(), repository, sha)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("could not read the CI on main of %s from GitHub: %w", repository, err))
		return
	}
	now := s.clock().UTC()
	failing, pending, green := judgeCI(checks)
	switch {
	case len(failing) > 0:
		refused := redCI(sha, failing, tokenName, now)
		settled = true
		s.factoryCI.end(&refused)
		fmt.Fprintf(s.log, "machinist: %s asked for a factory update, refused: %s\n", tokenName, refused.Message)
		writeError(w, http.StatusConflict, errors.New(refused.Message))
	case !green:
		until := now.Add(s.factoryCI.waitLimit())
		s.factoryCI.wait(FactoryCI{State: factoryCIWaiting, SHA: sha, Pending: pending, RequestedBy: tokenName, Since: now.Format(time.RFC3339), Until: until.Format(time.RFC3339)})
		settled = true
		go s.awaitFactoryCI(repository, sha, tokenName, until)
		fmt.Fprintf(s.log, "machinist: %s asked for a factory update; waiting for CI on main at %s\n", tokenName, shortSHA(sha))
		writeJSON(w, http.StatusAccepted, s.factoryUpdateView())
	default:
		settled = true
		if err := s.dropFactoryRequest(sha, tokenName); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errFactoryUpdateBusy) {
				status = http.StatusConflict
			}
			// Worded as the panel shows it, so it is said once.
			writeError(w, status, errors.New(capitalized(err.Error())))
			return
		}
		writeJSON(w, http.StatusAccepted, s.factoryUpdateView())
	}
}

// redCI is a refusal that names the failing checks.
func redCI(sha string, failing []string, requestedBy string, now time.Time) FactoryCI {
	return FactoryCI{
		State:       factoryCIFailed,
		SHA:         sha,
		Failing:     failing,
		RequestedBy: requestedBy,
		Since:       now.Format(time.RFC3339),
		Message:     fmt.Sprintf("CI failed on main at %s (%s). Fix main, then update the factory again.", shortSHA(sha), strings.Join(failing, ", ")),
	}
}

// awaitFactoryCI reads the checks on sha until they are all green, one fails
// or until passes, then drops the request or says why not. It holds the gate
// all along.
func (s *Server) awaitFactoryCI(repository, sha, requestedBy string, until time.Time) {
	ctx, cancel := context.WithDeadline(context.Background(), until)
	defer cancel()
	ticker := time.NewTicker(s.factoryCI.pollInterval())
	defer ticker.Stop()
	failed := func(message string, failing []string) {
		fmt.Fprintf(s.log, "machinist: factory update for main at %s: %s\n", shortSHA(sha), message)
		s.factoryCI.end(&FactoryCI{State: factoryCIFailed, SHA: sha, Failing: failing, RequestedBy: requestedBy, Since: s.clock().UTC().Format(time.RFC3339), Message: message})
	}
	for {
		select {
		case <-ctx.Done():
			failed(fmt.Sprintf("CI on main at %s did not finish within %s. Update the factory again once it has.", shortSHA(sha), s.factoryCI.waitLimit()), nil)
			return
		case <-ticker.C:
		}
		checks, err := s.factoryCI.reader.CommitChecks(ctx, repository, sha)
		if err != nil {
			// GitHub may answer the next time; the wait's limit still holds.
			fmt.Fprintf(s.log, "machinist: factory update: read the CI on main at %s: %v\n", shortSHA(sha), err)
			continue
		}
		failing, pending, green := judgeCI(checks)
		switch {
		case len(failing) > 0:
			refused := redCI(sha, failing, requestedBy, s.clock().UTC())
			failed(refused.Message, failing)
			return
		case !green:
			if waiting := s.factoryCI.snapshot(); waiting != nil {
				waiting.Pending = pending
				s.factoryCI.wait(*waiting)
			}
		default:
			if err := s.dropFactoryRequest(sha, requestedBy); err != nil {
				failed(fmt.Sprintf("CI passed on main at %s, but the update could not be asked for: %v", shortSHA(sha), err), nil)
			}
			return
		}
	}
}

// dropFactoryRequest asks the updater for sha, whose CI passed, and releases
// the gate.
func (s *Server) dropFactoryRequest(sha, requestedBy string) error {
	dir := s.state().config.Server.FactoryUpdate
	if dir == "" {
		err := errors.New("factory updates were turned off: server.factory_update is unset")
		s.factoryCI.end(&FactoryCI{State: factoryCIFailed, SHA: sha, RequestedBy: requestedBy, Since: s.clock().UTC().Format(time.RFC3339), Message: capitalized(err.Error())})
		return err
	}
	request := FactoryUpdateRequest{
		Ref:         factoryUpdateRef,
		SHA:         sha,
		RequestedBy: requestedBy,
		RequestedAt: s.clock().UTC().Format(time.RFC3339),
	}
	if err := writeFactoryUpdateRequest(dir, request); err != nil {
		s.factoryCI.end(&FactoryCI{State: factoryCIFailed, SHA: sha, RequestedBy: requestedBy, Since: s.clock().UTC().Format(time.RFC3339), Message: capitalized(err.Error())})
		return err
	}
	s.factoryCI.end(nil)
	fmt.Fprintf(s.log, "machinist: %s requested a factory update (%s at %s, CI green)\n", request.RequestedBy, request.Ref, shortSHA(sha))
	return nil
}

func readFactoryUpdate(dir string) FactoryUpdateView {
	view := FactoryUpdateView{Configured: dir != ""}
	if dir == "" {
		return view
	}
	var pending FactoryUpdateRequest
	switch found, err := readSpoolJSON(filepath.Join(dir, factoryUpdateRequestFile), &pending); {
	case err != nil:
		view.Error = err.Error()
	case found:
		view.Pending = &pending
	}
	var status FactoryUpdateStatus
	switch found, err := readSpoolJSON(filepath.Join(dir, factoryUpdateStatusFile), &status); {
	case err != nil:
		view.Error = err.Error()
	case found:
		view.Status = &status
	}
	return view
}

func readSpoolJSON(path string, target any) (bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, factoryUpdateStatusLimit))
	if err := decoder.Decode(target); err != nil {
		return false, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	return true, nil
}

// writeFactoryUpdateRequest drops request.json atomically, unless a request
// is already waiting or the updater says it is running.
func writeFactoryUpdateRequest(dir string, request FactoryUpdateRequest) error {
	view := readFactoryUpdate(dir)
	if view.Error != "" {
		return errors.New(view.Error)
	}
	if view.Pending != nil || (view.Status != nil && view.Status.State == "running") {
		return errFactoryUpdateBusy
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".request-*.json")
	if err != nil {
		return fmt.Errorf("write the update request: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(body, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("write the update request: %w", err)
	}
	if err := tmp.Chmod(0o640); err != nil {
		tmp.Close()
		return fmt.Errorf("write the update request: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write the update request: %w", err)
	}
	final := filepath.Join(dir, factoryUpdateRequestFile)
	// Link rather than rename, so a request that appeared meanwhile is never
	// overwritten: link fails if request.json exists.
	if err := os.Link(tmp.Name(), final); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return errFactoryUpdateBusy
		}
		return fmt.Errorf("write the update request: %w", err)
	}
	return nil
}

// capitalized starts a message with a capital letter, for the panel.
func capitalized(message string) string {
	if message == "" {
		return message
	}
	return strings.ToUpper(message[:1]) + message[1:]
}
