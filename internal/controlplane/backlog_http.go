package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// BypassLabel is what "Bypass block" puts on an issue: the factory's dispatch
// starts it although drain PR queue mode is on.
const BypassLabel = "factory:bypass"

// backlogItem is one issue waiting to become a job, as a step reported it in
// protocol.BacklogFile. Machinist reads only these fields; the rest is kept.
type backlogItem struct {
	Number   int                        `json:"number"`
	Priority bool                       `json:"priority"`
	Next     bool                       `json:"next"`
	Bypass   bool                       `json:"bypass"`
	Extra    map[string]json.RawMessage `json:"-"`
}

func (b *backlogItem) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &b.Extra); err != nil {
		return err
	}
	type plain backlogItem
	return json.Unmarshal(data, (*plain)(b))
}

func (b backlogItem) MarshalJSON() ([]byte, error) {
	out := map[string]any{}
	for key, value := range b.Extra {
		out[key] = value
	}
	out["number"], out["priority"], out["next"] = b.Number, b.Priority, b.Next
	if b.Bypass {
		out["bypass"] = true
	}
	return json.Marshal(out)
}

// backlog is one repository's latest backlog: queued (ready, in the order the
// work will be taken) and blocked (each with its reason).
type backlog struct {
	Repo        string `json:"repo"`
	GeneratedAt string `json:"generated_at,omitempty"`
	Stopped     string `json:"stopped,omitempty"`
	// Intake is where the job that reported it came from, such as
	// schedule:dispatch. LastRun is that intake's newest job, filled in when
	// the board asks.
	Intake  string        `json:"intake,omitempty"`
	LastRun *lastRun      `json:"last_run,omitempty"`
	Queued  []backlogItem `json:"queued"`
	Blocked []backlogItem `json:"blocked"`
	// Human holds tickets a person must act on first (held, not labelled
	// ready-for-agent, claimed), apart from those that clear by themselves.
	Human []backlogItem `json:"human,omitempty"`
	// InFlight is dispatch's count of the jobs in flight: live against its
	// cap, and those waiting on the merge queue or on a person.
	InFlight *inFlight `json:"in_flight,omitempty"`
}

type inFlight struct {
	Live             int `json:"live"`
	Cap              int `json:"cap"`
	MergeQueue       int `json:"merge_queue"`
	WaitingOnAPerson int `json:"waiting_on_a_person"`
}

// backlogs keeps the latest backlog per repository, in memory and in a file
// beside a SQLite database, so the board has one after a restart.
type backlogs struct {
	mu     sync.Mutex
	path   string
	byRepo map[string]backlog
}

func newBacklogs(database string) *backlogs {
	b := &backlogs{byRepo: map[string]backlog{}}
	if database != "" && !strings.Contains(database, "://") {
		b.path = filepath.Join(filepath.Dir(database), "backlog.json")
		if body, err := os.ReadFile(b.path); err == nil {
			_ = json.Unmarshal(body, &b.byRepo)
		}
	}
	return b
}

func (b *backlogs) save() {
	if b.path == "" {
		return
	}
	body, err := json.Marshal(b.byRepo)
	if err != nil {
		return
	}
	tmp := b.path + ".tmp"
	if os.WriteFile(tmp, body, 0o600) == nil {
		_ = os.Rename(tmp, b.path)
	}
}

// lastRun is the newest job of the automation that reports a backlog, so the
// board can say when it last ran and whether that failed.
type lastRun struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	UpdatedAt string `json:"updated_at"`
}

func (b *backlogs) put(repo, intake string, raw json.RawMessage) error {
	var got backlog
	if err := json.Unmarshal(raw, &got); err != nil {
		return err
	}
	got.Repo, got.Intake, got.LastRun = repo, intake, nil
	b.mu.Lock()
	defer b.mu.Unlock()
	b.byRepo[strings.ToLower(repo)] = got
	b.save()
	return nil
}

func (b *backlogs) list() []backlog {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backlog, 0, len(b.byRepo))
	for _, one := range b.byRepo {
		out = append(out, one)
	}
	slices.SortFunc(out, func(x, y backlog) int { return strings.Compare(x.Repo, y.Repo) })
	return out
}

// bypass marks a queued issue as let through drain PR queue mode, in its
// place. It reports whether the issue was queued.
func (b *backlogs) bypass(repo string, number int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strings.ToLower(repo)
	one, ok := b.byRepo[key]
	at := slices.IndexFunc(one.Queued, func(item backlogItem) bool { return item.Number == number })
	if !ok || at < 0 {
		return false
	}
	one.Queued = slices.Clone(one.Queued)
	one.Queued[at].Bypass, one.Queued[at].Next = true, true
	b.byRepo[key] = one
	b.save()
	return true
}

// prioritise moves a queued issue to the top, marked, keeping how many are
// next up. It reports whether the issue was queued.
func (b *backlogs) prioritise(repo string, number int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	one, ok := b.byRepo[strings.ToLower(repo)]
	if !ok {
		return false
	}
	at := slices.IndexFunc(one.Queued, func(item backlogItem) bool { return item.Number == number })
	if at < 0 {
		return false
	}
	nextUp := 0
	for _, item := range one.Queued {
		if item.Next {
			nextUp++
		}
	}
	item := one.Queued[at]
	item.Priority = true
	queued := append([]backlogItem{item}, slices.Delete(slices.Clone(one.Queued), at, at+1)...)
	// Marked items stay ahead of the rest, in the order they were marked.
	slices.SortStableFunc(queued, func(x, y backlogItem) int {
		switch {
		case x.Priority == y.Priority:
			return 0
		case x.Priority:
			return -1
		}
		return 1
	})
	for i := range queued {
		queued[i].Next = i < nextUp
	}
	one.Queued = queued
	b.byRepo[strings.ToLower(repo)] = one
	b.save()
	return true
}

// recordBacklog keeps the backlog a succeeded run reported, for its job's
// repository.
func (s *Server) recordBacklog(r *http.Request, runID string, completion protocol.Completion) {
	if s.backlog == nil || len(completion.Backlog) == 0 || completion.State != tickets.RunSucceeded {
		return
	}
	run, err := s.store.Run(r.Context(), runID)
	if err != nil {
		return
	}
	ticket, err := s.store.Ticket(r.Context(), run.TicketID)
	if err != nil {
		return
	}
	if err := s.backlog.put(ticket.Repo, ticket.Source, completion.Backlog); err != nil {
		fmt.Fprintf(s.log, "machinist: run %s left a backlog that is not valid: %v\n", runID, err)
	}
}

func (s *Server) listBacklog(w http.ResponseWriter, r *http.Request, _ string) {
	if s.backlog == nil {
		writeJSON(w, http.StatusOK, map[string]any{"backlogs": []backlog{}})
		return
	}
	s.writeBacklogs(w, r)
}

// writeBacklogs answers with every backlog, and whether drain PR queue mode
// holds what is queued in them.
func (s *Server) writeBacklogs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"backlogs": s.withLastRuns(r, s.backlog.list()),
		"draining": s.switchOn(r.Context(), tickets.SwitchDrain),
	})
}

// withLastRuns fills in each backlog's LastRun: the newest job from the same
// intake and repository, which may have failed since the backlog was kept.
func (s *Server) withLastRuns(r *http.Request, list []backlog) []backlog {
	for i, one := range list {
		if one.Intake == "" || s.store == nil {
			continue
		}
		page, err := s.store.ListTicketsPage(r.Context(), tickets.TicketFilter{Intake: one.Intake, Repo: one.Repo, Limit: 1})
		if err != nil || len(page.Tickets) == 0 {
			continue
		}
		newest := page.Tickets[0]
		list[i].LastRun = &lastRun{ID: newest.ID, State: newest.State, UpdatedAt: newest.UpdatedAt.UTC().Format(time.RFC3339)}
	}
	return list
}

// doNext labels a queued issue tickets.PriorityLabel on GitHub, so the next
// dispatch takes it first, and moves it to the top of the board now.
func (s *Server) doNext(w http.ResponseWriter, r *http.Request, tokenName string) {
	s.markQueued(w, r, tokenName, tickets.PriorityLabel, "backlog.do_next", s.backlog.prioritise)
}

// bypassDrain labels a queued issue BypassLabel on GitHub, so the next dispatch
// may start it while drain PR queue mode is on, and marks it on the board now.
func (s *Server) bypassDrain(w http.ResponseWriter, r *http.Request, tokenName string) {
	s.markQueued(w, r, tokenName, BypassLabel, "backlog.bypass", s.backlog.bypass)
}

// markQueued labels the queued issue a request names, shows it on the board
// with mark, and answers with the backlog as it now stands.
func (s *Server) markQueued(w http.ResponseWriter, r *http.Request, tokenName, label, action string, mark func(repo string, number int) bool) {
	var request struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
	}
	if !decodeJSON(w, r, 4<<10, &request) {
		return
	}
	configured := s.state().config.GitHub.Repositories
	if request.Number <= 0 || !slices.ContainsFunc(configured, func(repo string) bool { return strings.EqualFold(repo, request.Repo) }) {
		writeError(w, http.StatusBadRequest, errors.New("name a configured repository and an issue number"))
		return
	}
	if s.backlog == nil || !s.backlog.hasQueued(request.Repo, request.Number) {
		writeError(w, http.StatusNotFound, fmt.Errorf("#%d is not queued in %s's backlog", request.Number, request.Repo))
		return
	}
	if err := s.client.AddLabels(r.Context(), request.Repo, request.Number, []string{label}); err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("label #%d on GitHub: %w", request.Number, err))
		return
	}
	mark(request.Repo, request.Number)
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, action, actorID, actorName, fmt.Sprintf("%s#%d", request.Repo, request.Number), "succeeded")
	s.writeBacklogs(w, r)
}

func (b *backlogs) hasQueued(repo string, number int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	one, ok := b.byRepo[strings.ToLower(repo)]
	return ok && slices.ContainsFunc(one.Queued, func(item backlogItem) bool { return item.Number == number })
}
