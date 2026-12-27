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

// The messages that failed nine factory jobs on 10 Dec instead of moving
// them on: Claude's weekly limit, and agy's quota with a 47-hour reset that
// was read as an hour.
func TestOutOfCreditReadsTheWeeklyLimitAndTheRealReset(t *testing.T) {
	at := time.Date(2026, 12, 10, 18, 58, 0, 0, time.UTC)
	frozen(t, at)
	reset := time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)
	for _, text := range []string{
		"Near the seven-day rate limit (99% used)\nHit the seven-day rate limit, resets at 2026-12-12 18:00 UTC\nYou've hit your weekly limit · resets Dec 12, 6pm (UTC)\nStopped (success) after 4 turns in 11s, $0.14",
		"Hit the seven-day rate limit, resets at 2026-12-12 18:00 UTC",
		"You've hit your weekly limit · resets Dec 12, 6pm (UTC)",
	} {
		got, out := OutOfCredit("claude", text)
		if !out || !got.Equal(reset) {
			t.Errorf("OutOfCredit(claude, %q) = %v, %v; want %v", text, got, out, reset)
		}
	}
	if _, out := OutOfCredit("claude", "Near the seven-day rate limit (99% used)"); out {
		t.Error("a warning near the limit is not out of credit")
	}

	agy := "2026-12-10T22:06:01Z error: Individual quota reached for gemini-4-neon-xhigh. Resets in 47h46m21s.\n" +
		`AGY_ERROR: RESOURCE_EXHAUSTED (code 429) {"retryDelay":"3600s"} retryable: true`
	at = time.Date(2026, 12, 10, 22, 6, 30, 0, time.UTC)
	frozen(t, at)
	got, out := OutOfCredit("agy", agy)
	if want := at.Add(47*time.Hour + 46*time.Minute + 21*time.Second); !out || !got.Equal(want) {
		t.Fatalf("agy = %v, %v; want %v", got, out, want)
	}
}

func TestATimeNoLimitCouldResetAtIsNotReadAsAReset(t *testing.T) {
	at := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	frozen(t, at)
	if got, _ := OutOfCredit("agy", "RESOURCE_EXHAUSTED, resets 2027-06-01T00:00:00Z"); !got.Equal(at.Add(defaultOut)) {
		t.Fatalf("reset = %v", got)
	}
}

// On 23 Dec claude was marked out for eight days: the step's own output held
// a later date than the limit's reset.
func TestTheResetIsReadFromTheLimitsOwnLines(t *testing.T) {
	at := time.Date(2026, 12, 23, 4, 48, 51, 0, time.UTC)
	frozen(t, at)
	work := "the Change is planned for 2026-12-28T09:00:00Z, its certificate until 2036-01-01T00:00:00Z\n"
	got, out := OutOfCredit("claude", work+"Hit the seven-day rate limit, resets at 2026-12-26 18:00 UTC\n"+work)
	if want := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC); !out || !got.Equal(want) {
		t.Errorf("claude = %v, %v; want %v", got, out, want)
	}
	got, out = OutOfCredit("agy", work+"{\n \"status\": \"RESOURCE_EXHAUSTED\",\n \"details\": [\n  {\"retryDelay\": \"5400s\"}\n ]\n}\n"+work)
	if want := at.Add(90 * time.Minute); !out || !got.Equal(want) {
		t.Errorf("agy = %v, %v; want %v", got, out, want)
	}
}

func TestAMarkIsTriedAgainBeforeALongReset(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 23, 4, 48, 0, 0, time.UTC)
	frozen(t, at)
	if err := MarkOut(dir, "claude", at.Add(3*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if until, out := OutUntil(dir, "claude"); !out || !until.Equal(at.Add(recheckAfter)) {
		t.Fatalf("OutUntil = %v, %v; want the recheck", until, out)
	}
	frozen(t, at.Add(recheckAfter))
	if _, out := OutUntil(dir, "claude"); out {
		t.Fatal("a step may try claude again")
	}
	if err := MarkOut(dir, "claude", at.Add(3*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if until, out := OutUntil(dir, "claude"); !out || !until.Equal(at.Add(2*recheckAfter)) {
		t.Fatalf("OutUntil = %v, %v; want the next recheck", until, out)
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

func TestClaudeThroughAgyKeepsItsOwnAllowanceWhenGeminiIsOut(t *testing.T) {
	fakeProgram(t, "agy")
	agent, err := ParseAgent("red-spec", "---\nharness: agy\nmodel: gemini-4-neon-high\nfallback:\n  - harness: agy\n    model: claude-opus-5-5-high\n---\nJudge it.\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	at := time.Now()
	if got := agent.CreditPool(); got != "agy" {
		t.Fatalf("Gemini through agy draws on %q; want agy", got)
	}
	if err := MarkOut(dir, agent.CreditPool(), at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	chosen, seat, err := agent.Choose(t.Context(), Seats{}, dir, nil, nil)
	seat.Release()
	if err != nil || chosen.Model != "claude-opus-5-5-high" || chosen.CreditPool() != "agy-claude" {
		t.Fatalf("chose %+v, %v; want Claude through agy on its own allowance", chosen, err)
	}
	if back, out := agent.CreditBack(dir); out {
		t.Fatalf("CreditBack = %v; Claude through agy still has credit", back)
	}
}

// A park waits on the pool of the choice that comes back first.
func TestCreditBackPoolIsTheChoiceThatComesBackFirst(t *testing.T) {
	fakeProgram(t, "agy")
	agent, err := ParseAgent("red-spec", "---\nharness: agy\nmodel: gemini-4-neon-high\nfallback:\n  - harness: agy\n    model: claude-opus-5-5-high\n---\nJudge it.\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := MarkOut(dir, "agy", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if pool := agent.CreditBackPool(dir); pool != "" {
		t.Fatalf("pool = %q while a choice has credit", pool)
	}
	if err := MarkOut(dir, "agy-claude", time.Now().Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if pool := agent.CreditBackPool(dir); pool != "agy-claude" {
		t.Fatalf("pool = %q, want agy-claude", pool)
	}
}
