package agentrunner

import (
	"os"
	"os/exec"
	"path/filepath"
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

func TestMirrorUpdateFailsOnUnreachableRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	m := &mirrors{dir: t.TempDir()}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	if _, err := m.update(t.Context(), "bad name", "secret"); err == nil {
		t.Fatal("update of a bad repository succeeded")
	}
}
