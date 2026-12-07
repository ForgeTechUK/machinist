package harness

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A harness whose subscription or quota has run out fails every step until
// it resets. The agent command spots that in what the harness printed, marks
// the harness out until the reset in a file beside the seat locks, and runs
// the step on the agent's next choice. Every step and runner on the machine
// reads the same marks, so they skip the harness until it resets.

// defaultOut is how long a harness stays out when its message gives no reset
// time.
const defaultOut = time.Hour

// maxOut caps a reset time read from a message, so a misread never takes a
// harness out for days.
const maxOut = 8 * 24 * time.Hour

// now is the clock, replaced in tests.
var now = time.Now

// creditPatterns are the messages that mean a harness is out of credit, not
// that the step failed. Only these move a step to the next choice; any other
// failure still fails the step.
var creditPatterns = map[string][]*regexp.Regexp{
	"claude": {
		regexp.MustCompile(`(?i)usage limit reached`),
		regexp.MustCompile(`(?i)\b(5-hour|five-hour|weekly|session|opus|sonnet) limit reached`),
		regexp.MustCompile(`(?i)you've (hit|reached) your (usage )?limit`),
		regexp.MustCompile(`(?i)out of (extra )?usage`),
		regexp.MustCompile(`(?i)credit balance is too low`),
	},
	"agy": {
		regexp.MustCompile(`RESOURCE_EXHAUSTED`),
		regexp.MustCompile(`(?i)quota (has been )?(exceeded|exhausted)`),
		regexp.MustCompile(`(?i)(you've|you have) (hit|reached) your (usage |model )?(limit|quota)`),
	},
}

var (
	resetEpoch    = regexp.MustCompile(`\|(\d{10})\b`)
	resetIn       = regexp.MustCompile(`(?i)(?:retry(?:Delay)?|try again|resets?)\D{0,12}?(\d+(?:\.\d+)?)\s*(s|sec|seconds|m|min|minutes|h|hours?)\b`)
	resetClock    = regexp.MustCompile(`(?i)resets?(?: at)?\s+(\d{1,2})(?::(\d{2}))?\s*(am|pm)?`)
	resetRFC3339  = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)
	harnessMarker = regexp.MustCompile(`^[a-z0-9_-]+$`)
)

// OutOfCredit reports whether text, what a harness printed, says it is out of
// credit, and until when.
func OutOfCredit(harnessName, text string) (time.Time, bool) {
	matched := false
	for _, pattern := range creditPatterns[harnessName] {
		if pattern.MatchString(text) {
			matched = true
			break
		}
	}
	if !matched {
		return time.Time{}, false
	}
	return resetTime(text), true
}

// resetTime reads when the limit resets from the message, or gives
// defaultOut from now.
func resetTime(text string) time.Time {
	at := now()
	until := time.Time{}
	if m := resetEpoch.FindStringSubmatch(text); m != nil {
		if seconds, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			until = time.Unix(seconds, 0)
		}
	} else if m := resetRFC3339.FindStringSubmatch(text); m != nil {
		until, _ = time.Parse(time.RFC3339, m[1])
	} else if m := resetIn.FindStringSubmatch(text); m != nil {
		amount, _ := strconv.ParseFloat(m[1], 64)
		unit := time.Second
		switch strings.ToLower(m[2])[0] {
		case 'm':
			unit = time.Minute
		case 'h':
			unit = time.Hour
		}
		until = at.Add(time.Duration(amount * float64(unit)))
	} else if m := resetClock.FindStringSubmatch(text); m != nil {
		hour, _ := strconv.Atoi(m[1])
		minute, _ := strconv.Atoi(m[2])
		switch strings.ToLower(m[3]) {
		case "pm":
			if hour < 12 {
				hour += 12
			}
		case "am":
			if hour == 12 {
				hour = 0
			}
		}
		if hour < 24 && minute < 60 {
			until = time.Date(at.Year(), at.Month(), at.Day(), hour, minute, 0, 0, at.Location())
			if !until.After(at) {
				until = until.Add(24 * time.Hour)
			}
		}
	}
	if !until.After(at) {
		return at.Add(defaultOut)
	}
	if until.Sub(at) > maxOut {
		return at.Add(maxOut)
	}
	return until
}

func creditDir(dir string) string {
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "machinist-seats")
	}
	return filepath.Join(dir, "out")
}

// MarkOut records that the harness is out of credit until then, for every
// step on the machine.
func MarkOut(dir, harnessName string, until time.Time) error {
	if !harnessMarker.MatchString(harnessName) {
		return nil
	}
	out := creditDir(dir)
	if err := os.MkdirAll(out, 0o777); err != nil {
		return err
	}
	temp, err := os.CreateTemp(out, "."+harnessName+".*")
	if err != nil {
		return err
	}
	_, writeErr := temp.WriteString(until.UTC().Format(time.RFC3339) + "\n")
	closeErr := temp.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(temp.Name())
		if writeErr != nil {
			return writeErr
		}
		return closeErr
	}
	_ = os.Chmod(temp.Name(), 0o666)
	return os.Rename(temp.Name(), filepath.Join(out, harnessName))
}

// OutUntil reports when the harness's credit comes back, if it is out now.
func OutUntil(dir, harnessName string) (time.Time, bool) {
	if !harnessMarker.MatchString(harnessName) {
		return time.Time{}, false
	}
	body, err := os.ReadFile(filepath.Join(creditDir(dir), harnessName))
	if err != nil {
		return time.Time{}, false
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSpace(string(body)))
	if err != nil || !until.After(now()) {
		return time.Time{}, false
	}
	return until, true
}

// OutNow lists every harness that is out of credit now, with when it comes
// back.
func OutNow(dir string) map[string]time.Time {
	entries, err := os.ReadDir(creditDir(dir))
	if err != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, entry := range entries {
		if until, ok := OutUntil(dir, entry.Name()); ok {
			out[entry.Name()] = until
		}
	}
	return out
}

// OutLine says which harnesses are out, soonest back first:
// "claude until 23:00, agy until 04:00".
func OutLine(out map[string]time.Time) string {
	names := make([]string, 0, len(out))
	for name := range out {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return out[names[i]].Before(out[names[j]]) })
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+" until "+out[name].Local().Format("15:04"))
	}
	return strings.Join(parts, ", ")
}
