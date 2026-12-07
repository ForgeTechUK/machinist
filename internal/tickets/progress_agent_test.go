package tickets

import (
	"encoding/base64"
	"testing"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

func TestProgressKnowsTheAgentRunningNow(t *testing.T) {
	out := func(text string) protocol.RunEvent {
		return protocol.RunEvent{Type: "process.output", Encoding: "base64", Stream: "stdout", Data: base64.StdEncoding.EncodeToString([]byte(text))}
	}
	var p progress
	p.note(protocol.RunEvent{Type: "step.started", Message: "name=implement"})
	p.note(out(harness.AgentStartLine(harness.Agent{Name: "implement", Harness: "claude", Model: "claude-sonnet-5-5"}) + "\n▸ Read go.mod\n"))
	got := RunningAgent(p.agent)
	if got == nil || got.Name != "implement" || got.Harness != "claude" || got.Model != "claude-sonnet-5-5" || p.action != "Read go.mod" {
		t.Fatalf("agent = %+v, action %q", got, p.action)
	}
	p.note(out("▸ Edit main.go\n"))
	if RunningAgent(p.agent) == nil {
		t.Fatal("an action line cleared the agent")
	}
	p.note(out(harness.AgentEndLine + "\n"))
	if RunningAgent(p.agent) != nil {
		t.Fatalf("agent after done = %q", p.agent)
	}
	p.note(out(harness.AgentStartLine(harness.Agent{Name: "fix", Harness: "pi"}) + "\n"))
	p.note(protocol.RunEvent{Type: "step.started", Message: "name=checks"})
	if p.agent != "" {
		t.Fatalf("a new step kept the agent %q", p.agent)
	}
}
