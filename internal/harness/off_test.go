package harness

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestASwitchedOffHarnessReadsAsOutOfCredit(t *testing.T) {
	bin := t.TempDir()
	for _, program := range []string{"claude", "agy"} {
		if err := os.WriteFile(filepath.Join(bin, program), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	dir := t.TempDir()
	reviewer := Agent{Name: "review-tests", Harness: "agy", Model: "gemini-4-carbon-high", Fallbacks: []Choice{{"agy", "claude-opus-5-5-high"}, {"claude", "opus"}}}
	runsOn := func() string {
		t.Helper()
		chosen, seat, err := reviewer.Choose(t.Context(), nil, dir, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		seat.Release()
		return chosen.Harness + " " + chosen.Model
	}
	switchOff := func(off bool) {
		t.Helper()
		// Twice, as each heartbeat says it again.
		for range 2 {
			if err := SetOff(dir, Antigravity, off); err != nil {
				t.Fatal(err)
			}
		}
	}

	switchOff(true)
	if got := runsOn(); got != "claude opus" {
		t.Errorf("runs on %s with agy off, want claude: both of agy's pools are off", got)
	}
	if got := OutWhy(dir); got != "agy switched off" {
		t.Errorf("OutWhy = %q", got)
	}
	if out := OutNow(dir); len(out) != 0 {
		t.Errorf("OutNow = %v; agy has credit", out)
	}

	// With Claude out too, the step waits for Claude's credit.
	back := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := MarkOut(dir, "claude", back); err != nil {
		t.Fatal(err)
	}
	if got, out := reviewer.CreditBack(dir); !out || !got.Equal(back) || reviewer.CreditBackPool(dir) != "claude" {
		t.Errorf("credit back at %v, %v, want claude's %v", got, out, back)
	}

	// A real mark outlives the switch.
	if err := MarkOut(dir, "agy", back); err != nil {
		t.Fatal(err)
	}
	switchOff(false)
	if got := runsOn(); got != "agy claude-opus-5-5-high" {
		t.Errorf("runs on %s with agy on again and Gemini's credit out", got)
	}
}
