package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Turbo mode takes effect at the next step to start: a step keeps what it
// started with, whatever is switched while it runs.
func TestAStepReadsTurboModeAsItStarts(t *testing.T) {
	data := t.TempDir()
	seen := filepath.Join(t.TempDir(), "seen")
	say := `printf '%s\n' "${MACHINIST_TURBO:-off}" >> "` + seen + `"`
	request := stepsRequest(
		Step{Name: "one", Run: say},
		Step{Name: "two", Run: say},
		Step{Name: "three", Run: say + `; printf 'Done.\n' > "$MACHINIST_DIR/result.md"`},
	)
	answers := []bool{false, true, false}
	request.TurboNow = func() bool {
		on := answers[0]
		answers = answers[1:]
		return on
	}
	if got := RunSteps(t.Context(), request, prepare(t, request), data); got.State != StateSucceeded {
		t.Fatalf("run = %+v", got)
	}
	body, err := os.ReadFile(seen)
	if err != nil || strings.Join(strings.Fields(string(body)), " ") != "off 1 off" {
		t.Fatalf("steps saw %q, err = %v; want off, 1, off", body, err)
	}
}

// A dispatch that starts while drain PR queue mode is on knows it, whatever the
// runner's own environment says.
func TestAStepKnowsDrainPRQueueModeIsOn(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Setenv(DrainEnv, "0")
		seen := filepath.Join(t.TempDir(), "seen")
		request := stepsRequest(Step{Name: "one", Run: `printf '%s' "${MACHINIST_DRAIN:-off}" > "` + seen + `"; printf 'Done.\n' > "$MACHINIST_DIR/result.md"`})
		request.Drain = on
		if got := RunSteps(t.Context(), request, prepare(t, request), t.TempDir()); got.State != StateSucceeded {
			t.Fatalf("run = %+v", got)
		}
		want := map[bool]string{true: "1", false: "off"}[on]
		if body, err := os.ReadFile(seen); err != nil || string(body) != want {
			t.Fatalf("the step saw %q, err = %v; want %q", body, err, want)
		}
	}
}
