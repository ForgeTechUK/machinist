package agentrunner

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// MirrorEnv names the local bare mirror of a run's repository for its steps,
// as a path. A checkout script uses it as
// `git clone --reference-if-able "$MACHINIST_GIT_MIRROR"`, so it fetches only
// what the mirror lacks. It is unset when the runner keeps no mirror or the
// mirror couldn't be fetched.
const MirrorEnv = "MACHINIST_GIT_MIRROR"

// mirrorTimeout bounds one clone or fetch of a mirror.
const mirrorTimeout = 15 * time.Minute

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+$`)

// mirrors keeps one bare mirror per repository under a directory, fetched
// before each run. Runs of one repository wait for each other's fetch, so
// jobs that start together share one fetch of the history.
type mirrors struct {
	dir string
	// host is what repositories are cloned from; GitHub when empty.
	host  string
	locks sync.Map // repository -> *sync.Mutex
}

// path is the mirror of repository, or "" when the name isn't owner/name.
func (m *mirrors) path(repository string) string {
	if !repositoryName.MatchString(repository) || strings.Contains(repository, "..") {
		return ""
	}
	return filepath.Join(m.dir, strings.ReplaceAll(repository, "/", "__")+".git")
}

// update clones the mirror of repository or fetches into it, and returns its
// path. The token goes in a git config environment header, never in the
// arguments or the mirror's own config.
func (m *mirrors) update(ctx context.Context, repository, token string) (string, error) {
	path := m.path(repository)
	if path == "" {
		return "", fmt.Errorf("mirror: bad repository %q", repository)
	}
	lock, _ := m.locks.LoadOrStore(repository, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return "", fmt.Errorf("mirror: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, mirrorTimeout)
	defer cancel()
	host := m.host
	if host == "" {
		host = "https://github.com"
	}
	url := host + "/" + repository + ".git"
	var args []string
	if _, err := os.Stat(filepath.Join(path, "HEAD")); err == nil {
		args = []string{"-C", path, "fetch", "--prune", "--quiet", url, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"}
	} else {
		args = []string{"clone", "--mirror", "--quiet", url, path}
	}
	command := exec.CommandContext(ctx, "git", args...)
	command.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if token != "" {
		header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
		command.Env = append(command.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraheader", "GIT_CONFIG_VALUE_0="+header)
	}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		// A half-made clone would pass for a mirror next time.
		if args[0] == "clone" {
			_ = os.RemoveAll(path)
		}
		text := output.String()
		if token != "" {
			text = strings.ReplaceAll(text, token, "***")
		}
		return "", fmt.Errorf("mirror %s: %v: %s", repository, err, strings.TrimSpace(text))
	}
	return path, nil
}
