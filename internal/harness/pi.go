package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Pi runs the Pi coding agent in print mode and reads its --mode json events.
// The task is the last argument, since Pi reads its message from the command
// line. Pi keeps its session under ~/.pi/agent/sessions/ (no --no-session),
// as Claude Code keeps its transcript, so a step's run can be reviewed later.
type Pi struct{}

func (Pi) Name() string { return "pi" }

func (Pi) Command(request Request) ([]string, string) {
	args := []string{"pi", "--print", "--mode", "json", "--append-system-prompt", request.System}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.Effort != "" {
		args = append(args, "--thinking", request.Effort)
	}
	return append(args, "--", request.Prompt), ""
}

type piEvent struct {
	Type     string         `json:"type"`
	ToolName string         `json:"toolName"`
	Args     map[string]any `json:"args"`
	IsError  bool           `json:"isError"`
	Message  struct {
		Role string `json:"role"`
		// Content is a list of blocks, or a plain string (Pi's system
		// message), so it is read by text() and never fails the event.
		Content json.RawMessage `json:"content"`
		Usage   struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
			Cost       struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
		StopReason   string `json:"stopReason"`
		ErrorMessage string `json:"errorMessage"`
	} `json:"message"`
}

// text is the message's text blocks, or its content when that is a string.
func (e piEvent) text() []string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		var plain string
		if json.Unmarshal(e.Message.Content, &plain) != nil || strings.TrimSpace(plain) == "" {
			return nil
		}
		return []string{strings.TrimSpace(plain)}
	}
	var lines []string
	for _, block := range blocks {
		if text := strings.TrimSpace(block.Text); block.Type == "text" && text != "" {
			lines = append(lines, text)
		}
	}
	return lines
}

// Format copies Pi's JSON events from r to w as readable lines. Every line
// that is a Pi event is Pi's to show or hide: an event this doesn't render
// (the session header, the system prompt with each tool's schema, streamed
// updates) shows nothing, rather than tens of kilobytes of JSON. Lines that
// are not JSON events, such as a crash, are copied as they are.
func (Pi) Format(r io.Reader, w io.Writer, cwd string) (*Usage, error) {
	var usage *Usage
	turns := 0
	err := eachLine(r, w, cwd, func(line string) ([]string, bool) {
		var head struct {
			Type string `json:"type"`
		}
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &head) != nil || head.Type == "" {
			return nil, false
		}
		var e piEvent
		if json.Unmarshal([]byte(line), &e) != nil {
			return nil, true
		}
		switch e.Type {
		case "agent_start":
			return []string{"Pi started"}, true
		case "agent_end":
			return []string{fmt.Sprintf("Finished after %d turns", turns)}, true
		case "turn_end":
			turns++
		case "tool_execution_start":
			return []string{ActionPrefix + piAction(e, cwd)}, true
		case "tool_execution_end":
			if e.IsError {
				return []string{"  failed: " + e.ToolName}, true
			}
		case "message_end":
			if e.Message.Role != "assistant" {
				return nil, true
			}
			u := e.Message.Usage
			if usage == nil {
				usage = &Usage{}
			}
			usage.Tokens += u.Input + u.Output + u.CacheRead + u.CacheWrite
			usage.Cost += u.Cost.Total
			lines := e.text()
			if e.Message.StopReason == "error" && e.Message.ErrorMessage != "" {
				lines = append(lines, "Stopped: "+firstLine(e.Message.ErrorMessage, 200))
			}
			return lines, true
		}
		return nil, true
	})
	return usage, err
}

func piAction(e piEvent, cwd string) string {
	text := func(key string) string {
		value, _ := e.Args[key].(string)
		return value
	}
	switch e.ToolName {
	case "bash":
		return "Run " + firstLine(text("command"), 160)
	case "read":
		return "Read " + relative(cwd, text("path"))
	case "edit":
		return "Edit " + relative(cwd, text("path"))
	case "write":
		return "Write " + relative(cwd, text("path"))
	case "grep":
		return "Search for " + firstLine(text("pattern"), 120)
	case "find", "ls":
		return "Find " + firstLine(text("pattern")+text("path"), 120)
	case "web_search":
		return "Search the web for " + firstLine(text("query")+firstOf(e.Args["queries"]), 120)
	case "fetch_content":
		return "Fetch " + firstLine(text("url")+firstOf(e.Args["urls"]), 160)
	}
	return "Use " + e.ToolName
}

// firstOf names the first of a tool's list argument, and how many more there
// are, so a batched web search reads as one line.
func firstOf(value any) string {
	list, _ := value.([]any)
	if len(list) == 0 {
		return ""
	}
	first, _ := list[0].(string)
	if len(list) > 1 {
		first += fmt.Sprintf(" (and %d more)", len(list)-1)
	}
	return first
}
