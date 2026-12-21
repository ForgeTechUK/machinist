//go:build unix

package harness

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fakeProgram(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestParseSeats(t *testing.T) {
	got := ParseSeats(" pi=2, claude=0,agy=x,=3,codex=1")
	if len(got) != 2 || got["pi"] != 2 || got["codex"] != 1 {
		t.Fatalf("seats = %v", got)
	}
}

func TestChooseFallsBackWhenEverySeatIsTakenAndWaitsWhenNothingIsFree(t *testing.T) {
	fakeProgram(t, "claude")
	agent, err := ParseAgent("implement", "---\nharness: pi\nmodel: qwen\nfallback:\n  - harness: claude\n    model: sonnet\n---\nDo it.\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	seats := Seats{"pi": 1}
	first, seat, err := agent.Choose(t.Context(), seats, dir, nil, nil)
	if err != nil || first.Harness != "pi" || first.Model != "qwen" || seat == nil {
		t.Fatalf("first = %+v, seat %v, err %v", first, seat, err)
	}
	second, other, err := agent.Choose(t.Context(), seats, dir, nil, nil)
	if err != nil || second.Harness != "claude" || second.Model != "sonnet" || other != nil {
		t.Fatalf("second = %+v, err %v", second, err)
	}

	// With the fallback limited too, the next one waits until a seat frees.
	seats["claude"] = 1
	held, claudeSeat, _ := agent.Choose(t.Context(), seats, dir, nil, nil)
	if held.Harness != "claude" || claudeSeat == nil {
		t.Fatalf("held = %+v", held)
	}
	seatPoll = 10 * time.Millisecond
	t.Cleanup(func() { seatPoll = 5 * time.Second })
	waited := false
	go func() {
		time.Sleep(50 * time.Millisecond)
		seat.Release()
	}()
	third, thirdSeat, err := agent.Choose(t.Context(), seats, dir, func(Agent) { waited = true }, nil)
	if err != nil || third.Harness != "pi" || !waited {
		t.Fatalf("third = %+v, waited %v, err %v", third, waited, err)
	}
	thirdSeat.Release()
	claudeSeat.Release()

}

func TestAStepThatNamesItsHarnessHasNoFallback(t *testing.T) {
	agent, err := ParseAgent("implement", "---\nharness: pi\nfallback:\n  - harness: claude\n---\nDo it.\n")
	if err != nil {
		t.Fatal(err)
	}
	overridden, _ := agent.Override("codex", "")
	if overridden.Fallbacks != nil {
		t.Fatalf("fallbacks kept: %+v", overridden.Fallbacks)
	}
	if _, err := ParseAgent("x", "---\nharness: pi\nfallback:\n  - harness: nope\n---\nDo it.\n"); err == nil {
		t.Fatal("an unknown fallback harness was accepted")
	}
}

func TestAgentLinesRoundTrip(t *testing.T) {
	line := AgentStartLine(Agent{Name: "implement", Harness: "claude", Model: "claude-sonnet-5-5"})
	got, ok := ParseAgentLine(line)
	if !ok || got.Name != "implement" || got.Harness != "claude" || got.Model != "claude-sonnet-5-5" {
		t.Fatalf("%q -> %+v %v", line, got, ok)
	}
	if got, ok := ParseAgentLine(AgentEndLine); !ok || got.Harness != "" {
		t.Fatalf("done -> %+v %v", got, ok)
	}
	if _, ok := ParseAgentLine("▸ Read file"); ok {
		t.Fatal("an action line read as an agent line")
	}
}

func TestChooseGivesUpOnAFullSeatPoolSoTheStepCanPark(t *testing.T) {
	agent, err := ParseAgent("review", "---\nharness: pi\nmodel: forgestruck-mistral-nano\n---\nReview it.\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	seats := Seats{"pi-mistral": 1}
	_, seat, err := agent.Choose(t.Context(), seats, dir, nil, nil)
	if err != nil || seat == nil {
		t.Fatalf("first seat: %v, %v", seat, err)
	}
	defer seat.Release()
	oldPoll, oldPark := seatPoll, SeatParkAfter
	seatPoll, SeatParkAfter = 5*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { seatPoll, SeatParkAfter = oldPoll, oldPark })
	if _, _, err := agent.Choose(t.Context(), seats, dir, nil, nil); !errors.Is(err, ErrSeatsFull) {
		t.Fatalf("Choose with every seat taken = %v; want ErrSeatsFull", err)
	}
	line := SeatWaitError("review", time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	if until, ok := CreditWaitUntil(line); !ok || !until.Equal(time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("the control plane can't read the seat wait %q", line)
	}
	// A runner's older build put fractions of a second in the time, and the
	// job failed rather than waited (21 Dec: nine jobs in half an hour).
	if _, ok := CreditWaitUntil("machinist: agent red is out of model credit until 2026-12-21T23:45:32.123456789Z"); !ok {
		t.Fatal("a wait whose time has a fraction of a second reads as a failure")
	}
}

func TestMistralHasSeatsOfItsOwnAndWaitersGetThemInOrder(t *testing.T) {
	mistral, err := ParseAgent("review-spec", "---\nharness: pi\nmodel: forgestruck-mistral-nano\n---\nReview it.\n")
	if err != nil {
		t.Fatal(err)
	}
	qwen, _ := ParseAgent("green", "---\nharness: pi\nmodel: forgestruck-default\n---\nBuild it.\n")
	dir := t.TempDir()
	seats := ParseSeats("pi=1,pi-mistral=1")
	_, qwenSeat, err := qwen.Choose(t.Context(), seats, dir, nil, nil)
	if err != nil || qwenSeat == nil {
		t.Fatalf("Qwen's seat: %v, %v", qwenSeat, err)
	}
	defer qwenSeat.Release()
	_, held, err := mistral.Choose(t.Context(), seats, dir, nil, nil)
	if err != nil || held == nil {
		t.Fatalf("Mistral's seat with Qwen's taken: %v, %v; want its own pool", held, err)
	}

	// Two jobs wait for the one Mistral seat; the first to ask gets it.
	oldPoll, oldPark := seatPoll, SeatParkAfter
	seatPoll, SeatParkAfter = 5*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { seatPoll, SeatParkAfter = oldPoll, oldPark })
	t.Setenv("MACHINIST_BRANCH", "machinist/t_first")
	if _, _, err := mistral.Choose(t.Context(), seats, dir, nil, nil); !errors.Is(err, ErrSeatsFull) {
		t.Fatalf("first waiter = %v; want it parked", err)
	}
	t.Setenv("MACHINIST_BRANCH", "machinist/t_second")
	if _, _, err := mistral.Choose(t.Context(), seats, dir, nil, nil); !errors.Is(err, ErrSeatsFull) {
		t.Fatalf("second waiter = %v; want it parked", err)
	}
	held.Release()
	// While the first is still looking, the second lets it go first.
	if queueTurn(dir, "pi-mistral", "machinist_t_second") || !queueTurn(dir, "pi-mistral", "machinist_t_first") {
		t.Fatal("the second waiter goes before the first")
	}
	t.Setenv("MACHINIST_BRANCH", "machinist/t_first")
	_, seat, err := mistral.Choose(t.Context(), seats, dir, nil, nil)
	if err != nil || seat == nil {
		t.Fatalf("the first waiter, back from parking: %v, %v", seat, err)
	}
	seat.Release()
	t.Setenv("MACHINIST_BRANCH", "machinist/t_second")
	_, seat, err = mistral.Choose(t.Context(), seats, dir, nil, nil)
	if err != nil || seat == nil {
		t.Fatalf("the second waiter, once the first has its seat: %v, %v", seat, err)
	}
	seat.Release()
}

// A step that parked, or whose job failed, must not hold a free seat empty:
// on 21 Dec one Claude seat of 15 was in use while 16 jobs failed waiting
// behind tickets nobody was coming back for.
func TestATicketNobodyIsWaitingOnHoldsNoOneBack(t *testing.T) {
	dir := t.TempDir()
	clock := time.Now()
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = time.Now })
	pools := []string{"claude"}
	joinQueues(dir, "gone", pools)
	clock = clock.Add(time.Second)
	joinQueues(dir, "waiting", pools)
	if queueTurn(dir, "claude", "waiting") {
		t.Fatal("the later waiter goes before one still looking")
	}
	clock = clock.Add(queueFresh + time.Second)
	joinQueues(dir, "waiting", pools)
	if !queueTurn(dir, "claude", "waiting") {
		t.Fatal("a ticket nobody is waiting on holds the queue")
	}
	// Back from parking, it still goes ahead of those who asked later.
	clock = clock.Add(SeatRetry - time.Minute)
	joinQueues(dir, "gone", pools)
	joinQueues(dir, "waiting", pools)
	if !queueTurn(dir, "claude", "gone") || queueTurn(dir, "claude", "waiting") {
		t.Fatal("a step back from parking lost its place")
	}
}
