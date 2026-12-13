package agentrunner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

// stepCheckpointBudget is how long the runner keeps trying to send one step
// checkpoint before it waits for the next step's.
const stepCheckpointBudget = 2 * time.Minute

// streamStepCheckpoints sends the state the run saved after each step that
// succeeded (protocol.StepCheckpointFile) to the control plane, so a run
// that is interrupted later resumes from the step after it. A control plane
// it can't reach is retried with backoff; the run itself goes on either way.
func (d *Daemon) streamStepCheckpoints(ctx context.Context, runID string) func() {
	ctx, cancel := context.WithCancel(ctx)
	finished := make(chan struct{})
	path := filepath.Join(d.runDirectory(runID), protocol.StepCheckpointFile)
	go func() {
		defer close(finished)
		var sent time.Time
		ticker := time.NewTicker(d.eventInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			info, err := os.Stat(path)
			if err != nil || !info.ModTime().After(sent) {
				continue
			}
			if err := d.sendStepCheckpoint(ctx, runID); err != nil {
				if ctx.Err() == nil {
					fmt.Fprintf(d.log, "machinist: send the state after a step of run %s: %v\n", runID, err)
				}
				continue
			}
			sent = info.ModTime()
		}
	}()
	var once sync.Once
	return func() {
		once.Do(cancel)
		<-finished
	}
}

func (d *Daemon) sendStepCheckpoint(ctx context.Context, runID string) error {
	cp, err := runner.ReadStepCheckpoint(d.runDirectory(runID))
	if err != nil || cp == nil {
		return err
	}
	return d.retry(ctx, d.completionTimeout(), stepCheckpointBudget, func(call context.Context) error {
		// The run ending stops a send in flight too: its own completion
		// carries what the control plane needs from then on.
		call, cancel := context.WithCancel(call)
		defer context.AfterFunc(ctx, cancel)()
		defer cancel()
		return d.client.PostWithTimeout(call, d.completionTimeout(), "/api/v1/runs/"+runID+"/checkpoint", cp, nil)
	})
}
