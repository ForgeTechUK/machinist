package harness

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestTurboRunsSonnetInThePlaceOfPi(t *testing.T) {
	pi, sonnet, neon := Choice{"pi", "nano"}, Choice{"claude", "sonnet"}, Choice{"agy", "gemini-4-neon-medium"}
	agent := func(first Choice, rest ...Choice) Agent {
		return Agent{Name: "green", Harness: first.Harness, Model: first.Model, Fallbacks: rest}
	}
	dir := t.TempDir()
	for name, tc := range map[string]struct{ in, want Agent }{
		"first choice":  {agent(pi, neon), agent(sonnet, neon)},
		"fallback":      {agent(neon, pi), agent(neon, sonnet)},
		"no pi at all":  {agent(neon, Choice{"claude", "opus"}), agent(neon, Choice{"claude", "opus"})},
		"nothing after": {agent(pi), agent(sonnet)},
	} {
		got := tc.in.Turbo(dir)
		if got.Harness != tc.want.Harness || got.Model != tc.want.Model || len(got.Fallbacks) != len(tc.want.Fallbacks) ||
			(len(got.Fallbacks) > 0 && !reflect.DeepEqual(got.Fallbacks, tc.want.Fallbacks)) {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
	custom := agent(pi)
	custom.Program = "/opt/pi"
	if got := custom.Turbo(dir); got.Program != "" {
		t.Errorf("Sonnet would run through pi's program %q", got.Program)
	}
}

func TestTurboKeepsPiWhileClaudeIsOutOfCredit(t *testing.T) {
	dir := t.TempDir()
	if err := MarkOut(dir, "claude", time.Now().Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, program := range []string{"claude", "pi"} {
		if err := os.WriteFile(filepath.Join(bin, program), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	if got := (Agent{Name: "green", Harness: "pi", Model: "nano"}).Turbo(dir); got.Harness != "pi" {
		t.Fatalf("runs on %s with claude out of credit, want pi", got.Harness)
	}
}
