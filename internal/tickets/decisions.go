package tickets

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// Ask is what a failed job puts to a person: a proposal to approve or reject,
// or a question to answer. It is read from the doctor's note, so a client can
// show it without knowing how the note is laid out.
type Ask struct {
	// ID changes with anything the person is shown, so an answer to one ask
	// is never taken for the next.
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Why   string `json:"why,omitempty"`
	// Effect is what approving does and what it doesn't cover.
	Effect string `json:"effect,omitempty"`
	// Commands are the exact commands an approval gives the pipeline.
	Commands []string `json:"commands,omitempty"`
	// From is the step the job resumes from. Empty is the step that failed.
	From string `json:"from,omitempty"`
	// Options are ready answers to a question.
	Options []string `json:"options,omitempty"`
	// Class names the kind of case a proposal is, when an approval may stand
	// for the next one like it; ClassLabel says it in words.
	Class      string `json:"class,omitempty"`
	ClassLabel string `json:"class_label,omitempty"`
}

const (
	AskProposal = "proposal"
	AskQuestion = "question"
)

// Limits on what an ask may hold, so that a card shows all of what it asks.
const (
	maxAskCommands = 20
	maxAskCommand  = 600
	maxAskOptions  = 4
	maxAskOption   = 80
)

// standingCommands are the pipeline commands whose approval a person may let
// stand for the next case like it. Nothing that weakens a test or a security
// check is here: each of those is asked every time.
var standingCommands = []string{"ship-unproven"}

// AskOf reads what a failed job asks of a person, or nil.
func AskOf(ticket Ticket) *Ask {
	if ticket.State != StateFailed || len(ticket.Doctor) == 0 {
		return nil
	}
	var note struct {
		NeedsYou  bool   `json:"needs_you"`
		ForPerson string `json:"for_person"`
		Why       string `json:"why"`
		Action    struct {
			Kind     string   `json:"kind"`
			Question string   `json:"question"`
			From     string   `json:"from"`
			Options  []string `json:"options"`
			Proposal *Ask     `json:"proposal"`
		} `json:"action"`
	}
	if json.Unmarshal(ticket.Doctor, &note) != nil || !note.NeedsYou {
		return nil
	}
	var ask Ask
	if proposal := note.Action.Proposal; note.Action.Kind == "propose" && proposal != nil && proposal.valid() {
		ask = *proposal
		ask.Kind, ask.Options = AskProposal, nil
		if !ask.mayStand() {
			ask.Class, ask.ClassLabel = "", ""
		}
	} else {
		ask = Ask{Kind: AskQuestion, Title: strings.TrimSpace(note.ForPerson), Why: note.Why, From: note.Action.From}
		// Ready answers belong to the doctor's own question, not to one put
		// on the job since.
		if question := strings.TrimSpace(note.Action.Question); ask.Title == "" || ask.Title == question {
			ask.Title = question
			for _, option := range note.Action.Options {
				if option = strings.TrimSpace(option); option != "" && len(option) <= maxAskOption && len(ask.Options) < maxAskOptions {
					ask.Options = append(ask.Options, option)
				}
			}
		}
		if ask.Title == "" {
			return nil
		}
	}
	ask.ID = ""
	body, err := json.Marshal(ask)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(append(body, ticket.ID...))
	ask.ID = hex.EncodeToString(sum[:8])
	return &ask
}

// valid says whether a proposal can be shown whole and carried out: it has a
// title, and each command is one line of the pipeline's own.
func (a Ask) valid() bool {
	if strings.TrimSpace(a.Title) == "" || len(a.Commands) > maxAskCommands {
		return false
	}
	for _, command := range a.Commands {
		if !strings.HasPrefix(command, "/factory ") || len(command) > maxAskCommand || strings.ContainsAny(command, "\r\n\x00") {
			return false
		}
	}
	return true
}

// mayStand says whether an approval of this proposal may stand for later ones
// of its class, which is named "<command>:<case>".
func (a Ask) mayStand() bool {
	command, name, ok := strings.Cut(a.Class, ":")
	if !ok || name == "" || a.ClassLabel == "" || len(a.Commands) == 0 || !slices.Contains(standingCommands, command) {
		return false
	}
	return !slices.ContainsFunc(a.Commands, func(line string) bool {
		return !strings.HasPrefix(line, "/factory "+command+" ")
	})
}

// What was decided about an ask, or by the doctor itself.
const (
	DecisionApproved  = "approved"
	DecisionRejected  = "rejected"
	DecisionAnswered  = "answered"
	DecisionOverruled = "overruled"
)

// Decision is one answer given on a job. The pipeline reads the approved ones
// from here, where no agent can write, rather than from the job's own files.
type Decision struct {
	ID         string    `json:"id"`
	TicketID   string    `json:"ticket_id"`
	Repo       string    `json:"repo"`
	Decision   string    `json:"decision"`
	Title      string    `json:"title"`
	Commands   []string  `json:"commands,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	By         string    `json:"by"`
	At         time.Time `json:"at"`
	Class      string    `json:"class,omitempty"`
	ClassLabel string    `json:"class_label,omitempty"`
	// Standing means the approval holds for the next proposal of its class in
	// the repository too, until someone withdraws it.
	Standing bool `json:"standing,omitempty"`
	// UnderID is the standing approval this one was given under.
	UnderID string `json:"under_id,omitempty"`
	// Check and Data say what the doctor overruled, and with what proof.
	Check string          `json:"check,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// ErrAskChanged means the job no longer asks what the answer was given to.
var ErrAskChanged = errors.New("this job no longer asks that; reload to see what it asks now")

// ErrOverruled means the doctor already overruled this check on the job.
var ErrOverruled = errors.New("the doctor has already overruled this check on this job")

const decisionColumns = `id,ticket_id,repo,decision,title,commands,reason,decided_by,decided_at,class,class_label,standing,under_id,overruled_check,data`

func scanDecision(row interface{ Scan(...any) error }) (Decision, error) {
	var d Decision
	var commands, at, data string
	var standing int
	if err := row.Scan(&d.ID, &d.TicketID, &d.Repo, &d.Decision, &d.Title, &commands, &d.Reason, &d.By, &at, &d.Class, &d.ClassLabel, &standing, &d.UnderID, &d.Check, &data); err != nil {
		return Decision{}, err
	}
	if commands != "" {
		if err := json.Unmarshal([]byte(commands), &d.Commands); err != nil {
			return Decision{}, err
		}
	}
	if data != "" {
		d.Data = json.RawMessage(data)
	}
	if parsed := parseTime(sql.NullString{String: at, Valid: true}); parsed != nil {
		d.At = *parsed
	}
	d.Standing = standing == 1
	return d, nil
}

// AddDecision keeps a decision on a job. An overrule is refused with
// ErrOverruled when the job already has one for the same check.
func (s *Store) AddDecision(ctx context.Context, d Decision) (Decision, error) {
	id, err := randomHex(12)
	if err != nil {
		return Decision{}, err
	}
	d.ID, d.At = "d_"+id, s.now()
	commands := ""
	if len(d.Commands) > 0 {
		body, err := json.Marshal(d.Commands)
		if err != nil {
			return Decision{}, err
		}
		commands = string(body)
	}
	standing := 0
	if d.Standing {
		standing = 1
	}
	err = s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, d.TicketID)
		if err != nil {
			return err
		}
		d.Repo = ticket.Repo
		if d.Decision == DecisionOverruled {
			var before int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM decisions WHERE ticket_id=? AND decision=? AND overruled_check=?`, d.TicketID, DecisionOverruled, d.Check).Scan(&before); err != nil {
				return err
			}
			if before > 0 {
				return ErrOverruled
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO decisions(`+decisionColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			d.ID, d.TicketID, d.Repo, d.Decision, d.Title, commands, d.Reason, d.By, stamp(d.At), d.Class, d.ClassLabel, standing, d.UnderID, d.Check, string(d.Data))
		return err
	})
	return d, err
}

// DropDecision takes back a decision whose job did not start again on it.
func (s *Store) DropDecision(ctx context.Context, id string) error {
	_, err := s.q().ExecContext(ctx, `DELETE FROM decisions WHERE id=?`, id)
	return err
}

// Decisions are the answers given on a job, oldest first.
func (s *Store) Decisions(ctx context.Context, ticketID string) ([]Decision, error) {
	return s.decisions(ctx, `WHERE ticket_id=? ORDER BY decided_at,id`, ticketID)
}

// StandingDecisions are the approvals that hold for later jobs, newest first.
func (s *Store) StandingDecisions(ctx context.Context) ([]Decision, error) {
	return s.decisions(ctx, `WHERE standing=1 ORDER BY decided_at DESC,id`)
}

func (s *Store) decisions(ctx context.Context, where string, args ...any) ([]Decision, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT `+decisionColumns+` FROM decisions `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []Decision{}
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, d)
	}
	return found, rows.Err()
}

// WithdrawDecision stops an approval from standing for later jobs. The job it
// was given on keeps it.
func (s *Store) WithdrawDecision(ctx context.Context, id string) error {
	result, err := s.q().ExecContext(ctx, `UPDATE decisions SET standing=0 WHERE id=? AND standing=1`, id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// StandingFor is the approval that covers a job's proposal, if one stands for
// its class in the job's repository. One the job already had for the same
// commands did not help, so it isn't given twice.
func (s *Store) StandingFor(ctx context.Context, ticket Ticket, ask *Ask) (Decision, bool, error) {
	if ask == nil || ask.Kind != AskProposal || ask.Class == "" {
		return Decision{}, false, nil
	}
	given, err := s.Decisions(ctx, ticket.ID)
	if err != nil {
		return Decision{}, false, err
	}
	for _, d := range given {
		if d.Decision == DecisionRejected && d.Class == ask.Class || slices.Equal(d.Commands, ask.Commands) {
			return Decision{}, false, nil
		}
	}
	standing, err := s.StandingDecisions(ctx)
	if err != nil {
		return Decision{}, false, err
	}
	for _, d := range standing {
		if d.Class == ask.Class && strings.EqualFold(d.Repo, ticket.Repo) {
			return d, true, nil
		}
	}
	return Decision{}, false, nil
}

// ResumeAsked runs a failed job again now that what it asked is settled: from
// fromStep, or from the start when that is empty or the failed run left
// nothing to resume from. touch is the person's touch it counts as, empty when
// nobody was asked.
func (s *Store) ResumeAsked(ctx context.Context, ticketID, by, touch, fromStep, note string) (Ticket, error) {
	comments := []Comment{{Body: note}}
	if fromStep = strings.TrimSpace(fromStep); fromStep != "" {
		ticket, err := s.replyAs(ctx, ticketID, by, touch, comments, fromStep, nil)
		if !errors.Is(err, ErrNoCheckpoint) {
			return ticket, err
		}
	}
	return s.replyAs(ctx, ticketID, by, touch, comments, "", nil)
}
