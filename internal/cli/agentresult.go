package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/runner"
)

// AgentResultEnv names the file `machinist agent` writes its AgentResult to.
// The factory's scripts read it rather than the agent's stderr, so parking
// for credit is a field, not a sentence to match.
const AgentResultEnv = "MACHINIST_AGENT_RESULT"

// Outcomes of an agent run.
const (
	OutcomeDone   = "done"
	OutcomeFailed = "failed"
	OutcomeParked = "parked"
)

// AgentResult is how one `machinist agent` run ended.
type AgentResult struct {
	Agent   string    `json:"agent"`
	Outcome string    `json:"outcome"`
	Exit    int       `json:"exit"`
	Until   time.Time `json:"until,omitzero"`
	Error   string    `json:"error,omitempty"`
}

// Settle fills in the outcome and exit code from how the run ended. Until is
// set by the run itself when it parks.
func (result *AgentResult) Settle(err error) {
	switch {
	case err == nil:
		result.Outcome, result.Exit = OutcomeDone, 0
		result.Until = time.Time{}
		return
	case !result.Until.IsZero():
		result.Outcome, result.Exit = OutcomeParked, harness.CreditExitCode
	default:
		result.Outcome, result.Exit = OutcomeFailed, 1
		var outcome *runner.OutcomeError
		if errors.As(err, &outcome) && outcome.ExitCode != 0 {
			result.Exit = outcome.ExitCode
		}
	}
	result.Error = err.Error()
}

// Write puts the result at path whole: a reader sees the old file or the
// new one, never part of it.
func (result AgentResult) Write(path string) error {
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, writeErr := temp.Write(append(body, '\n'))
	closeErr := temp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	return os.Rename(temp.Name(), path)
}
