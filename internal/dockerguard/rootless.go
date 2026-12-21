package dockerguard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Rootless gives each run a Docker daemon of its own: rootless dockerd,
// started as a transient systemd user unit, with its data in the run's
// directory. Every container, network, volume and image the run makes lives
// in that daemon only, so no run can see or remove another's. Stopping the
// unit stops every process in it; systemd stops it at MaxRuntime whatever
// happened to the run, and the janitor stops any whose run has ended.
//
// It needs, for the runner's user: rootless Docker's prerequisites (uidmap,
// subuid and subgid ranges, slirp4netns or pasta), dockerd-rootless.sh and
// rootlesskit on PATH, and lingering (loginctl enable-linger), so its
// systemd user manager runs without a login.
type Rootless struct {
	// Command starts dockerd; dockerd-rootless.sh when empty. The runner
	// adds the daemon's paths and Mirror.
	Command []string `yaml:"command"`
	// Mirror is a registry mirror the daemon pulls through, so a fresh
	// daemon's pulls are fast.
	Mirror string `yaml:"mirror"`
	// MaxRuntime is when systemd stops the daemon whatever happened to the
	// run; 8h when zero.
	MaxRuntime time.Duration `yaml:"max_runtime"`
	// Remove deletes the daemon's folder, whose files belong to the run's
	// mapped users; rootlesskit rm -rf when empty.
	Remove []string `yaml:"remove"`
	// Up and Down hand the daemon to the machine's own scripts instead:
	// Up <run> <max-runtime-seconds> starts it and prints its DOCKER_HOST
	// (unix://...) as its last line; Down <run> stops it and removes all of
	// it. The machine then runs its own janitor, so Janitor does nothing.
	Up   []string `yaml:"up"`
	Down []string `yaml:"down"`
	// SystemdRun and Systemctl are the programs, for tests.
	SystemdRun string `yaml:"-"`
	Systemctl  string `yaml:"-"`
}

// UnitPrefix starts the name of every run's Docker unit.
const UnitPrefix = "machinist-docker-"

// ready is how long a new daemon has to answer.
var ready = 90 * time.Second

func (r Rootless) systemdRun() string { return or(r.SystemdRun, "systemd-run") }
func (r Rootless) systemctl() string  { return or(r.Systemctl, "systemctl") }

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// Daemon is one run's Docker.
type Daemon struct {
	Socket string
	unit   string
	run    string
	dir    string
	exec   string
	r      Rootless
}

// Start runs the run's daemon with its data in dir and waits for it to
// answer. Stop it with Stop, however the run ends.
func (r Rootless) Start(ctx context.Context, dir, run string) (*Daemon, error) {
	if run == "" || strings.ContainsAny(run, "/ \t\n") {
		return nil, fmt.Errorf("dockerguard: bad run %q", run)
	}
	if len(r.Up) > 0 {
		return r.startScript(ctx, run)
	}
	d := &Daemon{
		Socket: socketIn(dir, run),
		unit:   UnitPrefix + run,
		run:    run,
		dir:    dir,
		// containerd's sockets live under the exec root and must fit a unix
		// socket's 107 bytes, so it is short and outside the run directory.
		exec: filepath.Join(os.TempDir(), "mdx-"+shortRun(run)),
		r:    r,
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		return nil, fmt.Errorf("dockerguard: %w", err)
	}
	command := r.Command
	if len(command) == 0 {
		command = []string{"dockerd-rootless.sh"}
	}
	maxRuntime := r.maxRuntime()
	args := []string{"--user", "--unit=" + d.unit, "--collect", "--quiet",
		fmt.Sprintf("--property=RuntimeMaxSec=%d", int(maxRuntime.Seconds())),
		"--property=KillMode=control-group",
		// Without delegated controllers the daemon's containers can't create
		// or join cgroups, as a test that limits a container needs.
		"--property=Delegate=cpu cpuset io memory pids", "--"}
	args = append(args, command...)
	args = append(args, "--data-root", filepath.Join(dir, "data"), "--exec-root", d.exec,
		"--pidfile", filepath.Join(dir, "dockerd.pid"), "--host", "unix://"+d.Socket)
	if r.Mirror != "" {
		args = append(args, "--registry-mirror", r.Mirror)
	}
	if output, err := exec.CommandContext(ctx, r.systemdRun(), args...).CombinedOutput(); err != nil {
		d.Stop()
		return nil, fmt.Errorf("dockerguard: start the run's Docker: %v: %s", err, bytes.TrimSpace(output))
	}
	if err := d.wait(ctx); err != nil {
		return nil, err
	}
	return d, nil
}

func (r Rootless) maxRuntime() time.Duration {
	if r.MaxRuntime <= 0 {
		return 8 * time.Hour
	}
	return r.MaxRuntime
}

func (r Rootless) startScript(ctx context.Context, run string) (*Daemon, error) {
	d := &Daemon{unit: UnitPrefix + run, run: run, r: r}
	args := append(append([]string{}, r.Up[1:]...), run, fmt.Sprint(int(r.maxRuntime().Seconds())))
	output, err := exec.CommandContext(ctx, r.Up[0], args...).Output()
	if err != nil {
		d.Stop()
		return nil, fmt.Errorf("dockerguard: start the run's Docker: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	host := strings.TrimPrefix(strings.TrimSpace(lines[len(lines)-1]), "DOCKER_HOST=")
	socket, ok := strings.CutPrefix(host, "unix://")
	if !ok || socket == "" {
		d.Stop()
		return nil, fmt.Errorf("dockerguard: %s printed %q, want DOCKER_HOST=unix://<socket> last", r.Up[0], host)
	}
	d.Socket = socket
	return d, d.wait(ctx)
}

// wait waits for the daemon to answer, and stops it if it doesn't.
func (d *Daemon) wait(ctx context.Context) error {
	deadline := time.Now().Add(ready)
	for {
		if ping(ctx, d.Socket) == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			d.Stop()
			return fmt.Errorf("dockerguard: the run's Docker didn't answer within %s (journalctl --user -u %s)", ready, d.unit)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func ping(ctx context.Context, socket string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return err
	}
	response, err := Client(socket).Do(request)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New(response.Status)
	}
	return nil
}

// Stop stops the daemon and every container in it, and removes its folder.
func (d *Daemon) Stop() {
	if d == nil {
		return
	}
	if len(d.r.Down) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = exec.CommandContext(ctx, d.r.Down[0], append(append([]string{}, d.r.Down[1:]...), d.run)...).Run()
		return
	}
	d.r.stop(d.unit, d.dir, d.exec)
}

func (r Rootless) stop(unit, dir, execRoot string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_ = exec.CommandContext(ctx, r.systemctl(), "--user", "stop", unit).Run()
	remove := r.Remove
	if len(remove) == 0 {
		remove = []string{"rootlesskit", "rm", "-rf"}
	}
	_ = os.Remove(socketIn(dir, strings.TrimPrefix(unit, UnitPrefix)))
	for _, path := range []string{dir, execRoot} {
		if path == "" {
			continue
		}
		// The daemon's files belong to the run's mapped users, which only a
		// command inside the same user namespace map can delete.
		_ = exec.CommandContext(ctx, remove[0], append(remove[1:], path)...).Run()
		_ = os.RemoveAll(path)
	}
}

// Janitor stops the Docker of every run that has ended: units named
// UnitPrefix<run>, and run folders <work>/<run>/docker, where active says
// whether a run is running here. It returns what it removed.
func (r Rootless) Janitor(ctx context.Context, work string, active func(run string) bool) []string {
	if len(r.Up) > 0 {
		return nil
	}
	var removed []string
	output, _ := exec.CommandContext(ctx, r.systemctl(), "--user", "list-units", "--all", "--plain", "--no-legend", UnitPrefix+"*").Output()
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		run, ok := strings.CutPrefix(strings.TrimSuffix(fields[0], ".service"), UnitPrefix)
		if !ok || run == "" || active(run) {
			continue
		}
		r.stop(UnitPrefix+run, filepath.Join(work, run, "docker"), filepath.Join(os.TempDir(), "mdx-"+shortRun(run)))
		removed = append(removed, run)
	}
	folders, _ := filepath.Glob(filepath.Join(work, "*", "docker"))
	for _, folder := range folders {
		run := filepath.Base(filepath.Dir(folder))
		if active(run) || contains(removed, run) {
			continue
		}
		r.stop(UnitPrefix+run, folder, filepath.Join(os.TempDir(), "mdx-"+shortRun(run)))
		removed = append(removed, run)
	}
	return removed
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// socketIn is the daemon's socket: in its folder, unless that path is too
// long for a unix socket.
func socketIn(dir, run string) string {
	socket := filepath.Join(dir, "d.sock")
	if len(socket) > 100 {
		socket = filepath.Join(os.TempDir(), "mdx-"+shortRun(run)+".sock")
	}
	return socket
}

// shortRun keeps the exec root's path short: the run ID's last 12 characters
// are its random part.
func shortRun(run string) string {
	if len(run) > 12 {
		return run[len(run)-12:]
	}
	return run
}
