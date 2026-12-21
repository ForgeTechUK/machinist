package dockerguard

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSystemd writes systemd-run and systemctl scripts that log their
// arguments, one call a line, and list units as units says.
func fakeSystemd(t *testing.T, units string) (Rootless, string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho \""+name+" $*\" >> "+log+"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("systemd-run", "")
	write("systemctl", "case \"$*\" in *list-units*) printf '%s' '"+units+"';; esac\n")
	return Rootless{
		SystemdRun: filepath.Join(bin, "systemd-run"),
		Systemctl:  filepath.Join(bin, "systemctl"),
		Remove:     []string{"rm", "-rf"},
		Mirror:     "http://mirror:5000",
	}, log
}

func calls(t *testing.T, log string) string {
	t.Helper()
	data, _ := os.ReadFile(log)
	return string(data)
}

// shortDir is a temporary folder whose sockets fit a unix socket's path.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func serveDocker(t *testing.T, socket string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("OK"))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

func TestRootlessStartsTheRunsDaemonAsAUnitAndStopRemovesIt(t *testing.T) {
	rootless, log := fakeSystemd(t, "")
	dir := filepath.Join(shortDir(t), "docker")
	serveDocker(t, filepath.Join(dir, "d.sock"))

	daemon, err := rootless.Start(t.Context(), dir, "t_0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if daemon.Socket != filepath.Join(dir, "d.sock") {
		t.Fatalf("socket = %q", daemon.Socket)
	}
	started := calls(t, log)
	for _, want := range []string{"--user", "--unit=machinist-docker-t_0123456789abcdef", "RuntimeMaxSec=28800", "KillMode=control-group", "Delegate=cpu cpuset io memory pids",
		"dockerd-rootless.sh", "--data-root " + dir + "/data", "--host unix://" + dir + "/d.sock", "--registry-mirror http://mirror:5000", "mdx-456789abcdef"} {
		if !strings.Contains(started, want) {
			t.Fatalf("systemd-run got:\n%s\nwant %q", started, want)
		}
	}
	daemon.Stop()
	if !strings.Contains(calls(t, log), "systemctl --user stop machinist-docker-t_0123456789abcdef") {
		t.Fatalf("Stop ran:\n%s\nwant the unit stopped", calls(t, log))
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the daemon's folder is still there: %v", err)
	}
}

func TestRootlessStartFailsAndCleansUpWhenTheDaemonNeverAnswers(t *testing.T) {
	rootless, log := fakeSystemd(t, "")
	old := ready
	ready = 300 * time.Millisecond
	t.Cleanup(func() { ready = old })
	dir := filepath.Join(shortDir(t), "docker")

	if _, err := rootless.Start(t.Context(), dir, "t_dead"); err == nil || !strings.Contains(err.Error(), "journalctl --user -u machinist-docker-t_dead") {
		t.Fatalf("err = %v, want a pointer to the unit's journal", err)
	}
	if !strings.Contains(calls(t, log), "systemctl --user stop machinist-docker-t_dead") {
		t.Fatalf("calls:\n%s\nwant the unit stopped", calls(t, log))
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the daemon's folder is still there: %v", err)
	}
}

func TestRootlessRefusesABadRunID(t *testing.T) {
	rootless, _ := fakeSystemd(t, "")
	if _, err := rootless.Start(t.Context(), t.TempDir(), "../x y"); err == nil {
		t.Fatal("Start took a run ID with a slash and a space")
	}
}

func TestJanitorStopsEndedRunsDockerAndLeavesRunningOnes(t *testing.T) {
	units := "machinist-docker-t_ended.service loaded active running machinist-docker-t_ended.service\n" +
		"machinist-docker-t_running.service loaded active running machinist-docker-t_running.service\n"
	rootless, log := fakeSystemd(t, units)
	work := t.TempDir()
	for _, run := range []string{"t_ended", "t_running", "t_folder"} {
		if err := os.MkdirAll(filepath.Join(work, run, "docker", "data"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	removed := rootless.Janitor(t.Context(), work, func(run string) bool { return run == "t_running" })
	if strings.Join(removed, ",") != "t_ended,t_folder" {
		t.Fatalf("removed %v, want t_ended (a unit) and t_folder (a folder)", removed)
	}
	got := calls(t, log)
	if strings.Contains(got, "stop machinist-docker-t_running") {
		t.Fatalf("the janitor stopped a running run's Docker:\n%s", got)
	}
	for _, run := range []string{"t_ended", "t_folder"} {
		if !strings.Contains(got, "stop machinist-docker-"+run) {
			t.Fatalf("calls:\n%s\nwant %s stopped", got, run)
		}
		if _, err := os.Stat(filepath.Join(work, run, "docker")); !os.IsNotExist(err) {
			t.Fatalf("%s's Docker folder is still there", run)
		}
	}
	if _, err := os.Stat(filepath.Join(work, "t_running", "docker")); err != nil {
		t.Fatalf("the running run's Docker folder was removed: %v", err)
	}
}

func TestRootlessUpAndDownScriptsRunTheDaemon(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	socket := filepath.Join(shortDir(t), "docker.sock")
	serveDocker(t, socket)
	for name, body := range map[string]string{
		"up":   "echo starting\necho \"DOCKER_HOST=unix://" + socket + "\"\n",
		"down": "",
	} {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> " + log + "\n" + body
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rootless := Rootless{Up: []string{filepath.Join(bin, "up")}, Down: []string{filepath.Join(bin, "down")}, MaxRuntime: time.Hour}

	daemon, err := rootless.Start(t.Context(), t.TempDir(), "t_script")
	if err != nil {
		t.Fatal(err)
	}
	if daemon.Socket != socket {
		t.Fatalf("socket = %q, want %q from the script", daemon.Socket, socket)
	}
	daemon.Stop()
	if got := calls(t, log); got != "up t_script 3600\ndown t_script\n" {
		t.Fatalf("calls:\n%s", got)
	}
	if removed := rootless.Janitor(t.Context(), t.TempDir(), func(string) bool { return false }); removed != nil {
		t.Fatalf("Janitor removed %v; with scripts the machine runs its own", removed)
	}
}
