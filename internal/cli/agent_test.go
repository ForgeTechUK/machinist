package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

func TestAgentBuildsItsTurnFromTheControlDirectory(t *testing.T) {
	control := t.TempDir()
	writeControl := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(control, path)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(control, path), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeControl("agents/review.md", "---\nharness: codex\n---\nReview the branch.\n")
	writeControl("prompts/rules.md", "Run headless.\n")
	writeControl("prompt.md", "Fix the toast.")
	t.Setenv("MACHINIST_REPO", "owner/repo")
	t.Setenv("MACHINIST_BRANCH", "machinist/7")
	t.Setenv("MACHINIST_HARNESS", "")
	t.Setenv("MACHINIST_MODEL", "")

	system, task, agent, err := agentTurn(control, "review")
	if err != nil {
		t.Fatal(err)
	}
	if agent.Harness != "codex" || task != "Fix the toast." {
		t.Fatalf("agent = %+v, task = %q", agent, task)
	}
	want := "You are working in a clone of owner/repo on branch machinist/7.\nThe control directory is " + control + ". Files named below without a path are there.\n\nRun headless.\n\nReview the branch."
	if system != want {
		t.Fatalf("system =\n%s\nwant\n%s", system, want)
	}
	if _, _, _, err := agentTurn(control, "missing"); err == nil || !strings.Contains(err.Error(), "agent missing is not in the factory's agents/") {
		t.Fatalf("missing agent error = %v", err)
	}
}

func TestAgentNeedsAStep(t *testing.T) {
	t.Setenv("MACHINIST_DIR", "")
	var stdout, stderr bytes.Buffer
	if code := Execute(t.Context(), []string{"agent", "implement"}, strings.NewReader(""), &stdout, &stderr, "test"); code == 0 || !strings.Contains(stderr.String(), "runs inside a step") {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
}

func TestAgentRespectsHarnessAndModelEnvOverrides(t *testing.T) {
	control := t.TempDir()
	for path, body := range map[string]string{
		"agents/review.md": "---\nharness: claude\nmodel: sonnet\ncommand: /opt/claude\n---\nReview the branch.\n",
		"prompt.md":        "Fix the toast.",
	} {
		full := filepath.Join(control, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("MACHINIST_HARNESS", "agy")
	t.Setenv("MACHINIST_MODEL", "gemini-4-neon-high")
	_, _, agent, err := agentTurn(control, "review")
	if err != nil {
		t.Fatal(err)
	}
	if agent.Harness != "agy" || agent.Model != "gemini-4-neon-high" || agent.Program != "" {
		t.Fatalf("agent = %+v", agent)
	}

	// Harness override without model clears the agent file's model and custom program.
	t.Setenv("MACHINIST_HARNESS", "codex")
	t.Setenv("MACHINIST_MODEL", "")
	_, _, agent, err = agentTurn(control, "review")
	if err != nil {
		t.Fatal(err)
	}
	if agent.Harness != "codex" || agent.Model != "" || agent.Program != "" {
		t.Fatalf("agent = %+v", agent)
	}

	// Model-only override keeps the agent file's harness and command.
	t.Setenv("MACHINIST_HARNESS", "")
	t.Setenv("MACHINIST_MODEL", "opus")
	_, _, agent, err = agentTurn(control, "review")
	if err != nil {
		t.Fatal(err)
	}
	if agent.Harness != "claude" || agent.Model != "opus" || agent.Program != "/opt/claude" {
		t.Fatalf("agent = %+v", agent)
	}

	// Invalid harness override fails clearly.
	t.Setenv("MACHINIST_HARNESS", "bogus")
	t.Setenv("MACHINIST_MODEL", "")
	if _, _, _, err := agentTurn(control, "review"); err == nil || !strings.Contains(err.Error(), "MACHINIST_HARNESS") {
		t.Fatalf("error = %v", err)
	}
}

// TestMachinistAgentHelper lets TestRunnerShellScriptsRespectHarnessAndModelOverrides
// invoke the real machinist CLI from inside shell scripts without building a
// separate binary.
func TestMachinistAgentHelper(t *testing.T) {
	if os.Getenv("MACHINIST_TEST_CLI") != "1" {
		return
	}
	sep := slices.Index(os.Args, "--")
	if sep < 0 {
		os.Exit(2)
	}
	os.Exit(Execute(t.Context(), os.Args[sep+1:], os.Stdin, os.Stdout, os.Stderr, "test"))
}

func TestRunnerShellScriptsRespectHarnessAndModelOverrides(t *testing.T) {
	binDir := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "invocations.log")
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	writeBin := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Real machinist agent + verdict via the test binary, plus a stub push for publish.sh.
	writeBin("machinist", fmt.Sprintf(`#!/bin/sh
if [ "$1" = "push" ]; then
  exit 0
fi
exec env MACHINIST_TEST_CLI=1 %q -test.run=^TestMachinistAgentHelper$ -- "$@"
`, testBinary))

	// Fake agy records its harness and --model argument, writes review.json when reviewing, and emits stream-json.
	writeBin("agy", fmt.Sprintf(`#!/bin/sh
model=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--model" ]; then
    model="$arg"
  fi
  prev="$arg"
done
printf 'agy %%s\n' "$model" >> %q
if [ ! -f "$MACHINIST_DIR/review.json" ]; then
  if [ -f "$MACHINIST_DIR/first-review.json" ]; then
    printf '{"verdict":"accepted","summary":"All fixed."}\n' > "$MACHINIST_DIR/review.json"
  else
    printf '{"verdict":"revision_needed","summary":"Fix one issue."}\n' > "$MACHINIST_DIR/review.json"
  fi
fi
printf '{"event":"init","init":{"model":"gemini-4-neon-high"}}\n'
printf '{"event":"result","result":{"status":"SUCCESS","num_turns":1,"usage":{"total_tokens":120}}}\n'
`, logFile))

	// Fake claude records its harness and --model argument and emits stream-json with usage.
	writeBin("claude", fmt.Sprintf(`#!/bin/sh
model=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--model" ]; then
    model="$arg"
  fi
  prev="$arg"
done
printf 'claude %%s\n' "$model" >> %q
printf '{"type":"system","subtype":"init","model":"claude-opus-5-5"}\n'
printf '{"type":"result","num_turns":1,"total_cost_usd":0.42,"usage":{"input_tokens":50,"output_tokens":10}}\n'
`, logFile))

	request := runner.RunRequest{
		RunID:      "run_0123456789abcdef01234567",
		TicketID:   "t_1",
		Preset:     "neon",
		Repository: "owner/repo",
		Branch:     "machinist/t_1",
		Vars:       map[string]string{"repo": "owner/repo"},
		Prompt:     "Add feature X.",
		Files: map[string]string{
			// All three agent files default to claude with no model.
			"agents/review.md":  "---\nharness: claude\n---\nReview the branch.\n",
			"agents/revise.md":  "---\nharness: claude\n---\nAddress the review.\n",
			"agents/publish.md": "---\nharness: claude\n---\nOpen a PR.\n",
			// Shell scripts matching examples/factory/scripts/{review,revise,publish}.sh.
			"scripts/review.sh":  "#!/bin/sh\nset -e\nrm -f \"$MACHINIST_DIR/review.json\"\nmachinist agent review\nmachinist verdict\n",
			"scripts/revise.sh":  "#!/bin/sh\nset -e\n[ \"$(machinist verdict)\" = revision_needed ] || exit 0\nmachinist agent revise\nmv \"$MACHINIST_DIR/review.json\" \"$MACHINIST_DIR/first-review.json\"\nmachinist agent review\nmachinist verdict\n",
			"scripts/publish.sh": "#!/bin/sh\nset -e\nmachinist push\nmachinist agent publish\n",
		},
		Steps: []runner.Step{
			{Name: "review", Run: "review.sh", Harness: "agy", Model: "gemini-4-neon-high"},
			{Name: "revise", Run: "revise.sh", Harness: "agy", Model: "gemini-4-neon-high"},
			{Name: "publish", Run: "publish.sh", Harness: "claude", Model: "opus"},
		},
		TimeoutMillis: time.Minute.Milliseconds(),
		GitName:       "machinist-bot",
		GitEmail:      "machinist-bot@users.noreply.github.com",
	}

	root := t.TempDir()
	workspace, err := runner.PrepareWorkspace(runner.WorkspaceOptions{
		Request:     request,
		Root:        root,
		GitHubToken: "token",
		Environment: []string{"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
		Home:        filepath.Join(root, "home"),
	})
	if err != nil {
		t.Fatal(err)
	}
	result := runner.RunSteps(t.Context(), request, workspace, t.TempDir())
	if result.State != runner.StateSucceeded {
		t.Fatalf("result = %+v", result)
	}

	// Each agent records what its own invocation spent: agy reports tokens
	// but no cost, claude both.
	wantReview := []protocol.Agent{{Name: "review", Harness: "agy", Model: "gemini-4-neon-high", Tokens: new(int64(120))}}
	wantRevise := []protocol.Agent{
		{Name: "revise", Harness: "agy", Model: "gemini-4-neon-high", Tokens: new(int64(120))},
		{Name: "review", Harness: "agy", Model: "gemini-4-neon-high", Tokens: new(int64(120))},
	}
	wantPublish := []protocol.Agent{{Name: "publish", Harness: "claude", Model: "opus", Tokens: new(int64(60)), Cost: new(0.42)}}
	for i, want := range [][]protocol.Agent{wantReview, wantRevise, wantPublish} {
		if got := result.Stages[i].Agents; !reflect.DeepEqual(got, want) {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			t.Fatalf("%s stage agents = %s, want %s", result.Stages[i].Name, gotJSON, wantJSON)
		}
	}
	if result.Stages[0].Tokens == nil || *result.Stages[0].Tokens != 120 || !result.Stages[0].CostUnknown {
		t.Fatalf("review usage = %+v", result.Stages[0])
	}
	if result.Stages[1].Tokens == nil || *result.Stages[1].Tokens != 240 {
		t.Fatalf("revise usage = %+v", result.Stages[1])
	}
	if result.Stages[2].Tokens == nil || *result.Stages[2].Tokens != 60 || result.Stages[2].Cost == nil || *result.Stages[2].Cost != 0.42 {
		t.Fatalf("publish usage = %+v", result.Stages[2])
	}

	invocations, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(invocations)), "\n")
	wantLines := []string{
		"agy gemini-4-neon-high",
		"agy gemini-4-neon-high",
		"agy gemini-4-neon-high",
		"claude opus",
	}
	if !slices.Equal(lines, wantLines) {
		t.Fatalf("invocations = %q, want %q", lines, wantLines)
	}

	// Verify direct `machinist agent` records the overridden harness/model in usage.json.
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(control, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(control, "agents", "review.md"), []byte("---\nharness: claude\n---\nReview.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(control, "prompt.md"), []byte("Check it."), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MACHINIST_DIR", control)
	t.Setenv("MACHINIST_HARNESS", "agy")
	t.Setenv("MACHINIST_MODEL", "gemini-4-neon-high")
	var stdout, stderr bytes.Buffer
	if code := Execute(t.Context(), []string{"agent", "review"}, strings.NewReader(""), &stdout, &stderr, "test"); code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, stderr.String())
	}
	rawUsage, err := os.ReadFile(filepath.Join(control, harness.UsageFile))
	if err != nil {
		t.Fatal(err)
	}
	var usage harness.Usage
	if err := json.Unmarshal(rawUsage, &usage); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(usage.Agents, wantReview) || usage.Tokens != 120 {
		t.Fatalf("usage.json = %s", rawUsage)
	}
}

func TestAgentRunsTheNextChoiceWhenAHarnessIsOutOfCredit(t *testing.T) {
	control := t.TempDir()
	bin := t.TempDir()
	seatDir := t.TempDir()
	calls := filepath.Join(t.TempDir(), "calls")
	script := func(name, body string) string {
		path := filepath.Join(bin, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho "+name+" >> "+calls+"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	claude := script("claude-out", "echo 'Claude AI usage limit reached|4102444800' >&2\nexit 1\n")
	script("agy", "exit 0\n")
	for path, body := range map[string]string{
		"agents/review.md": "---\nharness: claude\nmodel: opus\ncommand: " + claude + "\nfallback:\n  - harness: agy\n    model: gemini-4-neon-high\n---\nReview it.\n",
		"prompt.md":        "Review the toast.",
	} {
		full := filepath.Join(control, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MACHINIST_DIR", control)
	t.Setenv("MACHINIST_HARNESS", "")
	t.Setenv("MACHINIST_MODEL", "")
	t.Setenv(harness.SeatDirEnv, seatDir)
	t.Setenv(harness.SeatsEnv, "")

	var stdout, stderr bytes.Buffer
	code := Execute(t.Context(), []string{"agent", "review"}, strings.NewReader(""), &stdout, &stderr, "test")
	if code != 0 {
		t.Fatalf("code = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	ran, _ := os.ReadFile(calls)
	if string(ran) != "claude-out\nagy\n" {
		t.Fatalf("ran %q; want claude, then agy once claude was out", ran)
	}
	if !strings.Contains(stdout.String(), "claude is out of credit until") || !strings.Contains(stdout.String(), "◆ agent review on agy gemini-4-neon-high") {
		t.Fatalf("stdout:\n%s", stdout.String())
	}
	// The reset it gave is years off, so it isn't read as one: an hour.
	if until, out := harness.OutUntil(seatDir, "claude"); !out || until.Before(time.Now().Add(59*time.Minute)) || until.After(time.Now().Add(61*time.Minute)) {
		t.Fatalf("claude marked out until %v, %v", until, out)
	}

	// A plain failure still fails the step, and marks nothing out.
	if err := os.WriteFile(claude, []byte("#!/bin/sh\necho 'tests failed' >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fresh := t.TempDir()
	t.Setenv(harness.SeatDirEnv, fresh)
	if code := Execute(t.Context(), []string{"agent", "review"}, strings.NewReader(""), &stdout, &stderr, "test"); code != 3 {
		t.Fatalf("a plain failure exits %d; want 3", code)
	}
	if len(harness.OutNow(fresh)) != 0 {
		t.Fatal("a plain failure marked a harness out")
	}
}

// The factory reads how an agent ended from MACHINIST_AGENT_RESULT, not from
// its stderr: done, failed with its exit code, or parked until credit is back.
func TestAgentWritesItsResult(t *testing.T) {
	control := t.TempDir()
	bin := t.TempDir()
	seatDir := t.TempDir()
	agentScript := filepath.Join(bin, "claude-fake")
	for path, body := range map[string]string{
		"agents/review.md": "---\nharness: claude\nmodel: opus\ncommand: " + agentScript + "\n---\nReview it.\n",
		"prompt.md":        "Review the toast.",
	} {
		full := filepath.Join(control, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MACHINIST_DIR", control)
	t.Setenv("MACHINIST_HARNESS", "")
	t.Setenv("MACHINIST_MODEL", "")
	t.Setenv(harness.SeatDirEnv, seatDir)
	t.Setenv(harness.SeatsEnv, "")
	resultPath := filepath.Join(t.TempDir(), "result.json")
	t.Setenv(AgentResultEnv, resultPath)
	var lastOutput string
	run := func(body string) (int, AgentResult) {
		t.Helper()
		if err := os.WriteFile(agentScript, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(resultPath)
		var stdout, stderr bytes.Buffer
		code := Execute(t.Context(), []string{"agent", "review"}, strings.NewReader(""), &stdout, &stderr, "test")
		lastOutput = stdout.String()
		raw, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatalf("no result file: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
		}
		var got AgentResult
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("result %q: %v", raw, err)
		}
		return code, got
	}

	if code, got := run("exit 0\n"); code != 0 || got.Outcome != OutcomeDone || got.Exit != 0 || got.Agent != "review" || !got.Until.IsZero() {
		t.Fatalf("done: code %d, result %+v", code, got)
	}
	// An agent that prints nothing for a while is flagged and left to finish.
	after := harness.QuietAfter
	harness.QuietAfter = 20 * time.Millisecond
	if code, got := run("sleep 0.3\nexit 0\n"); code != 0 || got.Outcome != OutcomeDone || !strings.Contains(lastOutput, "◆ agent review has printed nothing since ") {
		t.Fatalf("quiet: code %d, result %+v, output:\n%s", code, got, lastOutput)
	}
	harness.QuietAfter = after
	if code, got := run("exit 3\n"); code != 3 || got.Outcome != OutcomeFailed || got.Exit != 3 {
		t.Fatalf("failed: code %d, result %+v", code, got)
	}

	// Every choice out of credit for longer than ParkAfter: the job parks.
	back := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	if err := harness.MarkOut(seatDir, "claude", back); err != nil {
		t.Fatal(err)
	}
	code, got := run("exit 0\n")
	if code != harness.CreditExitCode || got.Outcome != OutcomeParked || got.Exit != harness.CreditExitCode || !got.Until.Equal(back) {
		t.Fatalf("parked: code %d, result %+v; want until %v", code, got, back)
	}
	// The step says which pool it waits for.
	if body, err := os.ReadFile(filepath.Join(control, harness.UsageFile)); err != nil || !strings.Contains(string(body), `"credit_pool":"claude"`) {
		t.Fatalf("usage file = %s, %v; want claude's credit pool", body, err)
	}

	// Every seat taken parks too, until a time the control plane can read
	// from the line a script writes again from the result.
	busy := t.TempDir()
	t.Setenv(harness.SeatDirEnv, busy)
	t.Setenv(harness.SeatsEnv, "claude=1")
	_, seat, err := harness.Agent{Name: "other", Harness: "claude"}.Choose(t.Context(), harness.Seats{"claude": 1}, busy, nil, nil)
	if err != nil || seat == nil {
		t.Fatalf("take the only seat: %v, %v", seat, err)
	}
	defer seat.Release()
	patience := harness.SeatParkAfter
	harness.SeatParkAfter = time.Millisecond
	t.Cleanup(func() { harness.SeatParkAfter = patience })
	code, got = run("exit 0\n")
	if code != harness.CreditExitCode || got.Outcome != OutcomeParked {
		t.Fatalf("seats taken: code %d, result %+v; want it parked", code, got)
	}
	said, err := json.Marshal(got.Until)
	if err != nil {
		t.Fatal(err)
	}
	line := "machinist: agent review is out of model credit until " + strings.Trim(string(said), `"`)
	if until, ok := harness.CreditWaitUntil(line); !ok || !until.Equal(got.Until) || got.Until.Nanosecond() != 0 {
		t.Fatalf("the control plane reads %q as %v, %v", line, until, ok)
	}
}

// In turbo mode an agent whose file names pi runs on Sonnet, and the job's
// record of its agents says so. A harness the step excludes stays out.
func TestAgentRunsOnSonnetInTurboMode(t *testing.T) {
	control, bin := t.TempDir(), t.TempDir()
	for path, body := range map[string]string{
		"agents/green.md": "---\nharness: pi\nmodel: nano\n---\nBuild it.\n",
		"prompt.md":       "Build the toast.",
	} {
		full := filepath.Join(control, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, program := range []string{"claude", "pi"} {
		if err := os.WriteFile(filepath.Join(bin, program), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MACHINIST_DIR", control)
	t.Setenv("MACHINIST_HARNESS", "")
	t.Setenv("MACHINIST_MODEL", "")
	t.Setenv(harness.SeatDirEnv, t.TempDir())
	t.Setenv(harness.SeatsEnv, "")
	run := func(turbo, exclude string) string {
		t.Helper()
		t.Setenv(harness.TurboEnv, turbo)
		t.Setenv(harness.ExcludeEnv, exclude)
		var stdout, stderr bytes.Buffer
		if code := Execute(t.Context(), []string{"agent", "green"}, strings.NewReader(""), &stdout, &stderr, "test"); code != 0 {
			t.Fatalf("code = %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
		}
		return stdout.String()
	}
	if out := run("", ""); !strings.Contains(out, "◆ agent green on pi nano") {
		t.Fatalf("turbo off:\n%s", out)
	}
	if out := run("1", ""); !strings.Contains(out, "◆ agent green on claude sonnet") || !strings.Contains(out, "Turbo mode is on") {
		t.Fatalf("turbo on:\n%s", out)
	}
	if out := run("1", "claude"); !strings.Contains(out, "◆ agent green on pi nano") {
		t.Fatalf("turbo on, claude excluded:\n%s", out)
	}
	log, err := os.ReadFile(filepath.Join(control, harness.AgentLogFile))
	if err != nil || !strings.Contains(string(log), `"model":"sonnet"`) {
		t.Fatalf("agents log = %q, err = %v; want Sonnet in it", log, err)
	}
}
