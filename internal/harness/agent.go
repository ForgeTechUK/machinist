package harness

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Agent is one agent file, factory/agents/<name>.md: YAML front matter that
// picks the harness and model, then the agent's prompt.
//
//	---
//	harness: codex
//	model: gpt-5-codex
//	---
//	Review the change on this branch...
type Agent struct {
	Name    string
	Harness string
	// Model is the model to ask for. Empty means the harness's default.
	Model string
	// Program replaces the harness's program, such as a full path. The
	// arguments stay the harness's own. Its key in the file is command.
	Program string
	Prompt  string
	// Fallbacks are the harnesses, with their models, to run instead when
	// every seat of this one is taken (see Seats). Its key is fallback.
	Fallbacks []Choice
	// Effort is how hard it thinks, from EffortEnv; empty is the default.
	Effort string
}

// EffortEnv sets how hard the agent's model thinks: low, medium, high, xhigh
// or max. claude passes it as --effort and pi as --thinking; agy takes it in
// the model's name instead (gemini-4-neon-xhigh).
const EffortEnv = "MACHINIST_EFFORT"

// Choice is one harness and model an agent may run on.
type Choice struct {
	Harness string `yaml:"harness"`
	Model   string `yaml:"model"`
}

const fence = "---\n"

// ParseAgent reads an agent file.
func ParseAgent(name, body string) (Agent, error) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if !strings.HasPrefix(body, fence) {
		return Agent{}, errors.New("must start with --- YAML front matter that names its harness")
	}
	front, prompt, found := strings.Cut(strings.TrimPrefix(body, fence), "\n"+fence)
	if !found {
		front, found = strings.CutSuffix(strings.TrimPrefix(body, fence), "\n---")
		if !found {
			return Agent{}, errors.New("front matter is not closed with ---")
		}
		prompt = ""
	}
	var settings struct {
		Harness  string   `yaml:"harness"`
		Model    string   `yaml:"model"`
		Command  string   `yaml:"command"`
		Fallback []Choice `yaml:"fallback"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader([]byte(front)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&settings); err != nil && !errors.Is(err, io.EOF) {
		return Agent{}, fmt.Errorf("front matter: %w", err)
	}
	if _, ok := Find(settings.Harness); !ok {
		return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), settings.Harness)
	}
	for _, choice := range settings.Fallback {
		if _, ok := Find(choice.Harness); !ok {
			return Agent{}, fmt.Errorf("fallback harness must be one of %s, not %q", strings.Join(Names(), ", "), choice.Harness)
		}
	}
	if strings.TrimSpace(prompt) == "" {
		return Agent{}, errors.New("the prompt after the front matter is empty")
	}
	return Agent{Name: name, Harness: settings.Harness, Model: settings.Model, Program: settings.Command, Prompt: strings.TrimSpace(prompt), Fallbacks: settings.Fallback}, nil
}

// MergeOverride applies an override harness and/or model on top of a base
// harness and model. Switching to a different harness without naming a model
// clears the base model so a model from the previous harness is not passed to
// the new one.
func MergeOverride(baseHarness, baseModel, overHarness, overModel string) (string, string) {
	h, m := baseHarness, baseModel
	if overHarness != "" && overHarness != h {
		h = overHarness
		m = ""
	}
	if overModel != "" {
		m = overModel
	}
	return h, m
}

// ExcludeEnv names harnesses, comma-separated, that no agent may run on in
// this step: they are dropped from the agent's choices, and its first
// remaining choice becomes its harness. An entry harness:model drops only
// that model through the harness (pi:forgestruck-default leaves another pi
// model in), and never a choice that names no model.
const ExcludeEnv = "MACHINIST_EXCLUDE_HARNESS"

// FallbackEnv replaces the agent's fallbacks after any override, as
// harness:model pairs, comma-separated (model optional), so a step that
// names its harness and model can still move sideways when it is out of
// credit, such as Opus through agy.
const FallbackEnv = "MACHINIST_FALLBACK"

// ParseFallbacks reads FallbackEnv's value.
func ParseFallbacks(value string) ([]Choice, error) {
	var choices []Choice
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, model, _ := strings.Cut(entry, ":")
		if _, ok := Find(name); !ok {
			return nil, fmt.Errorf("fallback harness must be one of %s, not %q", strings.Join(Names(), ", "), name)
		}
		choices = append(choices, Choice{Harness: name, Model: model})
	}
	return choices, nil
}

// Exclude returns a copy of the agent without the named harnesses, or
// harness:model pairs, among its choices (ExcludeEnv). It fails when nothing
// is left.
func (a Agent) Exclude(names []string) (Agent, error) {
	skipHarness := map[string]bool{}
	skipModel := map[Choice]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if h, m, ok := strings.Cut(name, ":"); ok {
			skipModel[Choice{Harness: h, Model: strings.ToLower(m)}] = true
		} else {
			skipHarness[name] = true
		}
	}
	if len(skipHarness) == 0 && len(skipModel) == 0 {
		return a, nil
	}
	skip := func(c Choice) bool {
		return skipHarness[c.Harness] || skipModel[Choice{Harness: c.Harness, Model: strings.ToLower(c.Model)}]
	}
	choices := make([]Choice, 0, len(a.Fallbacks)+1)
	if first := (Choice{Harness: a.Harness, Model: a.Model}); !skip(first) {
		choices = append(choices, first)
	}
	for _, choice := range a.Fallbacks {
		if !skip(choice) {
			choices = append(choices, choice)
		}
	}
	if len(choices) == 0 {
		return Agent{}, fmt.Errorf("agent %s has no harness left once %s are excluded", a.Name, strings.Join(names, ", "))
	}
	if choices[0].Harness != a.Harness {
		a.Program = ""
	}
	a.Harness, a.Model, a.Fallbacks = choices[0].Harness, choices[0].Model, choices[1:]
	return a, nil
}

// Override returns a copy of the agent with harness and/or model replaced.
// When harnessName is non-empty it must name a known harness; switching to a
// different harness clears the agent file's model and custom command unless
// model is also given.
func (a Agent) Override(harnessName, model string) (Agent, error) {
	if harnessName != "" {
		if _, ok := Find(harnessName); !ok {
			return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), harnessName)
		}
		if harnessName != a.Harness {
			a.Harness = harnessName
			a.Model = ""
			a.Program = ""
		}
		// A step that names its harness runs on it, with no fallback.
		a.Fallbacks = nil
	}
	if model != "" {
		a.Model = model
	}
	return a, nil
}

// Command builds the agent's argv and stdin for one turn.
func (a Agent) Command(system, prompt string) ([]string, string) {
	found, _ := Find(a.Harness)
	args, stdin := found.Command(Request{System: system, Prompt: prompt, Model: a.Model, Effort: a.Effort})
	if a.Program != "" {
		args[0] = a.Program
	}
	return args, stdin
}

// Format is the agent's harness's formatter.
func (a Agent) Format() Formatter {
	found, _ := Find(a.Harness)
	return found.Format
}
