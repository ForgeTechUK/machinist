//go:build unix

package harness

import (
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
