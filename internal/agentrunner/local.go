package agentrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/dockerguard"
	"github.com/owainlewis/machinist/internal/runner"
)

// The only variables a step inherits from the runner, besides the runner's env.
var environmentAllowlist = []string{"PATH", "LANG", "TMPDIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS"}

// A login run keeps the OS user's identity, so a tool can find its login.
var loginAllowlist = []string{"USER", "LOGNAME"}

// Local runs each step as a process on this machine, in a private directory.
type Local struct {
	config config.Runner
	getenv func(string) string
	// active holds the runs running here, for the rootless Docker janitor.
	active sync.Map
	// janitorEvery is how often the janitor looks for ended runs' Docker.
	janitorEvery time.Duration
	// mirrors is the runner's local git mirrors; nil when it keeps none.
	mirrors *mirrors
}

// NewLocal checks that every variable this runner passes to steps is set.
// GH_TOKEN is optional: a control plane with a GitHub App sends each run a
// token of its own.
func NewLocal(runnerConfig config.Runner) (*Local, error) {
	local := &Local{config: runnerConfig, getenv: os.Getenv}
	if runnerConfig.GitMirrors != "" {
		local.mirrors = &mirrors{dir: runnerConfig.GitMirrors}
	}
	for _, name := range runnerConfig.Env {
		if local.getenv(name) == "" {
			return nil, fmt.Errorf("env: %s is not set; export %s, remove it from env in runner.yaml, or set env: [] and login: true in runner.yaml to use a local CLI login", name, name)
		}
	}
	return local, nil
}

func (l *Local) environment(names []string) []string {
	environment := []string{}
	for _, name := range names {
		if value := l.getenv(name); value != "" {
			environment = append(environment, name+"="+value)
		}
	}
	return environment
}

func (l *Local) workspaceOptions(request runner.RunRequest, root string) (runner.WorkspaceOptions, error) {
	token, err := runner.RunToken(request, l.getenv("GH_TOKEN"))
	if err != nil {
		return runner.WorkspaceOptions{}, err
	}
	options := runner.WorkspaceOptions{Request: request, Root: root, GitHubToken: token, Home: filepath.Join(root, "home")}
	options.Environment = append(l.environment(environmentAllowlist), l.environment(l.config.Env)...)
	if l.config.Login {
		options.Environment = append(options.Environment, l.environment(loginAllowlist)...)
		home, err := os.UserHomeDir()
		if err != nil {
			return options, fmt.Errorf("find user home directory: %w", err)
		}
		options.Home = home
	}
	return options, nil
}

// Execute prepares an empty workspace, runs the steps and removes the
// workspace and private home, including anything a step wrote there.
func (l *Local) Execute(ctx context.Context, request runner.RunRequest) runner.RunResult {
	failure := func(err error) runner.RunResult {
		state := runner.StateFailed
		if ctx.Err() != nil {
			state = runner.StateCancelled
		}
		return runner.RunResult{State: state, Error: err.Error()}
	}
	if !runner.ValidRunID(request.RunID) {
		return failure(fmt.Errorf("invalid run ID %q", request.RunID))
	}
	root := filepath.Join(l.config.DataDirectory, "work", request.RunID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return failure(err)
	}
	defer os.RemoveAll(root)
	options, err := l.workspaceOptions(request, root)
	if err != nil {
		return failure(err)
	}
	if l.mirrors != nil {
		// A mirror that can't be fetched only costs the speed-up.
		token, _ := runner.RunToken(request, l.getenv("GH_TOKEN"))
		if path, err := l.mirrors.update(ctx, request.Repository, token); err != nil {
			fmt.Fprintf(os.Stderr, "machinist: %v\n", err)
		} else {
			options.Environment = append(options.Environment, MirrorEnv+"="+path)
		}
	}
	workspace, err := runner.PrepareWorkspace(options)
	if err != nil {
		return failure(err)
	}
	if l.config.DockerGuard.RootlessMode() {
		l.active.Store(request.RunID, true)
		defer l.active.Delete(request.RunID)
		daemon, err := l.config.DockerGuard.Rootless.Start(ctx, filepath.Join(root, "docker"), request.RunID)
		if err != nil {
			return failure(err)
		}
		// Stop before root is removed: the daemon's files belong to the
		// run's mapped users, which only Stop can delete.
		defer daemon.Stop()
		workspace.Environment = append(workspace.Environment,
			"DOCKER_HOST=unix://"+daemon.Socket,
			"TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE="+daemon.Socket,
			// The run's Docker is its own: steps need no lock or clean-up
			// for other jobs' sake.
			"MACHINIST_DOCKER_OWN=1")
	} else if l.config.DockerGuard.Enabled {
		// The guard's socket path must fit a unix socket's 107 bytes.
		socket := filepath.Join(root, "docker.sock")
		if len(socket) > 100 {
			socket = filepath.Join(os.TempDir(), "machinist-docker-"+request.RunID+".sock")
		}
		guard, err := dockerguard.Start(l.dockerSocket(), socket, request.RunID, l.runnerID())
		if err != nil {
			return failure(err)
		}
		defer func() {
			guard.Close()
			_ = os.Remove(socket)
			// However the run ended, nothing it created in Docker outlives it.
			sweep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()
			_, _ = dockerguard.Sweep(sweep, l.dockerSocket(), l.runnerID(), request.RunID)
		}()
		workspace.Environment = append(workspace.Environment,
			"DOCKER_HOST=unix://"+socket,
			// testcontainers' Ryuk mounts the socket it is told; it must be the
			// run's, so what Ryuk removes is checked too.
			"TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE="+socket)
	}
	return runner.RunSteps(ctx, request, workspace, l.config.DataDirectory)
}

func (l *Local) dockerSocket() string {
	if l.config.DockerGuard.Socket != "" {
		return l.config.DockerGuard.Socket
	}
	return dockerguard.DefaultSocket
}

// runnerID names this runner in Docker labels: its data directory, hashed,
// so two runners on one machine never sweep each other's work.
func (l *Local) runnerID() string {
	sum := sha256.Sum256([]byte(l.config.DataDirectory))
	return hex.EncodeToString(sum[:6])
}

// SweepOrphans removes what this runner's runs left in Docker before it
// stopped: at start, none of its runs is running.
// In rootless mode it also starts the janitor, which every few minutes stops
// the Docker of any run that is no longer running here, until ctx ends.
func (l *Local) SweepOrphans(ctx context.Context, log io.Writer) error {
	if l.config.DockerGuard.RootlessMode() {
		l.janitor(ctx, log)
		go func() {
			every := l.janitorEvery
			if every <= 0 {
				every = 5 * time.Minute
			}
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					l.janitor(ctx, log)
				}
			}
		}()
		return nil
	}
	if !l.config.DockerGuard.Enabled {
		return nil
	}
	removed, err := dockerguard.Sweep(ctx, l.dockerSocket(), l.runnerID(), "")
	if removed > 0 {
		fmt.Fprintf(log, "machinist: removed %d Docker object(s) left by this runner's earlier runs\n", removed)
	}
	return err
}

func (l *Local) janitor(ctx context.Context, log io.Writer) {
	work := filepath.Join(l.config.DataDirectory, "work")
	removed := l.config.DockerGuard.Rootless.Janitor(ctx, work, func(run string) bool {
		_, ok := l.active.Load(run)
		return ok
	})
	if len(removed) > 0 {
		fmt.Fprintf(log, "machinist: stopped the Docker of %d ended run(s)\n", len(removed))
	}
}
