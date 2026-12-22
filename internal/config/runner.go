package config

import (
	"errors"
	"fmt"
	"github.com/owainlewis/machinist/internal/dockerguard"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	defaultRunnerData  = StateDir + "/runner"
	defaultRunnerToken = StateDir + "/runner.token"
	// NoDrainLimit is the default DrainTimeout: a stopping runner waits for its
	// running steps however long they take, so a deploy cuts none short.
	// systemd's TimeoutStopSec must be as long (docs/runners.md).
	NoDrainLimit = time.Duration(math.MaxInt64)
	// DefaultMinFreeGB is the free space the runner keeps before it claims a run.
	DefaultMinFreeGB = 20
)

var (
	environmentName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	runnerLabelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// NormalizeLabels trims, lowercases, validates, deduplicates, and sorts runner
// or runs_on labels. Empty input returns nil.
func NormalizeLabels(labels []string) ([]string, error) {
	if len(labels) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(labels))
	normalized := make([]string, 0, len(labels))
	for _, raw := range labels {
		label := strings.ToLower(strings.TrimSpace(raw))
		if !runnerLabelPattern.MatchString(label) {
			return nil, fmt.Errorf("invalid label %q: must start with a letter or digit and contain only letters, digits, dots, hyphens and underscores", raw)
		}
		if _, ok := seen[label]; ok {
			continue
		}
		seen[label] = struct{}{}
		normalized = append(normalized, label)
	}
	slices.Sort(normalized)
	return normalized, nil
}

// Runner is the configuration of one machine or cluster that runs steps.
type Runner struct {
	Kubernetes *Kubernetes `yaml:"kubernetes"`
	Docker     *Docker     `yaml:"docker"`
	// Env names the variables passed from the runner's own environment to
	// every step, such as ANTHROPIC_API_KEY or LINEAR_API_KEY.
	Env []string `yaml:"env"`
	// Labels are optional host tags this runner advertises (e.g. macos, gpu, vpc)
	// so presets and jobs can target specific hosts with runs_on.
	Labels []string `yaml:"labels"`
	// Login gives steps the OS user's home, so a tool can use an existing login.
	Login         bool   `yaml:"login"`
	ControlPlane  string `yaml:"control_plane"`
	TokenFile     string `yaml:"token_file"`
	DataDirectory string `yaml:"data_directory"`
	Slots         int    `yaml:"slots"`
	// DrainTimeout limits how long a runner told to stop (SIGTERM) waits for
	// its running steps, while it claims no new run. A step still running then
	// is stopped, and its run resumes from that step on the next start. Default
	// no limit.
	DrainTimeout time.Duration `yaml:"drain_timeout"`
	// MinFreeGB is the free space the data directory's filesystem must have
	// for the runner to claim a run. Default 20.
	MinFreeGB int `yaml:"min_free_gb"`
	// Reduce lowers the slots the runner takes work for while every harness
	// it names is out of credit on this machine, so the free harness (such as
	// pi on a local GPU) isn't queued behind. Work already running carries on.
	Reduce Reduce `yaml:"reduce"`
	// DockerGuard gives each run its own Docker socket in front of the
	// machine's (dockerguard): a run may remove only what it created, and
	// the runner removes all of it when the run ends.
	DockerGuard DockerGuard `yaml:"docker_guard"`
	// GitMirrors is a directory where the runner keeps one bare mirror per
	// repository, fetched before each run and named to its steps in
	// MACHINIST_GIT_MIRROR, so runs that start together don't each fetch the
	// full history. Empty keeps no mirror.
	GitMirrors string `yaml:"git_mirrors"`
	configDir  string
}

func LoadRunner(path string) (Runner, error) {
	if path == "" {
		defaultPath, err := defaultConfigPath("runner.yaml")
		if err != nil {
			return Runner{}, err
		}
		path = defaultPath
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return Runner{}, fmt.Errorf("resolve runner config: %w", err)
	}
	runner := Runner{}
	if err := decodeFile(absPath, &runner); err != nil {
		return Runner{}, err
	}
	runner.configDir = filepath.Dir(absPath)
	return applyRunnerDefaults(runner)
}

// Token reads the bearer token this runner presents to the control plane.
func (r Runner) Token() (string, error) { return readToken(r.TokenFile) }

// Kind says where this runner's runs happen.
func (r Runner) Kind() string {
	if r.Kubernetes != nil {
		return "kubernetes"
	}
	if r.Docker != nil {
		if r.Docker.Runtime != "" {
			return fmt.Sprintf("docker (%s)", r.Docker.Runtime)
		}
		return "docker"
	}
	return "local"
}

// Harnesses lists what this runner runs: a preset's steps.
func (r Runner) Harnesses() []string { return []string{"steps"} }

// EffectiveEnv returns the deduplicated list of environment variable names
// forwarded from the runner host to steps, combining top-level env and
// docker.env when configured.
func (r Runner) EffectiveEnv() []string {
	if r.Docker == nil || len(r.Docker.Env) == 0 {
		return append([]string(nil), r.Env...)
	}
	seen := make(map[string]struct{}, len(r.Env)+len(r.Docker.Env))
	merged := make([]string, 0, len(r.Env)+len(r.Docker.Env))
	for _, list := range [][]string{r.Env, r.Docker.Env} {
		for _, name := range list {
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			merged = append(merged, name)
		}
	}
	return merged
}

func applyRunnerDefaults(runner Runner) (Runner, error) {
	address, err := url.Parse(runner.ControlPlane)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" {
		return Runner{}, errors.New("control_plane must be an http or https URL")
	}
	if runner.TokenFile == "" {
		runner.TokenFile = filepath.FromSlash(defaultRunnerToken)
	}
	runner.TokenFile, err = resolveConfigPath(runner.TokenFile, runner.configDir)
	if err != nil {
		return Runner{}, fmt.Errorf("resolve token_file: %w", err)
	}
	if runner.Slots == 0 {
		runner.Slots = 1
	}
	if runner.Slots < 0 {
		return Runner{}, errors.New("slots must be positive")
	}
	if runner.DrainTimeout < 0 {
		return Runner{}, errors.New("drain_timeout must not be negative")
	}
	if runner.DrainTimeout == 0 {
		runner.DrainTimeout = NoDrainLimit
	}
	if runner.MinFreeGB < 0 {
		return Runner{}, errors.New("min_free_gb must not be negative")
	}
	if runner.MinFreeGB == 0 {
		runner.MinFreeGB = DefaultMinFreeGB
	}
	if runner.Reduce.Slots < 0 || runner.Reduce.Slots > runner.Slots {
		return Runner{}, errors.New("reduce.slots must be between 1 and slots")
	}
	if runner.Reduce.Slots > 0 && len(runner.Reduce.WhenOut) == 0 {
		return Runner{}, errors.New("reduce.when_out must name the harnesses whose credit running out reduces the slots")
	}
	if mode := runner.DockerGuard.Mode; mode != "" && mode != "proxy" && mode != "rootless" {
		return Runner{}, fmt.Errorf("docker_guard.mode must be proxy or rootless, not %q", mode)
	}
	if runner.DataDirectory == "" {
		runner.DataDirectory = filepath.FromSlash(defaultRunnerData)
	}
	runner.DataDirectory, err = resolveConfigPath(runner.DataDirectory, runner.configDir)
	if err != nil {
		return Runner{}, fmt.Errorf("resolve data_directory: %w", err)
	}
	if runner.GitMirrors != "" {
		runner.GitMirrors, err = resolveConfigPath(runner.GitMirrors, runner.configDir)
		if err != nil {
			return Runner{}, fmt.Errorf("resolve git_mirrors: %w", err)
		}
	}
	for _, name := range runner.Env {
		if !environmentName.MatchString(name) {
			return Runner{}, fmt.Errorf("env: invalid environment variable name %q", name)
		}
	}
	runner.Labels, err = NormalizeLabels(runner.Labels)
	if err != nil {
		return Runner{}, fmt.Errorf("labels: %w", err)
	}
	if runner.Kubernetes != nil && runner.Docker != nil {
		return Runner{}, errors.New("cannot configure both docker and kubernetes")
	}
	if runner.Login && runner.Kubernetes != nil {
		return Runner{}, errors.New("login: Kubernetes runners do not support login")
	}
	if runner.Login && runner.Docker != nil {
		return Runner{}, errors.New("login: Docker runners do not support login")
	}
	if runner.Docker != nil {
		runner.Docker.applyDefaults()
		if err := runner.Docker.Validate(); err != nil {
			return Runner{}, err
		}
	}
	if runner.Kubernetes != nil && runner.Kubernetes.Kubeconfig != "" {
		runner.Kubernetes.Kubeconfig, err = resolveConfigPath(runner.Kubernetes.Kubeconfig, runner.configDir)
		if err != nil {
			return Runner{}, fmt.Errorf("resolve kubeconfig: %w", err)
		}
	}
	return runner, nil
}

// Reduce is a runner's reduced mode: Slots while every harness in WhenOut
// is out of credit (harness.MarkOut), such as {when_out: [claude, agy],
// slots: 2}.
type Reduce struct {
	WhenOut []string `yaml:"when_out"`
	Slots   int      `yaml:"slots"`
}

// DockerGuard turns on the per-run Docker. Mode "proxy" (the default) puts
// a guarded socket in front of the machine's Docker; Socket is that Docker,
// /var/run/docker.sock when empty. Mode "rootless" gives each run a rootless
// Docker daemon of its own, set up by Rootless.
type DockerGuard struct {
	Enabled  bool                 `yaml:"enabled"`
	Mode     string               `yaml:"mode"`
	Socket   string               `yaml:"socket"`
	Rootless dockerguard.Rootless `yaml:"rootless"`
}

// RootlessMode reports whether each run gets a Docker daemon of its own.
func (g DockerGuard) RootlessMode() bool { return g.Enabled && g.Mode == "rootless" }
