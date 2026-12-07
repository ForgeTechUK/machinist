//go:build unix

package harness

import (
	"sync"
	"testing"
	"time"
)

func frozen(t *testing.T, at time.Time) {
	t.Helper()
	old := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = old })
}

func TestOutOfCreditReadsOnlyLimitMessagesAndTheirResetTime(t *testing.T) {
	at := time.Date(2026, 12, 7, 21, 0, 0, 0, time.Local)
	frozen(t, at)
	cases := []struct {
		harness, text string
		want          time.Time
		out           bool
	}{
		{"claude", "Claude AI usage limit reached|" + "1796691600", time.Unix(1796691600, 0), true},
		{"claude", "You've hit your limit · resets 11pm", time.Date(2026, 12, 7, 23, 0, 0, 0, time.Local), true},
		{"claude", "5-hour limit reached ∙ resets 3am", time.Date(2026, 12, 8, 3, 0, 0, 0, time.Local), true},
		{"claude", "Credit balance is too low", at.Add(defaultOut), true},
		{"agy", `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"retryDelay":"90s"}]}}`, at.Add(90 * time.Second), true},
		{"agy", "Quota exceeded for model gemini-4-neon-high. Try again in 2 hours.", at.Add(2 * time.Hour), true},
		{"claude", "Error: tests failed (exit 1)", time.Time{}, false},
		{"claude", "RESOURCE_EXHAUSTED", time.Time{}, false},
		{"pi", "usage limit reached", time.Time{}, false},
	}
	for _, c := range cases {
		got, out := OutOfCredit(c.harness, c.text)
		if out != c.out || (out && !got.Equal(c.want)) {
			t.Errorf("OutOfCredit(%s, %q) = %v, %v; want %v, %v", c.harness, c.text, got, out, c.want, c.out)
		}
	}
}

func TestAResetTimeFarOffIsCapped(t *testing.T) {
	at := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	frozen(t, at)
	if got, _ := OutOfCredit("agy", "RESOURCE_EXHAUSTED, resets 2027-06-01T00:00:00Z"); !got.Equal(at.Add(maxOut)) {
		t.Fatalf("reset = %v", got)
	}
}

func TestMarkOutIsSeenUntilItsResetThenForgotten(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	frozen(t, at)
	if err := MarkOut(dir, "claude", at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if until, out := OutUntil(dir, "claude"); !out || !until.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("OutUntil = %v, %v", until, out)
	}
	if _, out := OutUntil(dir, "agy"); out {
		t.Fatal("agy was never marked out")
	}
	if got := OutNow(dir); len(got) != 1 {
		t.Fatalf("OutNow = %v", got)
	}
	frozen(t, at.Add(3*time.Hour))
	if _, out := OutUntil(dir, "claude"); out {
		t.Fatal("claude came back at its reset")
	}
	if err := MarkOut(dir, "../escape", at); err != nil || len(OutNow(dir)) != 0 {
		t.Fatal("a harness name that is not a plain word is never written")
	}
}

func TestChooseSkipsAHarnessThatIsOutAndHoldsWhenAllAre(t *testing.T) {
	fakeProgram(t, "agy")
	agent, err := ParseAgent("review", "---\nharness: claude\nmodel: opus\nfallback:\n  - harness: agy\n    model: gemini-4-neon-high\n---\nReview it.\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	at := time.Now()
	if err := MarkOut(dir, "claude", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	chosen, seat, err := agent.Choose(t.Context(), Seats{}, dir, nil, nil)
	seat.Release()
	if err != nil || chosen.Harness != "agy" || chosen.Model != "gemini-4-neon-high" {
		t.Fatalf("chose %+v, %v; want agy while claude is out", chosen, err)
	}

	if err := MarkOut(dir, "agy", at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	oldPoll := seatPoll
	seatPoll = 10 * time.Millisecond
	t.Cleanup(func() { seatPoll = oldPoll })
	var mu sync.Mutex
	var heldUntil time.Time
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = MarkOut(dir, "claude", at.Add(-time.Minute)) // claude's credit is back
	}()
	chosen, seat, err = agent.Choose(t.Context(), Seats{}, dir, nil, func(until time.Time) {
		mu.Lock()
		heldUntil = until
		mu.Unlock()
	})
	seat.Release()
	mu.Lock()
	defer mu.Unlock()
	if err != nil || chosen.Harness != "claude" {
		t.Fatalf("chose %+v, %v; want claude once it was back", chosen, err)
	}
	if !heldUntil.Equal(at.Add(time.Hour).Truncate(time.Second)) {
		t.Fatalf("held until %v; want claude's reset, the soonest", heldUntil)
	}
}
