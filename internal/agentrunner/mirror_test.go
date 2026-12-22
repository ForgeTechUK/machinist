package agentrunner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMirrorPathRejectsBadNames(t *testing.T) {
	m := &mirrors{dir: "/m"}
	for _, bad := range []string{"", "x", "../a/b", "a/../b", "a/b/c", "a b/c"} {
		if got := m.path(bad); got != "" {
			t.Errorf("path(%q) = %q, want none", bad, got)
		}
	}
	if got, want := m.path("o/r.x"), filepath.Join("/m", "o__r.x.git"); got != want {
		t.Errorf("path = %q, want %q", got, want)
	}
}

func TestAMirrorFollowsItsRepositoryAndACloneBorrowsFromIt(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		command := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote := filepath.Join(root, "o", "r.git")
	git("init", "--quiet", "--initial-branch=main", remote)
	git("-C", remote, "commit", "--quiet", "--allow-empty", "-m", "one")

	m := &mirrors{dir: filepath.Join(root, "mirrors"), host: "file://" + root}
	path, err := m.update(t.Context(), "o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	git("-C", remote, "commit", "--quiet", "--allow-empty", "-m", "two")
	if _, err := m.update(t.Context(), "o/r", ""); err != nil {
		t.Fatal(err)
	}
	head := git("-C", remote, "rev-parse", "main")
	if got := git("-C", path, "rev-parse", "main"); got != head {
		t.Errorf("the mirror's main = %s, want the repository's %s", got, head)
	}

	clone := filepath.Join(root, "clone")
	git("clone", "--quiet", "--reference-if-able", path, "file://"+remote, clone)
	if got := git("-C", clone, "count-objects"); !strings.HasPrefix(got, "0 objects") {
		t.Errorf("the clone holds %s of its own, want every one borrowed from the mirror", got)
	}
}

func TestAFailedMirrorIsRemovedAndNamesNoToken(t *testing.T) {
	m := &mirrors{dir: t.TempDir(), host: "file:///secret-token"}
	path, err := m.update(t.Context(), "o/r", "secret-token")
	if err == nil {
		t.Fatalf("update of a missing repository gave %q", path)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Errorf("the error names the token: %v", err)
	}
	if _, err := os.Stat(m.path("o/r")); !os.IsNotExist(err) {
		t.Errorf("a half-made mirror was left: %v", err)
	}
	if _, err := m.update(t.Context(), "bad name", ""); err == nil {
		t.Error("update of a bad repository name succeeded")
	}
}
