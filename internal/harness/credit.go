package harness

import (
	"fmt"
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

// maxOut is further off than any limit resets (the longest is weekly): a time
// past it isn't a reset time, so it is not read as one.
const maxOut = 8 * 24 * time.Hour

// recheckAfter is how long a mark is believed. Credit can come back before
// the reset (a bought top-up, a changed plan), and a message can be misread,
// so after this a step tries the harness again, and marks it out afresh if
// it is.
const recheckAfter = 3 * time.Hour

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
		// Claude Code's weekly and session limits: "Hit the seven-day rate
		// limit, resets at 2026-12-12 18:00 UTC" and "You've hit your weekly
		// limit · resets Dec 12, 6pm (UTC)".
		regexp.MustCompile(`(?i)\bhit (the|your) (seven-day|7-day|weekly|five-hour|5-hour|session|opus|sonnet|usage)( rate)? limit`),
	},
	"agy": {
		regexp.MustCompile(`RESOURCE_EXHAUSTED`),
		regexp.MustCompile(`(?i)quota (has been )?(exceeded|exhausted)`),
		regexp.MustCompile(`(?i)(you've|you have) (hit|reached) your (usage |model )?(limit|quota)`),
		regexp.MustCompile(`(?i)individual quota reached`),
	},
}

var (
	resetEpoch   = regexp.MustCompile(`\|(\d{10})\b`)
	resetRFC3339 = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)
	// "resets at 2026-12-12 18:00 UTC"
	resetDateTime = regexp.MustCompile(`(?i)resets?(?: at)?\s+(\d{4}-\d{2}-\d{2})[ T](\d{1,2}):(\d{2})(?::\d{2})?\s*(\(?UTC\)?|Z)?`)
	// "resets Dec 12, 6pm (UTC)" or "resets Dec 12 at 18:00"
	resetMonthDay = regexp.MustCompile(`(?i)resets?(?: at| on)?\s+(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2}),?\s+(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\s*(\(?UTC\)?)?`)
	// "Resets in 47h46m21s", "retryDelay":"90s", "Try again in 2 hours"
	resetIn  = regexp.MustCompile(`(?i)(?:retry(?:Delay)?|try again|resets?)\W{0,4}(?:in|after)?\W{0,3}((?:\d+(?:\.\d+)?\s*(?:hours?|h|minutes?|min|m|seconds?|sec|s)\s*){1,3})`)
	duration = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(hours?|h|minutes?|min|m|seconds?|sec|s)`)
	// "resets 11pm", "resets at 3am", "resets 23:00": a clock time, never
	// the start of a date.
	resetClock    = regexp.MustCompile(`(?i)resets?(?: at)?\s+(\d{1,2})(?::(\d{2})|\s*(am|pm))(?:\s*(\(?UTC\)?))?\b`)
	resetWord     = regexp.MustCompile(`(?i)reset|retry|try again`)
	harnessMarker = regexp.MustCompile(`^[a-z0-9_-]+$`)
)

var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

// OutOfCredit reports whether text, what a harness printed, says it is out of
// credit, and until when.
func OutOfCredit(harnessName, text string) (time.Time, bool) {
	if !saysOut(harnessName, text) {
		return time.Time{}, false
	}
	return resetTime(limitLines(harnessName, text)), true
}

// limitLines are the lines of text that can name the reset: those that say
// the harness is out of credit, and those just after one that speak of a
// reset or a retry, as agy's error spread over several lines does. A step's
// other output is left out, since it may hold any date (a test's, or a
// certificate's).
func limitLines(harnessName, text string) string {
	const near = 20
	var kept []string
	last := -near - 1
	for i, line := range strings.Split(text, "\n") {
		switch {
		case saysOut(harnessName, line):
			last = i
		case i-last > near || !resetWord.MatchString(line):
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) == 0 {
		return text // a message broken across lines
	}
	return strings.Join(kept, "\n")
}

func saysOut(harnessName, text string) bool {
	for _, pattern := range creditPatterns[harnessName] {
		if pattern.MatchString(text) {
			return true
		}
	}
	return false
}

// resetTime reads when the limit resets from the message: the latest of the
// reset times it names, since a message can carry a short retry hint beside
// the real reset (agy's "Resets in 47h46m" beside a retry delay), or log
// timestamps from before it. With none between now and maxOut it gives
// defaultOut from now.
func resetTime(text string) time.Time {
	at := now()
	var until time.Time
	consider := func(t time.Time) {
		if t.After(at) && t.After(until) && t.Sub(at) <= maxOut {
			until = t
		}
	}
	zone := func(utc string) *time.Location {
		if utc != "" {
			return time.UTC
		}
		return at.Location()
	}
	for _, m := range resetEpoch.FindAllStringSubmatch(text, -1) {
		if seconds, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			consider(time.Unix(seconds, 0))
		}
	}
	for _, m := range resetRFC3339.FindAllStringSubmatch(text, -1) {
		if t, err := time.Parse(time.RFC3339, m[1]); err == nil {
			consider(t)
		}
	}
	for _, m := range resetDateTime.FindAllStringSubmatch(text, -1) {
		day, err := time.ParseInLocation("2006-01-02", m[1], zone(m[4]))
		hour, _ := strconv.Atoi(m[2])
		minute, _ := strconv.Atoi(m[3])
		if err == nil && hour < 24 && minute < 60 {
			consider(day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute))
		}
	}
	for _, m := range resetMonthDay.FindAllStringSubmatch(text, -1) {
		day, _ := strconv.Atoi(m[2])
		hour, ok := clockHour(m[3], m[5])
		minute, _ := strconv.Atoi(m[4])
		if !ok || minute >= 60 || day < 1 || day > 31 {
			continue
		}
		loc := zone(m[6])
		t := time.Date(at.In(loc).Year(), months[strings.ToLower(m[1][:3])], day, hour, minute, 0, 0, loc)
		if t.Before(at.Add(-24 * time.Hour)) {
			t = t.AddDate(1, 0, 0)
		}
		consider(t)
	}
	for _, m := range resetIn.FindAllStringSubmatch(text, -1) {
		var total time.Duration
		for _, part := range duration.FindAllStringSubmatch(m[1], -1) {
			amount, _ := strconv.ParseFloat(part[1], 64)
			unit := time.Second
			switch strings.ToLower(part[2])[0] {
			case 'm':
				unit = time.Minute
			case 'h':
				unit = time.Hour
			}
			total += time.Duration(amount * float64(unit))
		}
		consider(at.Add(total))
	}
	for _, m := range resetClock.FindAllStringSubmatch(text, -1) {
		hour, ok := clockHour(m[1], m[3])
		minute, _ := strconv.Atoi(m[2])
		if !ok || minute >= 60 {
			continue
		}
		loc := zone(m[4])
		local := at.In(loc)
		t := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
		if !t.After(at) {
			t = t.Add(24 * time.Hour)
		}
		consider(t)
	}
	if until.IsZero() {
		return at.Add(defaultOut)
	}
	return until
}

// clockHour reads an hour with an optional am or pm.
func clockHour(hourText, ampm string) (int, bool) {
	hour, err := strconv.Atoi(hourText)
	if err != nil {
		return 0, false
	}
	switch strings.ToLower(ampm) {
	case "pm":
		if hour < 1 || hour > 12 {
			return 0, false
		}
		if hour < 12 {
			hour += 12
		}
	case "am":
		if hour < 1 || hour > 12 {
			return 0, false
		}
		if hour == 12 {
			hour = 0
		}
	}
	return hour, hour < 24
}

// ParkAfter is how long a step waits in place for credit to come back. A
// longer wait parks the job instead: the step ends with CreditWaitError and
// the control plane resumes the job from that step once credit is back, so a
// runner slot isn't held for hours.
const ParkAfter = 10 * time.Minute

// CreditExitCode is the exit code of a step that parked for credit
// (EX_TEMPFAIL).
const CreditExitCode = 75

// creditWait is the phrase a parked step's error carries, followed by an
// RFC 3339 time. The control plane reads it with CreditWaitUntil. The time may
// have a fraction of a second: a script that ran the agent writes the line
// again from the agent's result file.
const creditWait = "out of model credit until "

var creditWaitLine = regexp.MustCompile(regexp.QuoteMeta(creditWait) + `(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z)`)

// SeatWaitError is the error of a step that parked because every seat its
// agent may take stayed in use (ErrSeatsFull). It carries the credit-wait
// phrase, so the control plane parks and resumes the job the same way.
func SeatWaitError(agent string, until time.Time) string {
	return fmt.Sprintf("agent %s is %s%s (every seat it may take is in use)", agent, creditWait, until.UTC().Format(time.RFC3339))
}

// CreditWaitError is the error of a step that parked because every harness
// its agent may run on is out of credit until Until. why is OutWhy's.
func CreditWaitError(agent string, until time.Time, why string) string {
	line := fmt.Sprintf("agent %s is %s%s", agent, creditWait, until.UTC().Format(time.RFC3339))
	if why != "" {
		line += " (" + why + ")"
	}
	return line
}

// CreditWaitUntil reads a parked step's error: when it may resume.
func CreditWaitUntil(stepError string) (time.Time, bool) {
	return waitUntil(creditWaitLine, stepError)
}

// testsWaitLine is what a step prints to park its job while tests it started
// elsewhere, such as in CI, still run, with the time it looks again.
var testsWaitLine = regexp.MustCompile(`machinist: waiting for tests until (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z)`)

// TestsWaitUntil reads the error of a step that parked for tests: when it
// looks again.
func TestsWaitUntil(stepError string) (time.Time, bool) {
	return waitUntil(testsWaitLine, stepError)
}

func waitUntil(line *regexp.Regexp, stepError string) (time.Time, bool) {
	m := line.FindStringSubmatch(stepError)
	if m == nil {
		return time.Time{}, false
	}
	until, err := time.Parse(time.RFC3339, m[1])
	return until, err == nil
}

func creditDir(dir string) string {
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "machinist-seats")
	}
	return filepath.Join(dir, "out")
}

// CreditPool is the pool the agent draws on: the name MarkOut and OutUntil
// keep its credit under, and SeatsEnv limits its seats by. Antigravity gives
// Claude models an allowance apart from Gemini's, so Claude through agy is
// "agy-claude", and Gemini running out leaves it free. Mistral through pi
// runs on its own server slots, apart from Qwen's, so it is "pi-mistral".
// Every other harness has one pool.
func (a Agent) CreditPool() string {
	model := strings.ToLower(a.Model)
	switch {
	case a.Harness == "agy" && strings.Contains(model, "claude"):
		return "agy-claude"
	case a.Harness == "pi" && strings.Contains(model, "mistral"):
		return "pi-mistral"
	}
	return a.Harness
}

// MarkOut records that the credit pool (Agent.CreditPool) is out of credit
// until then, for every step on the machine: the file holds that time and
// when the mark was made.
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
	_, writeErr := temp.WriteString(until.UTC().Format(time.RFC3339) + "\n" + now().UTC().Format(time.RFC3339) + "\n")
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

// OutUntil reports when a step may try the credit pool again, if it is out
// now: when its credit comes back, or recheckAfter the mark was made if that
// is sooner.
//
// A pool whose harness a person switched off (SetOff) is out too. It is always
// recheckAfter away, the furthest a mark reads, so a step that waits for it
// and for a pool's credit tries again when the credit is back.
func OutUntil(dir, harnessName string) (time.Time, bool) {
	if !harnessMarker.MatchString(harnessName) {
		return time.Time{}, false
	}
	if name, _, _ := strings.Cut(harnessName, "-"); isOff(dir, name) {
		return now().Add(recheckAfter), true
	}
	body, err := os.ReadFile(filepath.Join(creditDir(dir), harnessName))
	if err != nil {
		return time.Time{}, false
	}
	resetText, markedText, _ := strings.Cut(strings.TrimSpace(string(body)), "\n")
	until, err := time.Parse(time.RFC3339, resetText)
	if err != nil {
		return time.Time{}, false
	}
	if marked, err := time.Parse(time.RFC3339, markedText); err == nil {
		if recheck := marked.Add(recheckAfter); recheck.Before(until) {
			until = recheck
		}
	}
	return until, until.After(now())
}

// OutNow lists every harness that is out of credit now, with when a step may
// try it again. One that is switched off is not listed: see Off.
func OutNow(dir string) map[string]time.Time {
	entries, err := os.ReadDir(creditDir(dir))
	if err != nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, entry := range entries {
		if name, _, _ := strings.Cut(entry.Name(), "-"); isOff(dir, name) {
			continue
		}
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
