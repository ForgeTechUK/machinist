package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

// A failed job is not run again until something has changed: the same work on
// the same factory fails the same way. What counts depends on whose fault the
// failure was, which the pipeline's on_failure hook says in its note:
//
//   - the machine's, or model credit: time passes, so it always may;
//   - main's: unless a check on main's newest commit has failed;
//   - the factory's, the work's or a person's: once a newer factory was
//     installed after the failed run started, as a run keeps the factory it
//     started with.
//
// A note on the rerun counts for every owner: it is what changed, or the
// answer the job asked for, and every agent step reads it. A failure the hook
// said nothing about has no owner, so it may always run again.

// nothingChangedCode marks the refusal, so the web UI can ask for the note.
const nothingChangedCode = "nothing_changed"

// nothingChangedError refuses a rerun that would only fail the same way.
type nothingChangedError struct{ why string }

func (e *nothingChangedError) Error() string {
	return e.why + " Say what has changed, or answer what the job asked, in a note."
}

// causeOwner is the owner of a cause in a note from a factory that does not
// name one.
var causeOwner = map[string]string{
	"infra": "machine", "quota": "credit", "flaky": "main", "forge-bug": "main",
	"factory-bug": "factory", "work": "work", "ticket": "person", "needs-decision": "person",
}

func failureOwner(doctor json.RawMessage) string {
	var note struct {
		Owner string `json:"owner"`
		Cause string `json:"cause"`
	}
	if json.Unmarshal(doctor, &note) != nil {
		return ""
	}
	if note.Owner != "" {
		return note.Owner
	}
	return causeOwner[note.Cause]
}

// checkRerun returns a nothingChangedError when the job failed and running it
// again would repeat that, or nil.
func (s *Server) checkRerun(ctx context.Context, id, note string) error {
	if strings.TrimSpace(note) != "" {
		return nil
	}
	ticket, err := s.store.Ticket(ctx, id)
	if err != nil {
		return err
	}
	if ticket.State != tickets.StateFailed {
		return nil
	}
	owner := failureOwner(ticket.Doctor)
	switch owner {
	case "main":
		if s.mainStillRed(ctx, ticket) {
			return &nothingChangedError{"Main's CI is still red, so this job would fail on it again."}
		}
		return nil
	case "factory", "work", "person":
	default:
		return nil
	}
	runs, err := s.store.Runs(ctx, id)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		return nil
	}
	failed := runs[len(runs)-1]
	if failed.StartedAt == nil || s.factoryChangedSince(*failed.StartedAt) {
		return nil
	}
	where := ""
	if failed.FailedStep != "" {
		where = " at " + failed.FailedStep
	}
	switch owner {
	case "factory":
		return &nothingChangedError{fmt.Sprintf("The factory's own fault stopped this job%s, and no newer factory is installed yet.", where)}
	case "person":
		return &nothingChangedError{fmt.Sprintf("This job stopped%s for a person's decision.", where)}
	}
	return &nothingChangedError{fmt.Sprintf("Nothing has changed since this job failed%s.", where)}
}

// factoryChangedSince says whether an update installed another factory after
// at. Without an updater the control plane can't tell, so it says no and the
// note is the way through.
func (s *Server) factoryChangedSince(at time.Time) bool {
	view := readFactoryUpdate(s.state().config.Server.FactoryUpdate)
	if view.Status == nil || view.Status.State != "done" || view.Status.SHA == view.Status.PreviousSHA {
		return false
	}
	finished, err := time.Parse(time.RFC3339, view.Status.FinishedAt)
	return err == nil && finished.After(at)
}

// mainStillRed says whether a check has failed on the newest commit of the
// branch the job targets. One still queued or cancelled says nothing against
// that commit: a busy main always has some, often of workflows that are no
// part of its CI, and the pipeline's intake looks at main again. An answer
// GitHub doesn't give is no reason to hold the job.
func (s *Server) mainStillRed(ctx context.Context, ticket tickets.Ticket) bool {
	if s.factoryCI.reader == nil {
		return false
	}
	branch := ticket.BaseBranch
	if branch == "" {
		branch = "main"
	}
	sha, err := s.factoryCI.reader.BranchHead(ctx, ticket.Repo, branch)
	if err != nil {
		return false
	}
	checks, err := s.factoryCI.reader.CommitChecks(ctx, ticket.Repo, sha)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(checks, func(check ghclient.CommitCheck) bool {
		return check.State == ghclient.CheckFailed && !check.Cancelled
	})
}

// writeRerunError answers a refused rerun, marking one that only needs a note.
func writeRerunError(w http.ResponseWriter, err error) {
	var unchanged *nothingChangedError
	if errors.As(err, &unchanged) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": nothingChangedCode})
		return
	}
	writeTicketError(w, err)
}
