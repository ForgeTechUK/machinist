package protocol

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
)

var validControlFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidControlFileName reports whether name is a safe single-segment filename
// inside $MACHINIST_DIR (no slashes, no leading dot, no path traversal).
func ValidControlFileName(name string) bool { return validControlFileName.MatchString(name) }

// StepsHarness is the one kind of run: a preset's steps. A runner that does not
// offer it is an older runner that cannot run steps.
const StepsHarness = "steps"

// PollRequest offers the harnesses this runner can run. Kind and Slots say
// where it runs and how many runs it does at once, for the fleet page.
type PollRequest struct {
	// Harnesses is "steps" and, when Probed, every agent harness the runner
	// found installed, such as "claude".
	Harnesses []string `json:"harnesses"`
	// Labels are optional host tags configured on this runner (e.g. macos, gpu).
	Labels []string `json:"labels,omitempty"`
	// Probed says the runner looked for its harnesses. The control plane then
	// gives it only jobs whose agents it can run. A runner that did not look,
	// such as a Kubernetes runner or one from before this, takes any job.
	Probed bool   `json:"probed,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Slots  int    `json:"slots,omitempty"`
	// Hold is why the runner is not taking work now, such as a full disk.
	// The control plane gives a runner that holds no run, and shows the reason.
	Hold string `json:"hold,omitempty"`
	// Out names the harnesses out of credit on this runner's machine, with
	// when each comes back.
	Out map[string]time.Time `json:"out,omitempty"`
	// Reduced is the slots the runner takes work for while the harnesses its
	// config names are all out, when it is running reduced now.
	Reduced int `json:"reduced,omitempty"`
}

type HeartbeatResponse struct {
	Cancel bool `json:"cancel"`
	// Park asks the run to stop at the end of the step it is running: the
	// fleet is paused for a deploy. The run ends after that step with the
	// state the step saved, and its job resumes from the next step once the
	// fleet takes work again.
	Park bool `json:"park,omitempty"`
	// Turbo says turbo mode is on: steps that start from now run on Sonnet
	// where they would have run on pi.
	Turbo bool `json:"turbo,omitempty"`
	// SkipAgy says a person switched Antigravity off: agents that start from
	// now run on their next choice, as when it is out of credit.
	SkipAgy bool `json:"skip_agy,omitempty"`
}

// Completion ends a run. Error says why a run has no report. Patch is the
// change a step saved when it could not push it, so it can be recovered
// without running the job again.
type Completion struct {
	State  string        `json:"state"`
	Report *Report       `json:"report,omitempty"`
	Tokens *int64        `json:"tokens,omitempty"`
	Cost   *float64      `json:"cost,omitempty"`
	Error  string        `json:"error,omitempty"`
	Stages []StageResult `json:"stages,omitempty"`
	Patch  []byte        `json:"patch,omitempty"`
	// Ship asks the control plane to see the job's pull request through its
	// checks, and to merge it when Ship allows. The runner is free once the
	// run ends, so no runner waits on CI.
	Ship *Ship `json:"ship,omitempty"`
	// FailedStep names the step that failed or timed out, when any.
	FailedStep string `json:"failed_step,omitempty"`
	// GateStep names the gate step that paused the run, when State is waiting.
	GateStep string `json:"gate_step,omitempty"`
	// GateDetails holds the optional details file body read at a gate step.
	GateDetails string `json:"gate_details,omitempty"`
	// Checkpoint carries workspace commits, uncommitted changes and control
	// files saved when a step after checkout fails or pauses at a gate, so the
	// job can resume from a later step.
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	// Triggers lists downstream presets recorded by trigger steps during the run.
	Triggers []TriggerRequest `json:"triggers,omitempty"`
	// Backlog is what a succeeded run left in BacklogFile: work waiting to
	// become jobs, for the jobs board's Blocked and Queued columns.
	Backlog json.RawMessage `json:"backlog,omitempty"`
	// Doctor is what a failed run's on_failure hook left in DoctorFile: its
	// diagnosis and the action it asks for (a JSON object).
	Doctor json.RawMessage `json:"doctor,omitempty"`
}

// TriggerRequest records a downstream preset triggered by a trigger step during
// a run. The control plane creates the linked child job when the run completes
// or pauses at a gate, so sandboxed runners never call the API mid-run.
type TriggerRequest struct {
	Step   string            `json:"step"`
	Preset string            `json:"preset"`
	Vars   map[string]string `json:"vars,omitempty"`
}

// StepCheckpointFile is where a run keeps the checkpoint taken after its last
// step that succeeded, in its run directory (never the control directory,
// so no step or agent writes it). The runner sends it to the control plane,
// and a run interrupted later resumes from the step it names.
const StepCheckpointFile = "step-checkpoint.json"

// SaveStepFile, in the control directory, is how a long step asks for a
// checkpoint part way: it writes the file and waits until Machinist has
// taken it away. A run interrupted later resumes in that step, from there.
// SaveStepEnv holds its path. The name starts with a dot, so a checkpoint
// never keeps it.
const (
	SaveStepFile = ".save-step"
	SaveStepEnv  = "MACHINIST_SAVE_STEP"
)

// ParkFile, in a run's directory, asks the run to stop before its next step,
// or in a step that has just asked for a checkpoint (SaveStepFile).
// The runner writes it while the control plane's heartbeat says park, and
// removes it when it no longer does.
const ParkFile = "park"

// PromptFile is the job's log as the run was given it: its request and every
// reply so far. Each agent of the run reads it.
const PromptFile = "prompt.md"

// CheckpointSkipFiles are the control files a checkpoint leaves out: what
// Machinist itself writes for one run (the prompt, a step's usage, the
// hand-over and finish files, the on_failure hook's input and output, the
// backlog, the saved patch and a resume call's payload). A rerun's prompt
// holds the replies made since the checkpoint, so an old one must never
// replace it. Everything else in $MACHINIST_DIR, in any folder, is the job's
// state and is checkpointed whole, so a step resumed later sees every file the
// steps before it left, whatever the pipeline names them.
var CheckpointSkipFiles = []string{
	PromptFile, "usage.json", ShipFile, FinishFile, FailureFile, DoctorFile, BacklogFile, PatchFile, ResumeFile,
}

// FactoryDirs are the control folders Machinist fills from the deployed
// factory before every run (its agents, prompts and scripts). They are code,
// not the job's state: a checkpoint never keeps them, and a restore never
// writes over them, so a resumed step runs the factory that is live now and
// not the one the job started on.
var FactoryDirs = []string{"agents", "prompts", "scripts"}

// IsFactoryFile reports whether a control file name (slash-separated) is in
// one of FactoryDirs.
func IsFactoryFile(name string) bool {
	dir, _, nested := strings.Cut(name, "/")
	return nested && slices.Contains(FactoryDirs, dir)
}

// CheckpointLogTail is how much of a log (*.log) a checkpoint keeps: its last
// part, marked, so a long log doesn't crowd out the state. Any other file is
// kept whole, and a checkpoint that would pass MaxCheckpointBytes, packed, fails loudly.
const CheckpointLogTail = MaxControlFileBytes

// CheckpointLogCut starts a log the checkpoint kept only the end of.
const CheckpointLogCut = "[machinist: the checkpoint kept the end of this log]\n"

// ValidControlFilePath reports whether name is a safe relative path inside
// $MACHINIST_DIR: slash-separated segments that are each a valid control
// file name.
func ValidControlFilePath(name string) bool {
	if name == "" {
		return false
	}
	for _, segment := range strings.Split(name, "/") {
		if !ValidControlFileName(segment) {
			return false
		}
	}
	return true
}

// Checkpoint is the workspace state saved when a step after checkout fails or
// pauses at a gate, bounded to MaxCheckpointBytes in total payload size, with its
// control files gzipped (checkpoint_json.go).
type Checkpoint struct {
	FailedStep   string            `json:"failed_step"`
	HeadSHA      string            `json:"head_sha,omitempty"`
	BaseRef      string            `json:"base_ref,omitempty"`
	BaseSHA      string            `json:"base_sha,omitempty"`
	Patch        []byte            `json:"patch,omitempty"`
	Worktree     []byte            `json:"worktree,omitempty"`
	ControlFiles map[string]string `json:"control_files,omitempty"`
}

// SizeBytes returns the payload size of the checkpoint as it travels: its
// control files count packed (checkpoint_json.go). Control files that
// unpack to more than MaxCheckpointControlBytes, or can't be packed, count
// as too large.
func (c *Checkpoint) SizeBytes() int {
	if c == nil {
		return 0
	}
	total := len(c.FailedStep) + len(c.HeadSHA) + len(c.BaseRef) + len(c.BaseSHA) + len(c.Patch) + len(c.Worktree)
	unpacked := 0
	for name, body := range c.ControlFiles {
		unpacked += len(name) + len(body)
	}
	if unpacked > MaxCheckpointControlBytes {
		return total + unpacked
	}
	packed, err := packControlFiles(c.ControlFiles)
	if err != nil {
		return total + unpacked
	}
	return total + len(packed)
}

// ShipFile is where machinist merge leaves the Ship for the control plane, in
// the control directory.
const ShipFile = "ship.json"

// FinishFile, left by a step that succeeded, ends the run there as
// succeeded: the steps after it are skipped, and its text is the summary.
const FinishFile = "finish.md"

// ResumeFile is where a run resumed from a gate by the control plane's resume
// call finds the JSON payload the call gave. Only the runs of that resume have
// it; a checkpoint never keeps it.
const ResumeFile = "resume.json"

// FailureFile is what the runner writes in the control directory before a
// pipeline's on_failure hook runs: the failed step, its error and summary.
const FailureFile = "failure.json"

// DoctorFile is where an on_failure hook leaves its diagnosis and the action
// it asks the control plane for (a JSON object). At most MaxControlFileBytes.
const DoctorFile = "doctor.json"

// BacklogFile is where a step leaves the work waiting to become jobs (a JSON
// object with "queued" and "blocked" lists), for the jobs board. At most
// MaxBacklogBytes.
const BacklogFile = "backlog.json"

// Ship is what the merge step found, which decides whether the control plane
// may merge the pull request once its checks pass. The control plane also
// requires github.auto_merge, whatever a step says.
type Ship struct {
	// Verdict is the verdict in review.json, or empty when there was none.
	Verdict string `json:"verdict,omitempty"`
	// WithoutReview means the preset has no review step, so no verdict is
	// needed.
	WithoutReview bool `json:"without_review,omitempty"`
	// Hold says why the pull request must stay open, such as an invalid
	// review.json. Its checks are still watched, so a failed one fails the job.
	Hold string `json:"hold,omitempty"`
	// Head is the pull request's head commit when the step ran, after the
	// review. Only that commit, or one the control plane's own branch update
	// made from it, may merge.
	Head string `json:"head,omitempty"`
	// MergeGateDecision, MergeGateRisk and MergeGateReason carry the judgment
	// from merge-gate.json when the merge-gate step produced a valid verdict.
	MergeGateDecision string `json:"merge_gate_decision,omitempty"`
	MergeGateRisk     string `json:"merge_gate_risk,omitempty"`
	MergeGateReason   string `json:"merge_gate_reason,omitempty"`
}

const (
	// PatchFile is where a step leaves the job's change, in the control
	// directory, when it could not push it. machinist push writes it.
	PatchFile = "change.patch"
	// MaxPatchBytes caps a saved patch (change.patch). A larger one is not kept.
	MaxPatchBytes = 4 << 20
	// MaxCheckpointBytes caps a checkpoint: its commits, its uncommitted diff
	// and its packed control files together. It is its own limit, well above
	// a patch's: a big job (#3929, 49 review findings over three revise
	// batches) passed 4 MiB just when it most needed to resume, and a job that
	// can't checkpoint throws its work away (Martyn, 13 Dec).
	MaxCheckpointBytes = 64 << 20
	// MaxCheckpointWireBytes bounds a body that carries a checkpoint: base64
	// grows it by a third, with room for the rest of the body.
	MaxCheckpointWireBytes = 2 * MaxCheckpointBytes
	// MaxControlFileBytes caps a single control file read from $MACHINIST_DIR
	// (such as result.md or a gate's details file).
	MaxControlFileBytes = 64 << 10
	// MaxBacklogBytes caps BacklogFile, which lists every open ticket the
	// factory could build: from 14 Dec, with 156 for a person, it passed
	// MaxControlFileBytes and the board kept a day-old backlog (Martyn,
	// 15 Dec: 1 MiB).
	MaxBacklogBytes = 1 << 20
)

// GitHubToken is a new token for a run's repository, for a runner whose run
// outlasts the one it started with.
type GitHubToken struct {
	Token string `json:"token"`
}

// StageSkipped is the state of a stage that never ran, because an earlier
// stage ended the run or was skipped when resuming from a checkpoint.
// StageWaiting is the state of a gate stage that paused the run for approval.
const (
	StageSkipped        = "skipped"
	StageWaiting        = "waiting"
	StageOutcomeResumed = "resumed"
)

// StageResult is what one stage of a run produced. State is a runner state or
// StageSkipped. Outcome is the report outcome of an agent stage.
type StageResult struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	State   string   `json:"state"`
	Outcome string   `json:"outcome,omitempty"`
	Tokens  *int64   `json:"tokens,omitempty"`
	Cost    *float64 `json:"cost,omitempty"`
	// CostUnknown is true when an agent in the step reports no cost, so Cost,
	// when set, is only part of what the step spent.
	CostUnknown    bool   `json:"cost_unknown,omitempty"`
	DurationMillis int64  `json:"duration_millis,omitempty"`
	Error          string `json:"error,omitempty"`
	// Agents are the factory agents the step ran, in order.
	Agents []Agent `json:"agents,omitempty"`
	// CreditPool is the model credit pool the step parked to wait for, if it
	// did.
	CreditPool string `json:"credit_pool,omitempty"`
}

// Agent names one of the factory's agents and what runs it. Model is empty
// when the agent uses its harness's default.
type Agent struct {
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Model   string `json:"model,omitempty"`
	// Tokens and Cost are what this agent's own invocation spent, from its
	// harness's usage, beside the stage totals. Nil when it reported none.
	Tokens *int64   `json:"tokens,omitempty"`
	Cost   *float64 `json:"cost,omitempty"`
}

// Totals adds up the tokens and cost the stages reported. It returns nil for
// each that no stage reported.
func Totals(stages []StageResult) (*int64, *float64) {
	var tokens *int64
	var cost *float64
	for _, stage := range stages {
		if stage.Tokens != nil {
			if tokens == nil {
				tokens = new(int64)
			}
			*tokens += *stage.Tokens
		}
		if stage.Cost != nil {
			if cost == nil {
				cost = new(float64)
			}
			*cost += *stage.Cost
		}
	}
	return tokens, cost
}
