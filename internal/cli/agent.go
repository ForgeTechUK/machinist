package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/spf13/cobra"
)

// newAgentCommand runs one of the factory's agents inside a step. A preset
// step with agent: <name> runs it.
func newAgentCommand(options *commandOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "agent <name>",
		Short: "Run one of the factory's agents inside a step",
		Long: "Run the agent in $MACHINIST_DIR/agents/<name>.md on the job's prompt. Its system prompt is where it is working, " +
			"then prompts/rules.md if there is one, then the agent file's prompt. MACHINIST_HARNESS and MACHINIST_MODEL, when set, " +
			"override the harness and model from the agent file; MACHINIST_EXCLUDE_HARNESS drops harnesses from its choices, and MACHINIST_FALLBACK (harness:model,...) replaces its fallbacks. With MACHINIST_TURBO=1 (turbo mode), Sonnet runs in the place of pi. " +
			"Each agent that starts is appended to $MACHINIST_DIR/agents.jsonl. Progress prints as readable lines, " +
			"and the tokens and cost the agent reports are recorded. It exits with the agent's exit code. " +
			"With " + AgentResultEnv + " set, it writes how the agent ended there as JSON: outcome done, failed or parked, " +
			"the exit code, and for parked the time credit is back.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			result := AgentResult{Agent: args[0]}
			err := runAgent(command, options, args[0], &result)
			if path := os.Getenv(AgentResultEnv); path != "" {
				result.Settle(err)
				if writeErr := result.Write(path); writeErr != nil {
					return errors.Join(err, fmt.Errorf("agent %s: write its result: %w", args[0], writeErr))
				}
			}
			return err
		},
	}
}

// runAgent runs the agent on its choices in turn, filling in result.Until
// when the job parks for credit.
func runAgent(command *cobra.Command, options *commandOptions, name string, result *AgentResult) error {
	control := os.Getenv("MACHINIST_DIR")
	if control == "" {
		return errors.New("machinist agent runs inside a step, where MACHINIST_DIR is set")
	}
	system, task, agent, err := agentTurn(control, name)
	if err != nil {
		return err
	}
	seats := harness.ParseSeats(os.Getenv(harness.SeatsEnv))
	seatDir := os.Getenv(harness.SeatDirEnv)
	usagePath := filepath.Join(control, harness.UsageFile)
	turbo := os.Getenv(harness.TurboEnv) == "1"
	wanted := agent
	for {
		if turbo {
			agent = wanted
			// A harness the step may not run on stays out in turbo mode too.
			if fast, err := wanted.Turbo(seatDir).Exclude(strings.Split(os.Getenv(harness.ExcludeEnv), ",")); err == nil {
				agent = fast
			}
			if agent.Harness != wanted.Harness {
				fmt.Fprintf(options.stdout, "%sTurbo mode is on: %s runs on %s %s instead of %s %s\n", harness.ActionPrefix,
					agent.Name, agent.Harness, agent.Model, wanted.Harness, wanted.Model)
			}
		}
		// Every choice out of credit for long: park the job rather than
		// hold the runner, and let the control plane resume this step.
		if back, out := agent.CreditBack(seatDir); out && back.Sub(time.Now()) > harness.ParkAfter {
			line := harness.CreditWaitError(agent.Name, back, harness.OutNow(seatDir))
			result.Until = back.UTC().Truncate(time.Second)
			fmt.Fprintf(options.stdout, "%s%s; parking the job until then\n", harness.ActionPrefix, line)
			harness.RecordCreditPark(usagePath, agent.CreditBackPool(seatDir))
			return &runner.OutcomeError{State: runner.State(line), ExitCode: harness.CreditExitCode}
		}
		chosen, seat, err := agent.Choose(command.Context(), seats, seatDir, func(wanted harness.Agent) {
			fmt.Fprintf(options.stdout, "%sEvery %s seat is taken; waiting for one\n", harness.ActionPrefix, wanted.Harness)
		}, func(until time.Time) {
			fmt.Fprintf(options.stdout, "%sEvery harness this agent may run on is out of credit (%s); waiting until %s\n",
				harness.ActionPrefix, harness.OutLine(harness.OutNow(seatDir)), until.Local().Format("15:04"))
		})
		if errors.Is(err, harness.ErrSeatsFull) {
			back := time.Now().Add(harness.SeatRetry).Truncate(time.Second)
			line := harness.SeatWaitError(agent.Name, back)
			result.Until = back.UTC()
			fmt.Fprintf(options.stdout, "%s%s; parking the job until then\n", harness.ActionPrefix, line)
			return &runner.OutcomeError{State: runner.State(line), ExitCode: harness.CreditExitCode}
		}
		if err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
		argv, stdin := chosen.Command(system, task)
		ran := protocol.Agent{Name: chosen.Name, Harness: chosen.Harness, Model: chosen.Model}
		id := harness.RecordAgent(usagePath, ran)
		if err := harness.LogAgent(filepath.Join(control, harness.AgentLogFile), ran); err != nil {
			return fmt.Errorf("agent %s: %w", chosen.Name, err)
		}
		fmt.Fprintln(options.stdout, harness.AgentStartLine(chosen))
		tail := &harness.Tail{}
		stdout := harness.NewLockedWriter(options.stdout)
		quiet := harness.WatchQuiet(chosen.Name, stdout)
		code, err := harness.RunAgent(command.Context(), chosen.Format(), argv, strings.NewReader(stdin), stdout, options.stderr, usagePath, id, io.MultiWriter(tail, quiet))
		quiet.Stop()
		fmt.Fprintln(options.stdout, harness.AgentEndLine)
		seat.Release()
		if err != nil {
			return fmt.Errorf("agent %s: %w", chosen.Name, err)
		}
		if code == 0 {
			return nil
		}
		// Out of credit is not the step failing: mark its credit pool out for
		// every step on the machine and run the step on the next choice.
		// The workspace keeps what the agent did; the next starts fresh.
		if until, out := harness.OutOfCredit(chosen.Harness, tail.String()); out && command.Context().Err() == nil {
			pool := chosen.CreditPool()
			if markErr := harness.MarkOut(seatDir, pool, until); markErr != nil {
				return fmt.Errorf("agent %s: %s is out of credit, and marking it out failed: %w", chosen.Name, pool, markErr)
			}
			fmt.Fprintf(options.stdout, "%s%s is out of credit until %s; running %s on its next choice\n",
				harness.ActionPrefix, pool, until.Local().Format("15:04"), chosen.Name)
			continue
		}
		return &runner.OutcomeError{State: runner.State(fmt.Sprintf("agent %s exited with status %d", chosen.Name, code)), ExitCode: code}
	}
}

// agentTurn reads the agent file and builds its system prompt and task.
func agentTurn(control, name string) (system, task string, agent harness.Agent, err error) {
	body, err := os.ReadFile(filepath.Join(control, "agents", name+".md"))
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("agent %s is not in the factory's agents/: %w", name, err)
	}
	agent, err = harness.ParseAgent(name, string(body))
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("agents/%s.md: %w", name, err)
	}
	excluded := strings.Split(os.Getenv(harness.ExcludeEnv), ",")
	agent, err = agent.Exclude(excluded)
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("%s: %w", harness.ExcludeEnv, err)
	}
	agent, err = agent.Override(strings.TrimSpace(os.Getenv("MACHINIST_HARNESS")), strings.TrimSpace(os.Getenv("MACHINIST_MODEL")))
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("MACHINIST_HARNESS: %w", err)
	}
	agent.Effort = strings.TrimSpace(os.Getenv(harness.EffortEnv))
	if value := strings.TrimSpace(os.Getenv(harness.FallbackEnv)); value != "" {
		fallbacks, err := harness.ParseFallbacks(value)
		if err != nil {
			return "", "", harness.Agent{}, fmt.Errorf("%s: %w", harness.FallbackEnv, err)
		}
		agent.Fallbacks = fallbacks
	}
	// A step that names an excluded harness may not run it either, and its
	// fallbacks drop the excluded ones.
	again, err := agent.Exclude(excluded)
	if err != nil || again.Harness != agent.Harness || again.Model != agent.Model {
		return "", "", harness.Agent{}, fmt.Errorf("%s: MACHINIST_HARNESS %s (model %q) is excluded", harness.ExcludeEnv, agent.Harness, agent.Model)
	}
	agent = again
	header := fmt.Sprintf("You are working in a clone of %s on branch %s.",
		os.Getenv("MACHINIST_REPO"), os.Getenv("MACHINIST_BRANCH"))
	if baseBranch := os.Getenv("MACHINIST_BASE_BRANCH"); baseBranch != "" {
		baseRef := os.Getenv("MACHINIST_BASE_REF")
		if baseRef == "" {
			baseRef = protocol.BaseRef(baseBranch)
		}
		header += fmt.Sprintf("\nThe target base branch is %s (base ref: %s).", baseBranch, baseRef)
	}
	header += fmt.Sprintf("\nThe control directory is %s. Files named below without a path are there.", control)
	parts := []string{header}
	if rules, err := os.ReadFile(filepath.Join(control, "prompts", "rules.md")); err == nil && strings.TrimSpace(string(rules)) != "" {
		parts = append(parts, strings.TrimSpace(string(rules)))
	}
	parts = append(parts, agent.Prompt)
	prompt, err := os.ReadFile(filepath.Join(control, protocol.PromptFile))
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("read the job's prompt: %w", err)
	}
	return strings.Join(parts, "\n\n"), string(prompt), agent, nil
}
