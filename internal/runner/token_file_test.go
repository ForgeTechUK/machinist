package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/githubauth"
)

// A step that outlives one token still reaches GitHub: while it runs, the
// runner keeps the token file fresh, and the gh on the step's PATH and git's
// credential helper read it on every call.
func TestALongStepSeesTheTokenRefreshedWhileItRuns(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf 'gh sees %s\\n' \"$GH_TOKEN\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tokenRefreshEvery = 50 * time.Millisecond
	t.Cleanup(func() { tokenRefreshEvery = 30 * time.Minute })

	request := stepsRequest(Step{Name: "long", Run: `
gh > "$MACHINIST_DIR/../before"
sleep 0.4
gh > "$MACHINIST_DIR/../after"
printf 'protocol=https\nhost=github.com\npath=owner/repo\n\n' | git credential fill > "$MACHINIST_DIR/../git"
`})
	request.GitHubToken = "first"
	var calls atomic.Int32
	request.RefreshToken = func(context.Context) (string, error) {
		return fmt.Sprintf("fresh-%d", calls.Add(1)), nil
	}
	root := t.TempDir()
	workspace, err := PrepareWorkspace(WorkspaceOptions{Request: request, Root: root, GitHubToken: "first",
		Environment: []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}, Home: filepath.Join(root, "home")})
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	result := RunSteps(t.Context(), request, workspace, data)
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	read := func(name string) string {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(workspace.Control), name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(body))
	}
	if got := read("before"); got != "gh sees fresh-1" {
		t.Fatalf("first gh call: %q", got)
	}
	after := read("after")
	if !strings.HasPrefix(after, "gh sees fresh-") || after == "gh sees fresh-1" {
		t.Fatalf("a gh call after a refresh still saw %q", after)
	}
	if git := read("git"); !strings.Contains(git, "password=fresh-") || strings.Contains(git, "password=first") {
		t.Fatalf("git credential fill = %q", git)
	}
	file := filepath.Join(data, "runs", request.RunID, "github-token")
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file %v, %v", info, err)
	}
	if strings.HasPrefix(file, workspace.Control) {
		t.Fatal("the token file is inside the control directory, where a checkpoint would carry it")
	}
}

// Without a token the control plane can refresh, nothing changes: steps use
// GH_TOKEN as before.
func TestNoRefreshNoTokenFile(t *testing.T) {
	request := stepsRequest(Step{Name: "one", Run: `test -z "$MACHINIST_GITHUB_TOKEN_FILE"`})
	result, _ := run(t, request)
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
}

func TestTheCredentialHelperFallsBackToGH_TOKEN(t *testing.T) {
	env, err := githubauth.GitHubEnvironment("from-env", "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "credential", "fill")
	cmd.Env = append(append(os.Environ(), env...), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", TokenFileEnv+"=/nonexistent")
	cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=owner/repo\n\n")
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), "password=from-env") {
		t.Fatalf("git credential fill = %q, %v", out, err)
	}
}
