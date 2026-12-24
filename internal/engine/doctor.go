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
		// Check and Data say what an overrule sets aside, and its proof.
		Check string          `json:"check"`
		Data  json.RawMessage `json:"data"`
		// Bug is a factory bug to file beside a retry or an overrule.
		Bug *factoryBug `json:"bug"`
	} `json:"action"`
}

// factoryBug is a bug of the pipeline's own, known by its signature.
type factoryBug struct {
	Signature string `json:"signature"`
	Title     string `json:"title"`
	Body      string `json:"body"`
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
	// DoctorPropose puts a step to a person to approve or reject. The job
	// waits in Needs you until they do, unless an earlier approval stands for
	// the same kind of step.
	DoctorPropose = "propose"
	// DoctorOverrule sets one bookkeeping check aside and runs the job on.
	// Machinist keeps the overrule, and the check reads it from there and
	// proves it before it counts. Each check is overruled once per job.
	DoctorOverrule = "overrule"
)

// applyDoctor keeps what a failed run's on_failure hook said, then does what
// it asked when Machinist may: run the job again (within MaxDoctorRetries,
// never the same failure twice), set a bookkeeping check aside, put a proposal
// to a person, or start a factory fix job. What Machinist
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
		if filed := e.fileBeside(ctx, ticket, note); filed != "" {
			comment += " " + filed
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
	case DoctorOverrule:
		var done bool
		if outcome, done = e.overrule(ctx, ticket, note); done {
			return
		}
		askPerson(fields, "The doctor asked to set aside the check that stopped this job, but Machinist did not. Decide what it needs instead.")
	case DoctorPropose:
		if outcome = e.propose(ctx, ticket, fields); outcome == "" {
			return
		}
	case DoctorFactoryBug:
		outcome = e.fileFactoryBug(ctx, ticket, factoryBug{Signature: note.Action.Signature, Title: note.Action.Title, Body: note.Action.Body})
	}
	e.keepDoctor(ctx, ticket.ID, fields, outcome)
}

// overrule keeps the doctor's overrule of one check and runs the job on from
// the step that failed. It says why not when the job already had one for the
// check, or could not run again.
func (e *Engine) overrule(ctx context.Context, ticket tickets.Ticket, note doctorNote) (string, bool) {
	check, why := strings.TrimSpace(note.Action.Check), strings.TrimSpace(note.Action.Why)
	if check == "" || why == "" || !json.Valid(note.Action.Data) {
		return "Not overruled: the doctor gave no check, reason or proof.", false
	}
	kept, err := e.Store.AddDecision(ctx, tickets.Decision{
		TicketID: ticket.ID, Decision: tickets.DecisionOverruled, Title: strings.TrimSpace(note.Action.Title), Reason: why, By: "doctor", Check: check, Data: note.Action.Data,
	})
	if err != nil {
		return "Not overruled: " + err.Error() + ".", false
	}
	comment := fmt.Sprintf("The doctor overruled the check %s: %s.", check, strings.TrimSuffix(why, "."))
	if filed := e.fileBeside(ctx, ticket, note); filed != "" {
		comment += " " + filed
	}
	if _, err := e.Store.ResumeAsked(ctx, ticket.ID, "doctor", "", note.Action.From, comment); err != nil {
		if dropErr := e.Store.DropDecision(ctx, kept.ID); dropErr != nil {
			fmt.Fprintf(e.Log, "machinist: take back the doctor's overrule on job %s: %v\n", ticket.ID, dropErr)
		}
		return "Not overruled: " + err.Error() + ".", false
	}
	fmt.Fprintf(e.Log, "machinist: the doctor overruled %s on job %s\n", check, ticket.ID)
	return "", true
}

// propose keeps the doctor's proposal for a person. When an approval already
// stands for its class, the job runs on under that instead, and propose
// returns "". An unreadable proposal becomes a plain question.
func (e *Engine) propose(ctx context.Context, ticket tickets.Ticket, fields map[string]json.RawMessage) string {
	fields["needs_you"], _ = json.Marshal(true)
	body, err := json.Marshal(fields)
	if err != nil {
		return "Not proposed: " + err.Error()
	}
	asked := ticket
	asked.State, asked.Doctor = tickets.StateFailed, body
	ask := tickets.AskOf(asked)
	if ask == nil || ask.Kind != tickets.AskProposal {
		askPerson(fields, "The doctor proposed a step Machinist can't show on a card. Read what stopped the job, and decide what it needs.")
		return "Not proposed: the doctor's proposal can't be read."
	}
	// Marked for a person, so the card stays on the board until it's settled.
	fields["for_person"], _ = json.Marshal(ask.Title)
	standing, ok, err := e.Store.StandingFor(ctx, ticket, ask)
	if err != nil {
		fmt.Fprintf(e.Log, "machinist: look for a standing approval for job %s: %v\n", ticket.ID, err)
	}
	if !ok {
		return "Waiting for you to approve or reject it."
	}
	kept, err := e.Store.AddDecision(ctx, tickets.Decision{
		TicketID: ticket.ID, Decision: tickets.DecisionApproved, Title: ask.Title, Commands: ask.Commands, By: standing.By,
		Reason: "The same answer as before: " + standing.Title, Class: ask.Class, ClassLabel: ask.ClassLabel, UnderID: standing.ID,
	})
	if err == nil {
		comment := fmt.Sprintf("Approved under the standing answer %s gave on %s (%s): %s", standing.By, standing.At.Format("2 January 2006"), ask.ClassLabel, ask.Title)
		if _, err = e.Store.ResumeAsked(ctx, ticket.ID, "doctor", "", ask.From, comment); err == nil {
			return ""
		}
		if dropErr := e.Store.DropDecision(ctx, kept.ID); dropErr != nil {
			fmt.Fprintf(e.Log, "machinist: take back the standing answer on job %s: %v\n", ticket.ID, dropErr)
		}
	}
	return "An earlier answer covers this, but the job did not start again on it: " + err.Error()
}

// fileBeside files the factory bug a retry or an overrule came with, so that
// getting past a bug never hides it.
func (e *Engine) fileBeside(ctx context.Context, ticket tickets.Ticket, note doctorNote) string {
	if note.Action.Bug == nil {
		return ""
	}
	return e.fileFactoryBug(ctx, ticket, *note.Action.Bug)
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
func (e *Engine) fileFactoryBug(ctx context.Context, ticket tickets.Ticket, bug factoryBug) string {
	fix := e.DoctorFix
	title := strings.TrimSpace(bug.Title)
	signature := strings.TrimSpace(bug.Signature)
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
		title, link, ticket.Repo, ticket.Agent, strings.TrimSpace(bug.Body), signature)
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
