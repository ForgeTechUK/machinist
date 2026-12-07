package harness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SeatsEnv limits how many agents may run on a harness at once on this
// machine, such as "pi=2". A harness it does not name has no limit. The
// runner passes it to steps from its env list.
const SeatsEnv = "MACHINIST_SEATS"

// SeatDirEnv is the directory that holds the seat locks, shared by every step
// on the machine. It defaults to machinist-seats in the system's temp dir.
const SeatDirEnv = "MACHINIST_SEAT_DIR"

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

// Choose picks what the agent runs on: its own harness when a seat is free,
// otherwise the first fallback that has a free seat and whose program is
// installed. When every choice is limited and full, it waits for the first to
// free up. The seat it returns is held until Release.
func (a Agent) Choose(ctx context.Context, seats Seats, dir string, waiting func(Agent)) (Agent, *Seat, error) {
	choices := []Agent{a}
	for _, fallback := range a.Fallbacks {
		next, err := a.Override(fallback.Harness, fallback.Model)
		if err != nil || !installed(next) {
			continue
		}
		choices = append(choices, next)
	}
	told := false
	for {
		for _, choice := range choices {
			limit := seats[choice.Harness]
			if limit <= 0 {
				return choice, nil, nil
			}
			seat, err := takeSeat(dir, choice.Harness, limit)
			if err != nil {
				return Agent{}, nil, err
			}
			if seat != nil {
				return choice, seat, nil
			}
		}
		if !told && waiting != nil {
			waiting(a)
			told = true
		}
		select {
		case <-ctx.Done():
			return Agent{}, nil, ctx.Err()
		case <-time.After(seatPoll):
		}
	}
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
