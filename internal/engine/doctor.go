package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/owainlewis/machinist/internal/tickets"
)

// DoctorFix is where a doctor's factory bug goes: a job on Pipeline in Repo,
// such as the factory's own repository. Without both, a factory bug stays a
// note on the failed job for a person.
type DoctorFix struct {
	Repo     string
	Pipeline string
}

// doctorNote is what Machinist reads of an on_failure hook's doctor.json. The
// rest of the object is kept and shown as it is.
type doctorNote struct {
	Action struct {
		Kind      string `json:"kind"`
		From      string `json:"from"`
		Signature string `json:"signature"`
		Title     string `json:"title"`
		Body      string `json:"body"`
		Why       string `json:"why"`
	} `json:"action"`
}

// The doctor actions Machinist carries out. Any other kind is the hook's own
// business (it filed an issue, relabelled a pull request) or a note for a
// person.
const (
	DoctorRetry      = "retry"
	DoctorFactoryBug = "factory_bug"
	// DoctorAsk leaves the job to a person, with a question. Machinist turns
	// an action it would not carry out into one.
	DoctorAsk = "ask"
)

// applyDoctor keeps what a failed run's on_failure hook said, then does what
// it asked when Machinist may: run the job again (within MaxDoctorRetries,
// never the same failure twice) or start a factory fix job. What Machinist
// did, or why not, goes in the note as "outcome", for the job page.
func (e *Engine) applyDoctor(ctx context.Context, ticket tickets.Ticket, raw json.RawMessage) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	var note doctorNote
	_ = json.Unmarshal(raw, &note)
	outcome := ""
	switch note.Action.Kind {
	case DoctorRetry:
		why := strings.TrimSpace(note.Action.Why)
		if why == "" {
			why = "the failure looks like one a retry clears"
		}
		from := strings.TrimSpace(note.Action.From)
		comment := "The doctor retried the job: " + why + "."
		if from != "" {
			comment = fmt.Sprintf("The doctor retried the job from %s: %s.", from, why)
		}
		retried := fmt.Sprintf("Retried (%d of %d).", ticket.DoctorRetries+1, tickets.MaxDoctorRetries)
		if tickets.FreeDoctorRetry(note.Action.Signature) {
			retried = "Retried: the failure was not the job's own, so it does not count toward the doctor's retries."
		}
		// The note goes on the ticket first: a retry clears it.
		e.keepDoctor(ctx, ticket.ID, fields, retried)
		if _, err := e.Store.DoctorRetry(ctx, ticket.ID, note.Action.Signature, from, comment); err != nil {
			if errors.Is(err, tickets.ErrDoctorRetrySpent) {
				outcome = "Not retried: the doctor has used its retries on this job, or already retried this failure."
			} else {
				outcome = "Not retried: " + err.Error()
			}
			// The retry the note asked for did not happen, so the job is a
			// person's call, and the panel must not offer the retry as done.
			askPerson(fields, "The doctor asked to retry this job, but Machinist did not. Retry it yourself, or decide what it needs instead.")
			break
		}
		fmt.Fprintf(e.Log, "machinist: the doctor retried job %s\n", ticket.ID)
		return
	case DoctorFactoryBug:
		outcome = e.fileFactoryBug(ctx, ticket, note)
	}
	e.keepDoctor(ctx, ticket.ID, fields, outcome)
}

// askPerson turns a doctor's note whose action Machinist did not carry out
// into a question for a person: the action becomes "ask", keeping what the
// doctor asked for as "requested", and the note says the job needs a person.
func askPerson(fields map[string]json.RawMessage, question string) {
	action := map[string]json.RawMessage{}
	_ = json.Unmarshal(fields["action"], &action)
	if kind, ok := action["kind"]; ok {
		action["requested"] = kind
	}
	action["kind"], _ = json.Marshal(DoctorAsk)
	action["question"], _ = json.Marshal(question)
	fields["action"], _ = json.Marshal(action)
	fields["needs_you"], _ = json.Marshal(true)
}

func (e *Engine) keepDoctor(ctx context.Context, ticketID string, fields map[string]json.RawMessage, outcome string) {
	if outcome != "" {
		fields["outcome"], _ = json.Marshal(outcome)
	} else {
		delete(fields, "outcome")
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return
	}
	if err := e.Store.SetDoctor(ctx, ticketID, body); err != nil {
		fmt.Fprintf(e.Log, "machinist: keep the doctor's note on job %s: %v\n", ticketID, err)
	}
}

// fileFactoryBug starts a job for a factory bug (by its signature) on the
// DoctorFix pipeline. A bug already filed links to its job instead, unless
// that job ended without a fix: then the bug gets another one, up to
// MaxFactoryFixJobs.
func (e *Engine) fileFactoryBug(ctx context.Context, ticket tickets.Ticket, note doctorNote) string {
	fix := e.DoctorFix
	title := strings.TrimSpace(note.Action.Title)
	signature := strings.TrimSpace(note.Action.Signature)
	if fix.Repo == "" || fix.Pipeline == "" {
		return "A factory bug, for a person: Machinist has no factory fix pipeline set."
	}
	if title == "" || signature == "" {
		return "A factory bug, for a person: the doctor gave no title or signature."
	}
	if e.Factory != nil {
		if _, ok := e.Factory.Preset(fix.Pipeline); !ok {
			return fmt.Sprintf("A factory bug, for a person: pipeline %s is not in the factory.", fix.Pipeline)
		}
	}
	link := ticket.ID
	if base := strings.TrimRight(e.PublicURL, "/"); base != "" {
		link = base + "/#/jobs/" + ticket.ID
	}
	body := fmt.Sprintf("%s\n\nThe doctor found this factory bug on job %s (%s, pipeline %s).\n\n%s\n\nSignature: %s",
		title, link, ticket.Repo, ticket.Agent, strings.TrimSpace(note.Action.Body), signature)
	if e.Trigger == nil {
		return "A factory bug, for a person: Machinist cannot start jobs from here."
	}
	// The first fix job for a bug has the key doctor:<signature>, and each
	// later one, started once the one before it ended without a fix,
	// doctor:<signature>:<n>.
	var created tickets.Ticket
	for attempt := 1; attempt <= MaxFactoryFixJobs; attempt++ {
		key := "doctor:" + signature
		if attempt > 1 {
			key = fmt.Sprintf("%s:%d", key, attempt)
		}
		var fresh bool
		var err error
		created, fresh, err = e.Trigger(ctx, TriggerRequest{
			Key:            key,
			Preset:         fix.Pipeline,
			Repo:           fix.Repo,
			Prompt:         body,
			ParentTicketID: ticket.ID,
			By:             "doctor",
		})
		if err != nil {
			return "A factory bug, for a person: Machinist could not start the fix job: " + err.Error()
		}
		if fresh {
			fmt.Fprintf(e.Log, "machinist: the doctor started factory fix job %s for job %s\n", created.ID, ticket.ID)
			return fmt.Sprintf("A factory bug: started fix job %s on %s, which opens a draft pull request for review.", created.ID, fix.Repo)
		}
		if !fixJobFailed(created) {
			return fmt.Sprintf("A known factory bug: fix job %s has it already.", created.ID)
		}
	}
	return fmt.Sprintf("A factory bug, for a person: %d fix jobs for it ended without a fix, the last %s.", MaxFactoryFixJobs, created.ID)
}

// MaxFactoryFixJobs is how many fix jobs the doctor may start for one factory
// bug, each after the one before it ended without a fix.
const MaxFactoryFixJobs = 5

// fixJobFailed says whether a factory fix job is over without a fix: its pull
// request was closed unmerged, or it failed or was cancelled before opening
// one. A fix job still going, with a pull request open or merged, or done
// with nothing to change, still answers for the bug.
func fixJobFailed(job tickets.Ticket) bool {
	switch job.State {
	case tickets.StateDone, tickets.StateFailed, tickets.StateCancelled:
	default:
		return false
	}
	if job.PRNumber == 0 {
		return job.State != tickets.StateDone
	}
	return job.PRState == tickets.PRClosed
}
