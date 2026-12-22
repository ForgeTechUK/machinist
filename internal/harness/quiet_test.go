package harness

import (
	"bytes"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAQuietAgentIsFlaggedOnceAndClearedWhenItPrintsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		lines := NewLockedWriter(&out)
		printed := func() string {
			synctest.Wait()
			lines.mu.Lock()
			defer lines.mu.Unlock()
			return out.String()
		}
		start := time.Now()
		q := WatchQuiet("revise", lines)
		time.Sleep(2 * time.Hour)
		_, _ = q.Write([]byte("working"))
		time.Sleep(2 * time.Hour)
		if printed() != "" {
			t.Fatalf("flagged two hours after it last printed:\n%s", printed())
		}
		time.Sleep(5 * time.Hour)
		if want := QuietLine("revise", start.Add(2*time.Hour)) + "\n"; printed() != want {
			t.Fatalf("got %q, want %q once", printed(), want)
		}
		_, _ = q.Write([]byte("more"))
		time.Sleep(4 * time.Hour)
		got := strings.Split(strings.TrimSpace(printed()), "\n")
		if len(got) != 3 || got[1] != MovingLine("revise") || got[2] != QuietLine("revise", start.Add(9*time.Hour)) {
			t.Fatalf("lines = %q", got)
		}
		q.Stop()
		_, _ = q.Write([]byte("last words"))
		time.Sleep(4 * time.Hour)
		if n := strings.Count(printed(), "\n"); n != 3 {
			t.Fatalf("a stopped watch wrote more:\n%s", printed())
		}
	})
}

func TestQuietLinesReadBackAndStartNoAgent(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	if since, ok := ParseQuietLine(QuietLine("revise", at)); !ok || !since.Equal(at) {
		t.Fatalf("quiet line read as %v, %v", since, ok)
	}
	if since, ok := ParseQuietLine(MovingLine("revise")); !ok || !since.IsZero() {
		t.Fatalf("moving line read as %v, %v", since, ok)
	}
	for _, line := range []string{QuietLine("revise", at), MovingLine("revise")} {
		if _, ok := ParseAgentLine(line); ok {
			t.Fatalf("%q reads as an agent starting or ending", line)
		}
	}
	for _, line := range []string{AgentEndLine, AgentStartLine(Agent{Name: "revise", Harness: "pi"}), "revise: still running", ""} {
		if _, ok := ParseQuietLine(line); ok {
			t.Fatalf("%q reads as a quiet line", line)
		}
	}
}
