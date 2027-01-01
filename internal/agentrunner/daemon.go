package agentrunner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

const (
	callTimeout              = defaultRequestTimeout
	completeTimeout          = completeRequestTimeout
	defaultRetryInterval     = 2 * time.Second
	defaultRetryMaxBackoff   = 30 * time.Second
	defaultRetryTimeout      = 5 * time.Minute
	defaultEventRetryTimeout = 30 * time.Second
)

// Daemon polls the control plane and runs what it is given, one run per slot.
type Daemon struct {
	config            config.Runner
	client            *Client
	executor          Executor
	log               io.Writer
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	eventInterval     time.Duration
	retryInterval     time.Duration
	retryMaxBackoff   time.Duration
	retryTimeout      time.Duration
	retryMaxAttempts  int
	completeTimeout   time.Duration
	// maxBackoff caps the wait between polls while the control plane
	// rejects the runner's token.
	maxBackoff time.Duration
	// rejected is set while the control plane rejects the runner's token, so
	// the slots explain it once rather than on every poll.
	rejected atomic.Bool
	// installed is the harnesses a local runner found on PATH at start, or
	// nil when it did not look.
	installed []string
	// busy counts the slots running work, for the reduced mode.
	busy atomic.Int32
	// free reports the space left where runs happen; tests replace it.
	free func(path string) (uint64, bool)
	// held is the reason the runner takes no work, so the log says so once
	// each way.
	held atomic.Value
	// stopping reports whether the runner was told to stop, which it was while
	// it still waits for its steps too. Run sets it before it serves a slot.
	stopping func() bool
	// running holds the id of each run going, so a stop can park them all.
	running sync.Map
	// drained is set once the drain limit stopped the runs still going.
	drained atomic.Bool
	// reduced is set while the runner takes work for config.Reduce.Slots
	// only, so the log says so once each way.
	reduced atomic.Bool
	// turbo is whether the control plane last said turbo mode is on.
	turbo atomic.Bool
}

type harnessProber interface {
	ProbeHarnesses(ctx context.Context) ([]string, error)
}

type orphanSweeper interface {
	SweepOrphans(ctx context.Context, log io.Writer) error
}

func NewDaemon(runnerConfig config.Runner, executor Executor, log io.Writer) (*Daemon, error) {
	token, err := runnerConfig.Token()
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = io.Discard
	}
	daemon := &Daemon{
		config:            runnerConfig,
		client:            NewClient(runnerConfig.ControlPlane, token),
		executor:          executor,
		log:               log,
		pollInterval:      2 * time.Second,
		heartbeatInterval: 30 * time.Second,
		eventInterval:     time.Second,
		retryInterval:     defaultRetryInterval,
		retryMaxBackoff:   defaultRetryMaxBackoff,
		retryTimeout:      defaultRetryTimeout,
		completeTimeout:   completeTimeout,
		maxBackoff:        time.Minute,
		free:              freeBytes,
	}
	// Steps on a local runner run the harnesses found on this PATH. A Docker
	// runner uses configured docker.harnesses or probes its image. A Kubernetes
	// runner's steps run in its cluster image, which it cannot see.
	switch {
	case runnerConfig.Kind() == "local":
		daemon.installed = harness.Installed(exec.LookPath)
	case runnerConfig.Docker != nil && len(runnerConfig.Docker.Harnesses) > 0:
		daemon.installed = append([]string(nil), runnerConfig.Docker.Harnesses...)
	default:
		if prober, ok := executor.(harnessProber); ok {
			found, probeErr := prober.ProbeHarnesses(context.Background())
			if probeErr != nil {
				fmt.Fprintf(log, "machinist: warning: could not probe harnesses: %v\n", probeErr)
			} else {
				daemon.installed = found
			}
		}
	}
	return daemon, nil
}

// InstalledHarnesses returns the harnesses discovered at startup and whether
// discovery ran. It returns (nil, false) for runners such as Kubernetes that
// cannot inspect their step environment.
func (d *Daemon) InstalledHarnesses() ([]string, bool) {
	if d.installed == nil {
		return nil, false
	}
	return append([]string(nil), d.installed...), true
}

// Run serves every slot until ctx ends. A slot polls only when it is free, so
// the number of slots is the concurrency limit.
func (d *Daemon) Run(ctx context.Context) error {
	if ctx.Err() == nil {
		if sweeper, ok := d.executor.(orphanSweeper); ok {
			if err := sweeper.SweepOrphans(ctx, d.log); err != nil && ctx.Err() == nil {
				fmt.Fprintf(d.log, "machinist: warning: could not sweep orphaned containers: %v\n", err)
			}
		}
	}
	d.stopping = func() bool { return ctx.Err() != nil }
	// ctx ending stops the claiming of runs. With a drain limit, the runs
	// already going get that long to finish before runCtx stops them.
	runCtx, stopRuns := context.WithCancel(ctx)
	if d.config.DrainTimeout > 0 {
		runCtx, stopRuns = context.WithCancel(context.WithoutCancel(ctx))
	}
	defer stopRuns()
	var slots sync.WaitGroup
	for range d.config.Slots {
		slots.Go(func() { d.serveSlot(ctx, runCtx) })
	}
	if d.config.DrainTimeout > 0 {
		finished := make(chan struct{})
		go func() {
			slots.Wait()
			close(finished)
		}()
		select {
		case <-finished:
		case <-ctx.Done():
			if d.busy.Load() > 0 {
				limit := ""
				if d.config.DrainTimeout != config.NoDrainLimit {
					limit = fmt.Sprintf(", for up to %s", d.config.DrainTimeout)
				}
				fmt.Fprintf(d.log, "machinist: stopping: each run stops at the end of the step it is on; waiting for those steps%s\n", limit)
			}
			d.running.Range(func(id, _ any) bool {
				d.setPark(id.(string), true)
				return true
			})
			timer := time.NewTimer(d.config.DrainTimeout)
			defer timer.Stop()
			select {
			case <-finished:
			case <-timer.C:
				d.drained.Store(true)
				fmt.Fprintf(d.log, "machinist: the drain limit of %s passed; stopping the steps still running, which resume on the next start\n", d.config.DrainTimeout)
				stopRuns()
				<-finished
			}
		}
		return nil
	}
	slots.Wait()
	return nil
}

// hold is why the runner takes no work now, or empty: not enough free disk
// where runs happen.
func (d *Daemon) hold() string {
	floor := uint64(d.config.MinFreeGB) << 30
	if floor == 0 || d.free == nil {
		return ""
	}
	free, ok := d.free(d.config.DataDirectory)
	if !ok || free >= floor {
		return ""
	}
	return fmt.Sprintf("not enough free disk: %.1f GB left, %d GB needed", float64(free)/(1<<30), d.config.MinFreeGB)
}

func (d *Daemon) serveSlot(ctx, runCtx context.Context) {
	wait := d.pollInterval
	for ctx.Err() == nil {
		var request runner.RunRequest
		out := harness.OutNow(os.Getenv(harness.SeatDirEnv))
		reducedTo := d.reducedSlots(out)
		// A slot counts as busy from before it polls, so slots polling at
		// once can't overshoot the reduced count.
		if !d.claimSlot(reducedTo) {
			sleep(ctx, d.pollInterval)
			continue
		}
		poll := protocol.PollRequest{
			Harnesses: append(d.config.Harnesses(), d.installed...),
			Labels:    d.config.Labels,
			Probed:    d.installed != nil,
			Kind:      d.config.Kind(),
			Slots:     d.config.Slots,
			Out:       out,
			Reduced:   reducedTo,
			Hold:      d.hold(),
		}
		if previous, _ := d.held.Swap(poll.Hold).(string); previous != poll.Hold {
			if poll.Hold != "" {
				fmt.Fprintf(d.log, "machinist: leaving runs queued: %s\n", poll.Hold)
			} else {
				fmt.Fprintln(d.log, "machinist: free disk is back; taking work again")
			}
		}
		err := d.client.Post(ctx, "/api/v1/runners/poll", poll, &request)
		if rejectedToken(err) {
			if ctx.Err() == nil && !d.rejected.Swap(true) {
				fmt.Fprintf(d.log, "machinist: the control plane at %s rejected this runner's token (HTTP 401). It may be a different Machinist on that address, or the token was revoked. Polling less often until it is accepted.\n", d.client.base)
			}
			wait = max(wait*2, d.pollInterval)
			if d.maxBackoff > 0 {
				wait = min(wait, d.maxBackoff)
			}
			d.busy.Add(-1)
			sleep(ctx, wait)
			continue
		}
		wait = d.pollInterval
		if err == nil && d.rejected.Swap(false) {
			fmt.Fprintf(d.log, "machinist: the control plane at %s accepted this runner's token again.\n", d.client.base)
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(d.log, "machinist: runner poll: %v\n", err)
		}
		if err != nil || request.RunID == "" {
			d.busy.Add(-1)
			sleep(ctx, d.pollInterval)
			continue
		}
		d.handle(runCtx, request)
		d.busy.Add(-1)
	}
}

// claimSlot counts this slot busy, unless limit (when above 0) slots are
// already busy.
func (d *Daemon) claimSlot(limit int) bool {
	for {
		busy := d.busy.Load()
		if limit > 0 && int(busy) >= limit {
			return false
		}
		if d.busy.CompareAndSwap(busy, busy+1) {
			return true
		}
	}
}

// reducedSlots is how many slots the runner takes work for now: the reduced
// count while every harness config.Reduce names is out of credit, or 0 for
// all of them.
func (d *Daemon) reducedSlots(out map[string]time.Time) int {
	reduce := d.config.Reduce
	allOut := reduce.Slots > 0 && len(reduce.WhenOut) > 0
	dir := os.Getenv(harness.SeatDirEnv)
	off := harness.Off(dir)
	for _, name := range reduce.WhenOut {
		if _, ok := out[name]; !ok && !slices.Contains(off, name) {
			allOut = false
		}
	}
	if allOut != d.reduced.Swap(allOut) {
		if allOut {
			fmt.Fprintf(d.log, "machinist: %s out of credit (%s); taking work for %d of %d slots until one comes back\n",
				strings.Join(reduce.WhenOut, " and "), harness.OutWhy(dir), reduce.Slots, d.config.Slots)
		} else {
			fmt.Fprintf(d.log, "machinist: credit is back; taking work for all %d slots\n", d.config.Slots)
		}
	}
	if allOut {
		return reduce.Slots
	}
	return 0
}

// rejectedToken reports whether the control plane refused the runner's token.
func rejectedToken(err error) bool {
	var response *ResponseError
	return errors.As(err, &response) && response.Status == http.StatusUnauthorized
}

func sleep(ctx context.Context, duration time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(duration):
	}
}

// handle runs one request. Reporting outlives ctx, so a stopping runner still
// tells the control plane what happened.
func (d *Daemon) handle(ctx context.Context, request runner.RunRequest) {
	d.running.Store(request.RunID, nil)
	defer d.running.Delete(request.RunID)
	d.setTurbo(request.Turbo)
	d.skipAgy(request.SkipAgy)
	request.TurboNow = d.turbo.Load
	runContext, stopRun := context.WithCancel(ctx)
	defer stopRun()
	leaseContext, stopLease := context.WithCancel(context.WithoutCancel(ctx))
	heartbeats := make(chan struct{})
	go func() {
		defer close(heartbeats)
		d.keepLease(leaseContext, request.RunID, stopRun)
	}()
	stopEvents := d.streamRunEvents(leaseContext, request.RunID)
	stopCheckpoints := d.streamStepCheckpoints(leaseContext, request.RunID)

	if request.GitHubToken != "" {
		request.RefreshToken = func(ctx context.Context) (string, error) {
			var reply protocol.GitHubToken
			err := d.client.Post(ctx, "/api/v1/runs/"+request.RunID+"/github-token", struct{}{}, &reply)
			return reply.Token, err
		}
	}
	result := d.executor.Execute(runContext, request)

	stopCheckpoints()
	stopEvents()
	if ctx.Err() != nil && d.drained.Load() && result.State == runner.StateCancelled || d.stopping() && endedByStop(result) {
		// The runner is stopping and its drain limit passed, or a signal to
		// the service terminated the step, which can come while the runner
		// still waits for its steps (ctx not ended): this step was cut
		// short, not failed. Leave the run to its lease, which expires and
		// resumes it from the state the last finished step saved.
		d.sendInterrupted(request.RunID)
	} else {
		if ctx.Err() != nil && result.State == runner.StateCancelled {
			// The runner is stopping and cut this run short. The control
			// plane resumes its job from the state the last finished step
			// saved, so make sure it has the latest before the report.
			if err := d.sendStepCheckpoint(context.WithoutCancel(ctx), request.RunID); err != nil {
				fmt.Fprintf(d.log, "machinist: send the state after a step of run %s: %v\n", request.RunID, err)
			}
		}
		d.report(ctx, request.RunID, result)
	}
	stopLease()
	<-heartbeats
	if err := os.RemoveAll(d.runDirectory(request.RunID)); err != nil {
		fmt.Fprintf(d.log, "machinist: remove run %s: %v\n", request.RunID, err)
	}
}

// endedByStop reports whether a failed result is the runner's own stop killing
// the step (SIGTERM, so exit 143 or a terminated process) rather than the
// step's failure.
func endedByStop(result runner.RunResult) bool {
	if result.State != runner.StateFailed {
		return false
	}
	for _, sign := range []string{"signal: terminated", "exit status 143", "exit code 143", "status 143"} {
		if strings.Contains(result.Error, sign) {
			return true
		}
	}
	return false
}

// keepLease renews the lease. It stops the agent when the control plane says so
// or no longer knows the run. A control plane it cannot reach changes nothing.
func (d *Daemon) keepLease(ctx context.Context, runID string, stopRun context.CancelFunc) {
	ticker := time.NewTicker(d.heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A stopping runner parks its runs even when the control plane is
			// down too, as in a deploy of both.
			if d.stopping() {
				d.setPark(runID, true)
			}
			var beat protocol.HeartbeatResponse
			call, cancel := context.WithTimeout(ctx, callTimeout)
			err := d.client.Post(call, "/api/v1/runs/"+runID+"/heartbeat", struct{}{}, &beat)
			cancel()
			var response *ResponseError
			if errors.As(err, &response) && response.Stopped() {
				stopRun()
			} else if err != nil && ctx.Err() == nil {
				fmt.Fprintf(d.log, "machinist: heartbeat run %s: %v\n", runID, err)
			} else if beat.Cancel {
				stopRun()
			} else if err == nil {
				d.setPark(runID, beat.Park || d.stopping())
				d.setTurbo(beat.Turbo)
				d.skipAgy(beat.SkipAgy)
			}
		}
	}
}

// sendInterrupted sends what an interrupted run has: its events and the
// state its last finished step saved. It reports no completion.
func (d *Daemon) sendInterrupted(runID string) {
	ctx := context.Background()
	if err := d.retry(ctx, callTimeout, min(d.retryBudget(), defaultEventRetryTimeout), func(call context.Context) error {
		return d.flushRunEvents(call, runID)
	}); err != nil {
		fmt.Fprintf(d.log, "machinist: send events for run %s: %v\n", runID, err)
	}
	if err := d.sendStepCheckpoint(ctx, runID); err != nil {
		fmt.Fprintf(d.log, "machinist: send the state after a step of run %s: %v\n", runID, err)
	}
}

func (d *Daemon) report(ctx context.Context, runID string, result runner.RunResult) {
	eventBudget := min(d.retryBudget(), defaultEventRetryTimeout)
	if err := d.retry(ctx, callTimeout, eventBudget, func(call context.Context) error {
		return d.flushRunEvents(call, runID)
	}); err != nil {
		fmt.Fprintf(d.log, "machinist: send events for run %s: %v\n", runID, err)
	}
	completion := protocol.Completion{
		State:       string(result.State),
		Report:      result.Report,
		Error:       result.Error,
		Stages:      result.Stages,
		Patch:       result.Patch,
		Ship:        result.Ship,
		FailedStep:  result.FailedStep,
		GateStep:    result.GateStep,
		GateDetails: result.GateDetails,
		Checkpoint:  result.Checkpoint,
		Triggers:    result.Triggers,
		Backlog:     result.Backlog,
		Doctor:      result.Doctor,
	}
	completion.Tokens, completion.Cost = protocol.Totals(result.Stages)
	attemptTimeout := d.completionTimeout()
	if err := d.retry(ctx, attemptTimeout, d.retryBudget(), func(call context.Context) error {
		return d.client.PostWithTimeout(call, attemptTimeout, "/api/v1/runs/"+runID+"/complete", completion, nil)
	}); err != nil {
		fmt.Fprintf(d.log, "machinist: report run %s: %v\n", runID, err)
	}
}

func (d *Daemon) completionTimeout() time.Duration {
	if d.completeTimeout > 0 {
		return d.completeTimeout
	}
	return completeTimeout
}

func (d *Daemon) retryInitialInterval() time.Duration {
	if d.retryInterval > 0 {
		return d.retryInterval
	}
	return defaultRetryInterval
}

func (d *Daemon) retryBackoffCap() time.Duration {
	if d.retryMaxBackoff > 0 {
		return d.retryMaxBackoff
	}
	return defaultRetryMaxBackoff
}

func (d *Daemon) retryBudget() time.Duration {
	if d.retryTimeout > 0 {
		return d.retryTimeout
	}
	return defaultRetryTimeout
}

// retry repeats work while the control plane is unreachable, using exponential
// backoff with jitter within totalBudget (and optional retryMaxAttempts). Once
// ctx has ended it makes at most one attempt and gives up so the lease can
// expire and the runner slot is freed.
func (d *Daemon) retry(ctx context.Context, attemptTimeout, totalBudget time.Duration, work func(context.Context) error) error {
	deadline := time.Now().Add(totalBudget)
	backoff := d.retryInitialInterval()
	maxBackoff := max(d.retryBackoffCap(), backoff)
	for attempt := 1; ; attempt++ {
		timeout := attemptTimeout
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		err := work(call)
		cancel()
		if err == nil || !retryable(err) || ctx.Err() != nil {
			return err
		}
		if d.retryMaxAttempts > 0 && attempt >= d.retryMaxAttempts {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		wait := jitteredBackoff(backoff)
		if wait >= remaining {
			return err
		}
		sleep(ctx, wait)
		if time.Until(deadline) <= 0 {
			return err
		}
		if backoff <= maxBackoff/2 {
			backoff *= 2
		} else {
			backoff = maxBackoff
		}
	}
}

// jitteredBackoff returns a duration in [backoff/2, backoff] to spread retries
// without collapsing delays to zero.
func jitteredBackoff(backoff time.Duration) time.Duration {
	if backoff <= 1 {
		return backoff
	}
	half := backoff / 2
	return half + time.Duration(rand.Int64N(int64(backoff-half)+1))
}

func retryable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var response *ResponseError
	if errors.As(err, &response) {
		return response.Retryable()
	}
	var network *url.Error
	return errors.As(err, &network)
}

// setTurbo keeps whether turbo mode is on, which every run's next step reads
// as it starts.
func (d *Daemon) setTurbo(on bool) {
	if d.turbo.Swap(on) == on {
		return
	}
	if on {
		fmt.Fprintln(d.log, "machinist: turbo mode is on; steps that start now run on Sonnet in the place of pi")
	} else {
		fmt.Fprintln(d.log, "machinist: turbo mode is off")
	}
}

// skipAgy keeps whether a person switched Antigravity off, for every agent that
// starts on the machine from now, in the steps already running too.
func (d *Daemon) skipAgy(off bool) {
	dir := os.Getenv(harness.SeatDirEnv)
	if off == slices.Contains(harness.Off(dir), harness.Antigravity) {
		return
	}
	if err := harness.SetOff(dir, harness.Antigravity, off); err != nil {
		fmt.Fprintf(d.log, "machinist: switch Antigravity (agy): %v\n", err)
		return
	}
	if off {
		fmt.Fprintln(d.log, "machinist: Antigravity (agy) is switched off; agents that start now run on their next choice")
	} else {
		fmt.Fprintln(d.log, "machinist: Antigravity (agy) is switched on again")
	}
}

// setPark asks the run to stop before its next step, or no longer, as the
// control plane's heartbeat says or because the runner is stopping
// (protocol.ParkFile).
func (d *Daemon) setPark(runID string, park bool) {
	path := filepath.Join(d.runDirectory(runID), protocol.ParkFile)
	if !park {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(d.log, "machinist: unpark run %s: %v\n", runID, err)
		}
		return
	}
	if _, err := os.Stat(path); err == nil {
		return
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		return // The run hasn't made its directory yet; the next beat parks it.
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		fmt.Fprintf(d.log, "machinist: park run %s: %v\n", runID, err)
	}
}
