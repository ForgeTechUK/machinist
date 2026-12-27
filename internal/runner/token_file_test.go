package runner

import (
	"context"
	"errors"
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

// shortTokenRetries makes the tries at a new token follow one another at once.
func shortTokenRetries(t *testing.T) {
	waits, every := tokenRetryWaits, tokenRetryEvery
	tokenRetryWaits, tokenRetryEvery = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}, time.Millisecond
	t.Cleanup(func() { tokenRetryWaits, tokenRetryEvery = waits, every })
}

// The step after a long one starts with the token the long one ended with
// when the control plane can't make another, not the one the long step
// started with hours before: Forge #5472's review ran for three hours, and
// its revise then began with GitHub refusing its token.
func TestAStepAfterALongOneNeverGoesBackToAnOlderToken(t *testing.T) {
	shortTokenRetries(t)
	tokenRefreshEvery = 50 * time.Millisecond
	t.Cleanup(func() { tokenRefreshEvery = 30 * time.Minute })
	request := stepsRequest(
		Step{Name: "review", Run: `
until [ "$(cat "$MACHINIST_GITHUB_TOKEN_FILE")" = fresh-3 ]; do sleep 0.02; done`},
		Step{Name: "revise", Run: `printf '%s %s %s' "$GH_TOKEN" "$GITHUB_TOKEN" "$(cat "$MACHINIST_GITHUB_TOKEN_FILE")" > "$MACHINIST_DIR/../revise"`},
	)
	request.GitHubToken = "first"
	var calls atomic.Int32
	request.RefreshToken = func(context.Context) (string, error) {
		if n := calls.Add(1); n <= 3 {
			return fmt.Sprintf("fresh-%d", n), nil
		}
		return "", errors.New("control plane unreachable")
	}
	result, workspace := run(t, request)
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(workspace.Control), "revise"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != "fresh-3 fresh-3 fresh-3" {
		t.Fatalf("revise saw %q, want the last token review was given", got)
	}
}

// One refusal is tried again before the step starts, and the run's log
// says it happened.
func TestAStepTriesAgainForANewToken(t *testing.T) {
	shortTokenRetries(t)
	request := stepsRequest(Step{Name: "one", Run: `printf '%s' "$GH_TOKEN" > "$MACHINIST_DIR/../one"`})
	request.GitHubToken = "first"
	var calls atomic.Int32
	request.RefreshToken = func(context.Context) (string, error) {
		if calls.Add(1) < 3 {
			return "", errors.New("control plane unreachable")
		}
		return "fresh", nil
	}
	root, data := t.TempDir(), t.TempDir()
	workspace, err := PrepareWorkspace(WorkspaceOptions{Request: request, Root: root, GitHubToken: "first",
		Environment: []string{"PATH=" + os.Getenv("PATH")}, Home: filepath.Join(root, "home")})
	if err != nil {
		t.Fatal(err)
	}
	if result := RunSteps(t.Context(), request, workspace, data); result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(workspace.Control), "one"))
	if err != nil || string(body) != "fresh" {
		t.Fatalf("the step saw %q, %v", body, err)
	}
	events, err := os.ReadFile(filepath.Join(data, "runs", request.RunID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(events), "token.refresh_failed"); n != 2 {
		t.Fatalf("the log notes %d refused tokens, want 2:\n%s", n, events)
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
