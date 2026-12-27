package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SeatsEnv limits how many agents may run in a pool (Agent.CreditPool) at
// once on this machine, such as "pi=4,pi-mistral=4". A pool it does not name
// has no limit. The
// runner passes it to steps from its env list.
const SeatsEnv = "MACHINIST_SEATS"

// SeatDirEnv is the directory that holds the seat locks, shared by every step
// on the machine. It defaults to machinist-seats in the system's temp dir.
const SeatDirEnv = "MACHINIST_SEAT_DIR"

// SeatParkAfter is how long a step waits in place for a free seat when
// every choice with credit has all its seats taken. Then Choose returns
// ErrSeatsFull and the step parks until SeatRetry from now.
var SeatParkAfter = 2 * time.Minute

// SeatRetry is how long a step parked for a seat waits before it tries
// again.
const SeatRetry = 10 * time.Minute

// ErrSeatsFull is Choose's error when every seat it may take stayed taken
// for SeatParkAfter.
var ErrSeatsFull = errors.New("every seat the agent may take is in use")

// seatPoll is how often an agent that found every seat taken looks again.
var seatPoll = 5 * time.Second

// Seats are the per-harness limits from SeatsEnv.
type Seats map[string]int

// ParseSeats reads "pi=2,agy=1". Entries that are not a name and a whole
// number of at least 1 are left out.
func ParseSeats(text string) Seats {
	seats := Seats{}
	for _, part := range strings.Split(text, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if ok && err == nil && n > 0 && strings.TrimSpace(name) != "" {
			seats[strings.TrimSpace(name)] = n
		}
	}
	return seats
}

// Seat is a held seat. Release gives it back; a seat is also given back when
// the process that holds it ends.
type Seat struct{ file *os.File }

// Release gives the seat back. A nil seat (a harness with no limit) does
// nothing.
func (s *Seat) Release() {
	if s != nil && s.file != nil {
		unlockSeat(s.file)
		_ = s.file.Close()
	}
}

// heldEvery is how often a step waiting for credit says so, so the step's
// idle timeout doesn't take it for a hang.
var heldEvery = 10 * time.Minute

// Choices are the agent's own harness and then each fallback whose program is
// installed, in order.
func (a Agent) Choices() []Agent {
	choices := []Agent{a}
	for _, fallback := range a.Fallbacks {
		next, err := a.Override(fallback.Harness, fallback.Model)
		if err != nil || !installed(next) {
			continue
		}
		choices = append(choices, next)
	}
	return choices
}

// Choose picks what the agent runs on: the first of its choices that is not
// out of credit (MarkOut) and has a free seat. Seats are counted per pool
// (CreditPool: Mistral through pi is pi-mistral, apart from Qwen's pi); a
// pool with no seat limit always has one. When every choice that has credit
// is full, it queues for a seat in each of their pools, oldest first, so
// waiting jobs get the seats in the order they asked (queueTurn), and waits,
// calling waiting once with the first of them; after SeatParkAfter it returns ErrSeatsFull, keeping
// its place in the queue for when the parked step comes back. When every choice is out of credit, it waits for
// the first to come back, calling held with when that is, at once and then
// every heldEvery. The seat it returns is held until Release.
func (a Agent) Choose(ctx context.Context, seats Seats, dir string, waiting func(Agent), held func(time.Time)) (Agent, *Seat, error) {
	choices := a.Choices()
	told := false
	var lastHeld, fullSince time.Time
	me := queueName()
	for {
		var soonest time.Time
		withCredit := 0
		var full []string
		var wanted Agent
		for _, choice := range choices {
			if until, out := OutUntil(dir, choice.CreditPool()); out {
				if soonest.IsZero() || until.Before(soonest) {
					soonest = until
				}
				continue
			}
			withCredit++
			pool := choice.CreditPool()
			limit := seats[pool]
			if limit <= 0 {
				leaveQueues(dir, me)
				return choice, nil, nil
			}
			if len(full) == 0 {
				wanted = choice
			}
			full = append(full, pool)
			if !queueTurn(dir, pool, me) {
				continue
			}
			seat, err := takeSeat(dir, pool, limit)
			if err != nil {
				return Agent{}, nil, err
			}
			if seat != nil {
				leaveQueues(dir, me)
				return choice, seat, nil
			}
		}
		if len(full) > 0 {
			joinQueues(dir, me, full)
		}
		if withCredit == 0 {
			if held != nil && (lastHeld.IsZero() || now().Sub(lastHeld) >= heldEvery) {
				held(soonest)
				lastHeld = now()
			}
		} else {
			if !told && waiting != nil {
				waiting(wanted)
				told = true
			}
			// Every seat taken for long: the step parks, as it does for
			// credit, rather than hold its runner slot (Martyn, 20 Dec: a
			// job waits for a Mistral slot the way it waits for credit).
			if fullSince.IsZero() {
				fullSince = now()
			} else if now().Sub(fullSince) >= SeatParkAfter {
				return Agent{}, nil, ErrSeatsFull
			}
		}
		select {
		case <-ctx.Done():
			return Agent{}, nil, ctx.Err()
		case <-time.After(seatPoll):
		}
	}
}

// CreditBack reports, when every harness the agent may run on is out of
// credit, when the first of them comes back.
func (a Agent) CreditBack(dir string) (time.Time, bool) {
	_, back, out := a.creditBack(dir)
	return back, out
}

// CreditBackPool is the credit pool CreditBack's time is for: the one the
// agent waits on. It is empty while any of its harnesses has credit.
func (a Agent) CreditBackPool(dir string) string {
	pool, _, _ := a.creditBack(dir)
	return pool
}

func (a Agent) creditBack(dir string) (pool string, soonest time.Time, _ bool) {
	for _, choice := range a.Choices() {
		until, out := OutUntil(dir, choice.CreditPool())
		if !out {
			return "", time.Time{}, false
		}
		if soonest.IsZero() || until.Before(soonest) {
			pool, soonest = choice.CreditPool(), until
		}
	}
	return pool, soonest, !soonest.IsZero()
}

// installed reports whether the agent's program is on this machine.
func installed(a Agent) bool {
	argv, _ := a.Command("", "")
	if len(argv) == 0 {
		return false
	}
	_, err := exec.LookPath(argv[0])
	return err == nil
}

// takeSeat takes a free one of the harness's limit seats, or returns nil when
// all are taken.
func takeSeat(dir, harnessName string, limit int) (*Seat, error) {
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "machinist-seats")
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return nil, fmt.Errorf("seats: %w", err)
	}
	for i := range limit {
		path := filepath.Join(dir, fmt.Sprintf("%s.%d.lock", harnessName, i))
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			return nil, fmt.Errorf("seats: %w", err)
		}
		if lockSeat(file) {
			return &Seat{file: file}, nil
		}
		_ = file.Close()
	}
	return nil, nil
}

// AgentPrefix starts the lines that say which agent a step is running and on
// what, so the control plane can count the agents running on each harness.
const AgentPrefix = "◆ agent "

// AgentEndLine says the step's agent has stopped.
const AgentEndLine = AgentPrefix + "done"

// AgentStartLine says which agent is starting, on which harness and model:
// "◆ agent implement on pi forgestruck-default".
func AgentStartLine(a Agent) string {
	return strings.TrimSpace(fmt.Sprintf("%s%s on %s %s", AgentPrefix, a.Name, a.Harness, a.Model))
}

// ParseAgentLine reads a line AgentStartLine or AgentEndLine wrote. It
// reports ok for either; a done line gives the zero agent.
func ParseAgentLine(line string) (agent Agent, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimRight(line, "\r"), AgentPrefix)
	if !found {
		return Agent{}, false
	}
	if rest == "done" {
		return Agent{}, true
	}
	name, rest, found := strings.Cut(rest, " on ")
	if !found {
		return Agent{}, false
	}
	harnessName, model, _ := strings.Cut(rest, " ")
	return Agent{Name: name, Harness: harnessName, Model: strings.TrimSpace(model)}, true
}

// queueName is the step's place in the seat queues: its job's branch, which
// stays the same when a parked step comes back, else its process.
func queueName() string {
	if branch := os.Getenv("MACHINIST_BRANCH"); branch != "" {
		return strings.Map(func(r rune) rune {
			if r == '/' || r == os.PathSeparator || r == '.' {
				return '_'
			}
			return r
		}, branch)
	}
	return fmt.Sprintf("pid-%d", os.Getpid())
}

// queueStale is when a queue ticket no step has looked at is dropped: longer
// than a parked step's SeatRetry, so it keeps its place while parked.
var queueStale = SeatRetry + 5*time.Minute

// queueFresh is how recently a step must have looked for its ticket to hold
// others back. A step that parked or died looks no more: its ticket keeps the
// time it asked, so it goes first when it comes back, but the seats don't
// stand empty for it meanwhile.
var queueFresh = 30 * time.Second

func queueDir(dir, pool string) string {
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "machinist-seats")
	}
	return filepath.Join(dir, "queue", pool)
}

// joinQueues takes a ticket in each pool's queue, or refreshes the one it
// has: the ticket holds when the step first asked, and its time of change
// when it last looked.
func joinQueues(dir, me string, pools []string) {
	for _, pool := range pools {
		qdir := queueDir(dir, pool)
		if os.MkdirAll(qdir, 0o777) != nil {
			continue
		}
		path := filepath.Join(qdir, me)
		if _, err := os.Stat(path); err == nil {
			_ = os.Chtimes(path, now(), now())
			continue
		}
		_ = os.WriteFile(path, []byte(now().UTC().Format(time.RFC3339Nano)+"\n"), 0o666)
	}
}

// leaveQueues gives up every ticket the step holds.
func leaveQueues(dir, me string) {
	pools, _ := os.ReadDir(queueDir(dir, ""))
	for _, pool := range pools {
		_ = os.Remove(filepath.Join(queueDir(dir, pool.Name()), me))
	}
}

// queueTurn reports whether the step may take a seat in the pool now: no other
// step is waiting there, or its own ticket is older than those of the steps
// that are. A step with no ticket yet lets those waiting go first.
func queueTurn(dir, pool, me string) bool {
	qdir := queueDir(dir, pool)
	entries, err := os.ReadDir(qdir)
	if err != nil {
		return true
	}
	type ticket struct {
		name  string
		asked time.Time
	}
	var live []ticket
	for _, entry := range entries {
		path := filepath.Join(qdir, entry.Name())
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if now().Sub(info.ModTime()) > queueStale {
			_ = os.Remove(path)
			continue
		}
		if entry.Name() != me && now().Sub(info.ModTime()) > queueFresh {
			continue
		}
		body, _ := os.ReadFile(path)
		asked, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(body)))
		if err != nil {
			asked = info.ModTime()
		}
		live = append(live, ticket{entry.Name(), asked})
	}
	if len(live) == 0 {
		return true
	}
	sort.Slice(live, func(i, j int) bool {
		if !live[i].asked.Equal(live[j].asked) {
			return live[i].asked.Before(live[j].asked)
		}
		return live[i].name < live[j].name
	})
	return live[0].name == me
}
