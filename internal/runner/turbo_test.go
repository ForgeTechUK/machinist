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
