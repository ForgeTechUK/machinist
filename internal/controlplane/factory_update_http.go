package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// "Update factory" hands a factory update to a privileged updater through a
// spool directory (server.factory_update). The control plane runs as an
// unprivileged user and the factory files are not its to write, so it only
// drops request.json there and reports the updater's status.json. The
// updater fetches the factory, installs it, runs machinist reload and rolls
// back if the reload fails. docs/configuration.md ("Updating the factory from
// the UI") describes the contract.

const (
	factoryUpdateRequestFile = "request.json"
	factoryUpdateStatusFile  = "status.json"
	factoryUpdateStatusLimit = 64 << 10
)

// FactoryUpdateRequest is what the control plane asks the updater for.
type FactoryUpdateRequest struct {
	Ref         string `json:"ref"`
	RequestedBy string `json:"requested_by"`
	RequestedAt string `json:"requested_at"`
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
	// Pending is a request the updater hasn't picked up yet.
	Pending *FactoryUpdateRequest `json:"pending,omitempty"`
	// Status is the updater's last report, if it has written one.
	Status *FactoryUpdateStatus `json:"status,omitempty"`
	// Error says why the spool couldn't be read, if it couldn't.
	Error string `json:"error,omitempty"`
}

const factoryUpdateRef = "main"

var errFactoryUpdateBusy = errors.New("a factory update is already waiting or running")

func (s *Server) factoryUpdateDir() string {
	return s.state().config.Server.FactoryUpdate
}

func (s *Server) getFactoryUpdate(w http.ResponseWriter, _ *http.Request, _ string) {
	writeJSON(w, http.StatusOK, readFactoryUpdate(s.factoryUpdateDir()))
}

func (s *Server) requestFactoryUpdate(w http.ResponseWriter, _ *http.Request, tokenName string) {
	dir := s.factoryUpdateDir()
	if dir == "" {
		writeError(w, http.StatusConflict, errors.New("factory updates are not set up: set server.factory_update to the updater's spool directory"))
		return
	}
	request := FactoryUpdateRequest{
		Ref:         factoryUpdateRef,
		RequestedBy: tokenName,
		RequestedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeFactoryUpdateRequest(dir, request); err != nil {
		if errors.Is(err, errFactoryUpdateBusy) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	fmt.Fprintf(s.log, "machinist: %s requested a factory update (%s)\n", request.RequestedBy, request.Ref)
	writeJSON(w, http.StatusAccepted, readFactoryUpdate(dir))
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
