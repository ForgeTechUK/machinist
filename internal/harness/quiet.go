package harness

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// QuietAfter is how long an agent may print nothing of its own before its job
// is flagged. The agent is never stopped for it: a long build or a slow model
// is work, and only a person can tell those from a hang. The step around it
// prints heartbeats, so its idle timeout never sees the silence.
var QuietAfter = 3 * time.Hour

const (
	quietWords  = " has printed nothing since "
	movingWords = " is printing again"
)

// QuietLine says an agent has printed nothing since a time, and MovingLine
// that it has started again: "◆ agent revise has printed nothing since
// 2026-12-22T09:00:00Z".
func QuietLine(name string, since time.Time) string {
	return AgentPrefix + name + quietWords + since.UTC().Format(time.RFC3339)
}

// MovingLine ends what QuietLine said.
func MovingLine(name string) string { return AgentPrefix + name + movingWords }

// ParseQuietLine reads a line QuietLine or MovingLine wrote. It reports ok
// for either; since is zero for an agent that is printing again.
func ParseQuietLine(line string) (since time.Time, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimRight(line, "\r"), AgentPrefix)
	if !found {
		return time.Time{}, false
	}
	if strings.HasSuffix(rest, movingWords) {
		return time.Time{}, true
	}
	_, at, found := strings.Cut(rest, quietWords)
	if !found {
		return time.Time{}, false
	}
	since, err := time.Parse(time.RFC3339, at)
	return since, err == nil
}

// Quiet watches what an agent prints. Write everything the agent prints to
// it: after QuietAfter with nothing, it writes one QuietLine, and a
// MovingLine once the agent prints again.
type Quiet struct {
	name  string
	after time.Duration
	out   io.Writer

	mu      sync.Mutex
	last    time.Time
	flagged bool
	stopped bool
	timer   *time.Timer
}

// WatchQuiet starts watching the named agent, writing its lines to out, which
// must be safe to write from another goroutine. Stop it when the agent ends.
func WatchQuiet(name string, out io.Writer) *Quiet {
	q := &Quiet{name: name, after: QuietAfter, out: out, last: time.Now()}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.timer = time.AfterFunc(q.after, q.check)
	return q
}

func (q *Quiet) check() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || q.flagged {
		return
	}
	if left := q.after - time.Since(q.last); left > 0 {
		q.timer.Reset(left)
		return
	}
	q.flagged = true
	fmt.Fprintln(q.out, QuietLine(q.name, q.last))
}

// Write notes that the agent printed something.
func (q *Quiet) Write(p []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.last = time.Now()
	if q.flagged && !q.stopped {
		q.flagged = false
		fmt.Fprintln(q.out, MovingLine(q.name))
		q.timer.Reset(q.after)
	}
	return len(p), nil
}

// Stop ends the watch.
func (q *Quiet) Stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stopped = true
	q.timer.Stop()
}

// LockedWriter lets several goroutines write whole lines to one writer.
type LockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// NewLockedWriter wraps w.
func NewLockedWriter(w io.Writer) *LockedWriter { return &LockedWriter{w: w} }

func (l *LockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
