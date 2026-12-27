package harness

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestParseAgentReadsFrontMatterAndPrompt(t *testing.T) {
	agent, err := ParseAgent("review", "---\r\nharness: codex\r\nmodel: gpt-5\r\ncommand: /opt/bin/codex\r\n---\r\nReview the branch.\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(agent, Agent{Name: "review", Harness: "codex", Model: "gpt-5", Program: "/opt/bin/codex", Prompt: "Review the branch."}) {
		t.Fatalf("agent = %+v", agent)
	}
	args, stdin := agent.Command("Rules.", "Fix it.")
	if args[0] != "/opt/bin/codex" || !slices.Contains(args, "gpt-5") || stdin != "Rules.\n\n# The task\n\nFix it." {
		t.Fatalf("args = %q, stdin = %q", args, stdin)
	}
}

func TestParseAgentRejectsBadFiles(t *testing.T) {
	for _, test := range []struct{ name, body, want string }{
		{"no front matter", "Review.\n", "must start with ---"},
		{"unclosed", "---\nharness: claude\nReview.\n", "not closed"},
		{"no harness", "---\nmodel: x\n---\nReview.\n", "harness must be one of agy, claude, codex, pi"},
		{"unknown harness", "---\nharness: gemini\n---\nReview.\n", `not "gemini"`},
		{"unknown key", "---\nharness: claude\nsteps: 3\n---\nReview.\n", "steps"},
		{"empty prompt", "---\nharness: claude\n---\n\n", "prompt after the front matter is empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ParseAgent("a", test.body); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestEachHarnessBuildsItsCommand(t *testing.T) {
	request := Request{System: "Rules.", Prompt: "Fix it.", Model: "m"}
	for _, test := range []struct {
		harness Harness
		args    []string
		stdin   string
	}{
		{Claude{}, []string{"claude", "--print", "--verbose", "--output-format", "stream-json", "--dangerously-skip-permissions", "--append-system-prompt", "Rules.", "--model", "m"}, "Fix it."},
		{Codex{}, []string{"codex", "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "--model", "m", "-"}, "Rules.\n\n# The task\n\nFix it."},
		{Pi{}, []string{"pi", "--print", "--mode", "json", "--append-system-prompt", "Rules.", "--model", "m", "--", "Fix it."}, ""},
		{Agy{}, []string{"agy", "--print", "Rules.\n\n# The task\n\nFix it.", "--output-format", "stream-json", "--dangerously-skip-permissions", "--model", "m"}, ""},
	} {
		args, stdin := test.harness.Command(request)
		if !slices.Equal(args, test.args) || stdin != test.stdin {
			t.Errorf("%s: args = %q, stdin = %q", test.harness.Name(), args, stdin)
		}
		if found, ok := Find(test.harness.Name()); !ok || found.Name() != test.harness.Name() {
			t.Errorf("Find(%q) = %v, %v", test.harness.Name(), found, ok)
		}
	}
	if args, _ := (Claude{}).Command(Request{System: "Rules."}); slices.Contains(args, "--model") {
		t.Fatalf("an empty model still passed --model: %q", args)
	}
	if args, stdin := (Pi{}).Command(Request{System: "Rules.", Prompt: "--help\n- list item"}); stdin != "" || len(args) < 2 || args[len(args)-2] != "--" || args[len(args)-1] != "--help\n- list item" {
		t.Fatalf("pi flag-like prompt: args = %q, stdin = %q", args, stdin)
	}
}

const codexStream = `{"type":"thread.started","thread_id":"t1"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"i0","type":"agent_message","text":"Looking at the retry.\n"}}
{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"go test ./...","status":"in_progress"}}
{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"go test ./...","exit_code":1,"status":"failed"}}
{"type":"item.completed","item":{"id":"i2","type":"file_change","changes":[{"path":"/work/upload.go","kind":"update"}],"status":"completed"}}
{"type":"item.completed","item":{"id":"i3","type":"mcp_tool_call","server":"linear","tool":"get_issue","status":"completed"}}
not json at all
{"type":"turn.completed","usage":{"input_tokens":120,"cached_input_tokens":100,"output_tokens":30}}
`

func TestCodexFormatTurnsEventsIntoLines(t *testing.T) {
	var out bytes.Buffer
	usage, err := Codex{}.Format(strings.NewReader(codexStream), &out, "/work")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"Codex started",
		"Looking at the retry.",
		ActionPrefix + "Run go test ./...",
		"  failed with status 1",
		ActionPrefix + "Edit upload.go",
		ActionPrefix + "Use linear get_issue",
		"not json at all",
		"Finished turn 1",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("output =\n%s\nwant\n%s", out.String(), want)
	}
	if usage == nil || usage.Tokens != 150 || usage.Cost != 0 {
		t.Fatalf("usage = %+v", usage)
	}
}

const piStream = `{"type":"agent_start"}
{"type":"turn_start"}
{"type":"tool_execution_start","toolCallId":"c1","toolName":"read","args":{"path":"/work/upload.go"}}
{"type":"tool_execution_end","toolCallId":"c1","toolName":"read","isError":false}
{"type":"tool_execution_start","toolCallId":"c2","toolName":"bash","args":{"command":"go test ./...\necho done"}}
{"type":"tool_execution_end","toolCallId":"c2","toolName":"bash","isError":true}
{"type":"tool_execution_start","toolCallId":"c3","toolName":"web_search","args":{"queries":["go retry backoff","jitter"]}}
{"type":"tool_execution_start","toolCallId":"c4","toolName":"fetch_content","args":{"url":"https://pkg.go.dev/time"}}
{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"ignored"}]}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Fixed the retry."}],"usage":{"input":100,"output":20,"cacheRead":5,"cacheWrite":5,"cost":{"total":0.25}},"stopReason":"stop"}}
{"type":"turn_end"}
{"type":"agent_end"}
`

func TestPiFormatTurnsEventsIntoLines(t *testing.T) {
	var out bytes.Buffer
	usage, err := Pi{}.Format(strings.NewReader(piStream), &out, "/work")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"Pi started",
		ActionPrefix + "Read upload.go",
		ActionPrefix + "Run go test ./...",
		"  failed: bash",
		ActionPrefix + "Search the web for go retry backoff (and 1 more)",
		ActionPrefix + "Fetch https://pkg.go.dev/time",
		"Fixed the retry.",
		"Finished after 1 turns",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("output =\n%s\nwant\n%s", out.String(), want)
	}
	if usage == nil || usage.Tokens != 130 || usage.Cost != 0.25 {
		t.Fatalf("usage = %+v", usage)
	}
}

// A Mistral scope step on pi printed 117 KB, almost all of it two events the
// formatter passed through as raw JSON: the session header, and the system
// message (its content a string, not blocks) holding the whole system prompt
// and every tool's schema. Every Pi event is Pi's to show or hide.
func TestPiFormatHidesEventsItDoesNotRender(t *testing.T) {
	stream := `{"type":"session","version":3,"id":"s1","cwd":"/work"}
{"type":"agent_start"}
{"type":"message_start","message":{"role":"system","content":"You are a coding assistant running inside pi","sections":{"tools":[{"name":"ctx_batch","parameters":{"type":"object"}}]}}}
{"type":"message_end","message":{"role":"system","content":"You are a coding assistant running inside pi"}}
{"type":"message_update","message":{"role":"assistant","content":[{"type":"text","text":"Look"}]},"assistantMessageEvent":{"type":"text_delta","delta":"Look"}}
{"type":"some_future_event","payload":{"big":"schema"}}
{"type":"message_end","message":{"role":"assistant","content":"Scope holds.","usage":{"input":10,"output":2}}}
panic: runtime error
{"not":"an event"}
{"type":"agent_end"}
`
	var out bytes.Buffer
	if _, err := (Pi{}).Format(strings.NewReader(stream), &out, "/work"); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"Pi started",
		"Scope holds.",
		"panic: runtime error",
		`{"not":"an event"}`,
		"Finished after 0 turns",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("output =\n%s\nwant\n%s", out.String(), want)
	}
}

// agyStream is a real agy 1.5.14 run with gemini-4-neon-high, with the init
// tool list cut short, a failing command and an edit added.
const agyStream = `{"event":"init","conversation_id":"c1","init":{"model":"gemini-4-neon-high","cwd":"/work","tools":["run_command","view_file"],"permission_mode":"always-proceed"}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":0,"state":"DONE","step_type":"user_input"}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"Looking at the retry.","usage":{"input_tokens":8636,"output_tokens":73,"total_tokens":8709}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./...\necho done"}}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./..."},"output":"Created At: 2026-11-21T22:47:16Z\nCommand exited with code 1.\n\nCommand output:\nFAIL\r\n"}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"replace_file_content","tool_info":{"name":"replace_file_content","parameters":{"TargetFile":"/work/upload.go"}}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":3,"state":"DONE","step_type":"tool","tool_name":"replace_file_content","tool_info":{"name":"replace_file_content","output":"ok"}}}
not json at all
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":4,"state":"ACTIVE","step_type":"agent_response","text_delta":"done"}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":4,"state":"DONE","step_type":"agent_response","text_delta":"\n","usage":{"input_tokens":2214,"output_tokens":10,"cache_read_tokens":6579,"total_tokens":2224}}}
{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"done\n","num_turns":1,"usage":{"input_tokens":10850,"output_tokens":83,"thinking_tokens":42,"cache_read_tokens":6579,"total_tokens":10933}}}
`

func TestAgyFormatTurnsEventsIntoLines(t *testing.T) {
	var out bytes.Buffer
	usage, err := Agy{}.Format(strings.NewReader(agyStream), &out, "/work")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"Antigravity started with gemini-4-neon-high",
		"Looking at the retry.",
		ActionPrefix + "Run go test ./...",
		"  failed with status 1",
		ActionPrefix + "Edit upload.go",
		"not json at all",
		"done",
		"Finished after 1 turns",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("output =\n%s\nwant\n%s", out.String(), want)
	}
	if usage == nil || usage.Tokens != 10933+6579 || usage.Cost != 0 || !usage.CostUnknown || usage.Model != "gemini-4-neon-high" {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestAgyFormatReportsAFailedRun(t *testing.T) {
	var out bytes.Buffer
	stream := `{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"agent_response","text_delta":"Half an"}}
a warning line
{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"agent_response","text_delta":" answer"}}
{"event":"result","result":{"status":"ERROR","error":{"message":"authentication required"},"usage":{"total_tokens":10}}}
`
	usage, err := Agy{}.Format(strings.NewReader(stream), &out, "/work")
	if err != nil {
		t.Fatal(err)
	}
	// Text cut off by a failure is kept, and an unknown line between its
	// pieces does not lose it.
	if want := "a warning line\nStopped: authentication required\nHalf an answer\n"; out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	if usage == nil || usage.Tokens != 10 {
		t.Fatalf("usage = %+v", usage)
	}
}

// A step that runs two agents lists both, in order, and adds their usage.
func TestRecordAgentListsEveryAgentInAStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), UsageFile)
	first := RecordAgent(path, protocol.Agent{Name: "revise", Harness: "claude"})
	addUsage(path, first, Usage{Tokens: 10, Cost: 0.5})
	second := RecordAgent(path, protocol.Agent{Name: "review", Harness: "agy", Model: "gemini-4-neon-high"})
	addUsage(path, second, Usage{Tokens: 5})
	usage := readUsage(path)
	want := []protocol.Agent{{Name: "revise", Harness: "claude", Tokens: ptr(int64(10)), Cost: ptr(0.5)}, {Name: "review", Harness: "agy", Model: "gemini-4-neon-high", Tokens: ptr(int64(5)), Cost: ptr(0.0)}}
	if !slices.EqualFunc(usage.Agents, want, sameAgent) || usage.Tokens != 15 || usage.Cost != 0.5 {
		t.Fatalf("usage = %+v", usage)
	}
}

// Agents that finish in another order than they started are each credited
// with their own usage.
func TestUsageGoesToTheAgentThatSpentItWhenAgentsFinishOutOfOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), UsageFile)
	first := RecordAgent(path, protocol.Agent{Name: "first", Harness: "claude"})
	second := RecordAgent(path, protocol.Agent{Name: "second", Harness: "agy"})
	addUsage(path, second, Usage{Tokens: 5, Cost: 0.25, Model: "gemini-4-neon"})
	addUsage(path, first, Usage{Tokens: 10, Cost: 0.5})
	addUsage(path, 0, Usage{Tokens: 1})
	usage := readUsage(path)
	want := []protocol.Agent{{Name: "first", Harness: "claude", Tokens: ptr(int64(10)), Cost: ptr(0.5)}, {Name: "second", Harness: "agy", Model: "gemini-4-neon", Tokens: ptr(int64(5)), Cost: ptr(0.25)}}
	if !slices.EqualFunc(usage.Agents, want, sameAgent) || usage.Tokens != 16 || usage.Cost != 0.75 {
		t.Fatalf("usage = %+v", usage)
	}
}

// Agents that record and finish at the same time lose none of each other's
// entries or usage.
func TestAgentsFinishingAtOnceKeepEveryEntryAndItsUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), UsageFile)
	const agents = 32
	var group sync.WaitGroup
	for i := range agents {
		group.Go(func() {
			id := RecordAgent(path, protocol.Agent{Name: strconv.Itoa(i), Harness: "claude"})
			addUsage(path, id, Usage{Tokens: int64(i + 1)})
		})
	}
	group.Wait()
	usage := readUsage(path)
	if len(usage.Agents) != agents || usage.Tokens != agents*(agents+1)/2 {
		t.Fatalf("usage = %+v", usage)
	}
	for _, agent := range usage.Agents {
		i, err := strconv.Atoi(agent.Name)
		if err != nil || agent.Tokens == nil || *agent.Tokens != int64(i+1) {
			t.Fatalf("agent %s was credited %v", agent.Name, agent.Tokens)
		}
	}
}

func ptr[T any](value T) *T { return &value }

// sameAgent compares agents by value, pointers included.
func sameAgent(a, b protocol.Agent) bool {
	return a.Name == b.Name && a.Harness == b.Harness && a.Model == b.Model &&
		(a.Tokens == nil) == (b.Tokens == nil) && (a.Tokens == nil || *a.Tokens == *b.Tokens) &&
		(a.Cost == nil) == (b.Cost == nil) && (a.Cost == nil || *a.Cost == *b.Cost)
}

func TestInstalledListsTheHarnessesOnPath(t *testing.T) {
	lookPath := func(name string) (string, error) {
		if name == "claude" || name == "agy" {
			return "/usr/local/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	if got := Installed(lookPath); strings.Join(got, ",") != "agy,claude" {
		t.Fatalf("installed = %v", got)
	}
}

// An agent that left its model to the harness shows the model the harness
// started with, and a harness with no cost marks the step's cost unknown.
func TestAStepShowsTheModelItsHarnessChoseAndAnUnknownCost(t *testing.T) {
	path := filepath.Join(t.TempDir(), UsageFile)
	first := RecordAgent(path, protocol.Agent{Name: "implement", Harness: "claude"})
	addUsage(path, first, Usage{Tokens: 10, Cost: 0.5, Model: "claude-opus-5-5"})
	second := RecordAgent(path, protocol.Agent{Name: "review", Harness: "agy", Model: "gemini-4-neon-high"})
	addUsage(path, second, Usage{Tokens: 5, CostUnknown: true, Model: "gemini-4-neon"})
	usage := readUsage(path)
	want := []protocol.Agent{{Name: "implement", Harness: "claude", Model: "claude-opus-5-5", Tokens: ptr(int64(10)), Cost: ptr(0.5)}, {Name: "review", Harness: "agy", Model: "gemini-4-neon-high", Tokens: ptr(int64(5))}}
	if !slices.EqualFunc(usage.Agents, want, sameAgent) || usage.Tokens != 15 || usage.Cost != 0.5 || !usage.CostUnknown {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestAgentOverrideAndMergeOverride(t *testing.T) {
	base := Agent{Name: "review", Harness: "codex", Model: "gpt-5", Program: "/opt/codex", Prompt: "Review."}

	same, err := base.Override("", "")
	if err != nil || !reflect.DeepEqual(same, base) {
		t.Fatalf("no override: %+v, err = %v", same, err)
	}

	modelOnly, err := base.Override("", "gpt-5-mini")
	if err != nil || modelOnly.Harness != "codex" || modelOnly.Model != "gpt-5-mini" || modelOnly.Program != "/opt/codex" {
		t.Fatalf("model only: %+v, err = %v", modelOnly, err)
	}

	sameHarness, err := base.Override("codex", "")
	if err != nil || !reflect.DeepEqual(sameHarness, base) {
		t.Fatalf("same harness: %+v, err = %v", sameHarness, err)
	}

	switchedNoModel, err := base.Override("agy", "")
	if err != nil || switchedNoModel.Harness != "agy" || switchedNoModel.Model != "" || switchedNoModel.Program != "" {
		t.Fatalf("switched harness without model should clear model and program: %+v, err = %v", switchedNoModel, err)
	}

	switchedWithModel, err := base.Override("agy", "gemini-4-neon-high")
	if err != nil || switchedWithModel.Harness != "agy" || switchedWithModel.Model != "gemini-4-neon-high" || switchedWithModel.Program != "" {
		t.Fatalf("switched harness with model: %+v, err = %v", switchedWithModel, err)
	}

	if _, err := base.Override("bogus", ""); err == nil || !strings.Contains(err.Error(), `not "bogus"`) {
		t.Fatalf("invalid harness error = %v", err)
	}

	for _, test := range []struct {
		baseH, baseM, overH, overM string
		wantH, wantM               string
	}{
		{"", "", "agy", "gemini-4-neon-high", "agy", "gemini-4-neon-high"},
		{"agy", "gemini-4-neon-high", "", "", "agy", "gemini-4-neon-high"},
		{"agy", "gemini-4-neon-high", "", "gemini-4-flash", "agy", "gemini-4-flash"},
		{"agy", "gemini-4-neon-high", "agy", "", "agy", "gemini-4-neon-high"},
		{"agy", "gemini-4-neon-high", "claude", "", "claude", ""},
		{"agy", "gemini-4-neon-high", "claude", "opus", "claude", "opus"},
		{"", "opus", "agy", "", "agy", ""},
	} {
		h, m := MergeOverride(test.baseH, test.baseM, test.overH, test.overM)
		if h != test.wantH || m != test.wantM {
			t.Errorf("MergeOverride(%q, %q, %q, %q) = (%q, %q), want (%q, %q)", test.baseH, test.baseM, test.overH, test.overM, h, m, test.wantH, test.wantM)
		}
	}
}

func TestAgentExcludeDropsHarnessesFromItsChoices(t *testing.T) {
	agent := Agent{Name: "revise", Harness: "pi", Model: "forgestruck-default", Program: "/opt/pi",
		Fallbacks: []Choice{{Harness: "agy", Model: "gemini-4-neon-medium"}, {Harness: "claude", Model: "claude-sonnet-5-5"}}}
	got, err := agent.Exclude([]string{"pi", ""})
	if err != nil {
		t.Fatal(err)
	}
	if got.Harness != "agy" || got.Model != "gemini-4-neon-medium" || got.Program != "" ||
		!reflect.DeepEqual(got.Fallbacks, []Choice{{Harness: "claude", Model: "claude-sonnet-5-5"}}) {
		t.Fatalf("Exclude(pi) = %+v", got)
	}
	if same, _ := agent.Exclude([]string{""}); !reflect.DeepEqual(same, agent) {
		t.Fatalf("Exclude() changed the agent: %+v", same)
	}
	if _, err := agent.Exclude([]string{"pi", "agy", "claude"}); err == nil {
		t.Fatal("Exclude of every choice passed")
	}
}

func TestAgentExcludeCanDropOneModelOfAHarness(t *testing.T) {
	agent := Agent{Name: "red-spec", Harness: "agy", Model: "gemini-4-neon-high",
		Fallbacks: []Choice{{Harness: "pi", Model: "forgestruck-mistral-nano"}, {Harness: "claude", Model: "opus"}, {Harness: "pi", Model: "forgestruck-default"}}}
	got, err := agent.Exclude([]string{"pi:Forgestruck-Default"})
	if err != nil {
		t.Fatal(err)
	}
	want := []Choice{{Harness: "pi", Model: "forgestruck-mistral-nano"}, {Harness: "claude", Model: "opus"}}
	if got.Harness != "agy" || !reflect.DeepEqual(got.Fallbacks, want) {
		t.Fatalf("Exclude(pi:forgestruck-default) = %+v; want Qwen out and Mistral through pi kept", got)
	}
	noModel := Agent{Name: "x", Harness: "pi"}
	if same, err := noModel.Exclude([]string{"pi:forgestruck-default"}); err != nil || same.Harness != "pi" {
		t.Fatalf("a choice with no model was dropped by a model's exclusion: %+v, %v", same, err)
	}
}

func TestLogAgentAppendsOneLineEachAcrossSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), AgentLogFile)
	for _, agent := range []protocol.Agent{{Name: "architecture", Harness: "claude", Model: "opus"}, {Name: "revise", Harness: "agy"}} {
		if err := LogAgent(path, agent); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(path)
	want := "{\"name\":\"architecture\",\"harness\":\"claude\",\"model\":\"opus\"}\n{\"name\":\"revise\",\"harness\":\"agy\"}\n"
	if string(data) != want {
		t.Fatalf("agents.jsonl = %q", data)
	}
}

func TestParseFallbacksReadsHarnessModelPairs(t *testing.T) {
	got, err := ParseFallbacks(" agy:claude-opus-5-5-high, claude ,")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []Choice{{Harness: "agy", Model: "claude-opus-5-5-high"}, {Harness: "claude"}}) {
		t.Fatalf("ParseFallbacks = %+v", got)
	}
	if _, err := ParseFallbacks("nope:x"); err == nil {
		t.Fatal("an unknown harness passed")
	}
}

func TestEffortReachesClaudeAndPi(t *testing.T) {
	for _, tc := range []struct{ harness, flag string }{{"claude", "--effort"}, {"pi", "--thinking"}} {
		agent := Agent{Name: "fix", Harness: tc.harness, Model: "m", Effort: "xhigh", Fallbacks: []Choice{{Harness: "claude", Model: "opus"}}}
		args, _ := agent.Command("system", "prompt")
		if i := slices.Index(args, tc.flag); i < 0 || args[i+1] != "xhigh" {
			t.Fatalf("%s args = %v", tc.harness, args)
		}
		if next, _ := agent.Override("claude", "opus"); next.Effort != "xhigh" {
			t.Fatalf("a fallback lost the effort: %+v", next)
		}
	}
	plain, _ := Agent{Name: "fix", Harness: "claude"}.Command("s", "p")
	if slices.Contains(plain, "--effort") {
		t.Fatalf("no effort asked, args = %v", plain)
	}
}

func TestAgyFormatPricesARunFromTheConfiguredPrices(t *testing.T) {
	t.Setenv(PricesEnv, `{"gemini-4-neon":{"input":2,"cached_input":0.5,"output":10}}`)
	usage, err := Agy{}.Format(strings.NewReader(agyStream), io.Discard, "/work")
	if err != nil {
		t.Fatal(err)
	}
	want := (10850*2 + 6579*0.5 + (83+42)*10) / 1e6
	if usage == nil || usage.CostUnknown || math.Abs(usage.Cost-want) > 1e-9 {
		t.Fatalf("usage = %+v, want cost %v", usage, want)
	}
}

func TestAgyFormatLeavesCostUnknownForAnUnpricedModel(t *testing.T) {
	t.Setenv(PricesEnv, `{"gemini-4-carbon":{"input":2,"cached_input":0.5,"output":10}}`)
	usage, err := Agy{}.Format(strings.NewReader(agyStream), io.Discard, "/work")
	if err != nil {
		t.Fatal(err)
	}
	if usage == nil || !usage.CostUnknown || usage.Cost != 0 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestParsePricesRejectsBadPrices(t *testing.T) {
	for _, text := range []string{`{`, `{"m":{"input":-1}}`} {
		if _, err := ParsePrices(text); err == nil {
			t.Errorf("ParsePrices(%q) accepted", text)
		}
	}
	if prices, err := ParsePrices(" "); err != nil || prices != nil {
		t.Errorf("empty = %v, %v", prices, err)
	}
	if got := BaseModel("gemini-4-neon-xhigh"); got != "gemini-4-neon" {
		t.Errorf("BaseModel = %q", got)
	}
}
