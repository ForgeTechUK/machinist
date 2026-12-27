package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TokenFileEnv names the file that always holds the run's current GitHub
// token. A GitHub App token lasts an hour, and a process reads GH_TOKEN only
// when it starts, so while a step runs the runner keeps this file fresh: git's
// credential helper, the gh on the step's PATH and any script that reads the
// file each time it calls GitHub keep working however long the step takes.
const TokenFileEnv = "MACHINIST_GITHUB_TOKEN_FILE"

// tokenRefreshEvery is how often a running step's token is replaced: well
// inside the hour a token lasts. tokenRetryEvery is how soon it is tried
// again after the control plane or GitHub could not give one.
var (
	tokenRefreshEvery = 30 * time.Minute
	tokenRetryEvery   = time.Minute
)

// tokenRetryWaits are the pauses between tries at a new token before a step
// starts. The step waits for them, so they are short.
var tokenRetryWaits = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second}

// tokenKeeper keeps one run's token file. It lives in the run directory,
// outside the workspace and its control directory, so no checkpoint or
// report carries it.
type tokenKeeper struct {
	mu      sync.Mutex
	path    string
	refresh func(context.Context) (string, error)
	// failed is told of each refresh that failed; nil tells nobody.
	failed func(error)
}

// newTokenKeeper writes the run's first token and a gh that reads the file,
// and returns the environment a step needs to use them. It returns nil when
// the run's token cannot be refreshed (it has none of the control plane's).
func newTokenKeeper(request RunRequest, runDirectory string, environment []string) (*tokenKeeper, []string, error) {
	if request.GitHubToken == "" || request.RefreshToken == nil {
		return nil, environment, nil
	}
	keeper := &tokenKeeper{path: filepath.Join(runDirectory, "github-token"), refresh: request.RefreshToken}
	if err := keeper.write(request.GitHubToken); err != nil {
		return nil, environment, err
	}
	environment = append(environment, TokenFileEnv+"="+keeper.path)
	path := lastValue(environment, "PATH")
	if gh := lookPathIn("gh", path); gh != "" {
		bin := filepath.Join(runDirectory, "bin")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			return nil, environment, err
		}
		wrapper := "#!/bin/sh\n" +
			"# The run's gh, with the token the runner keeps fresh.\n" +
			"if [ -r \"$" + TokenFileEnv + "\" ]; then\n" +
			"  GH_TOKEN=$(cat \"$" + TokenFileEnv + "\") && GITHUB_TOKEN=$GH_TOKEN && export GH_TOKEN GITHUB_TOKEN\n" +
			"fi\n" +
			"exec " + shellQuote(gh) + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(wrapper), 0o700); err != nil {
			return nil, environment, err
		}
		environment = append(environment, "PATH="+bin+string(os.PathListSeparator)+path)
	}
	return keeper, environment, nil
}

// write replaces the token file in one step, so a reader never sees half a
// token.
func (k *tokenKeeper) write(token string) error {
	if token == "" || strings.ContainsAny(token, "\r\n\x00") {
		return fmt.Errorf("refusing a GitHub token that is empty or holds a line break")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	tmp := k.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(token), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, k.path)
}

// renew gets a new token and writes it. A refresh that fails leaves the
// file as it was: its token may still be valid.
func (k *tokenKeeper) renew(ctx context.Context) error {
	token, err := k.refresh(ctx)
	if err == nil {
		err = k.write(token)
	}
	if err != nil && ctx.Err() == nil && k.failed != nil {
		k.failed(err)
	}
	return err
}

// keepFresh replaces the token every tokenRefreshEvery until ctx ends, and
// after a refresh that failed tries again every tokenRetryEvery.
func (k *tokenKeeper) keepFresh(ctx context.Context) {
	if k == nil {
		return
	}
	wait := tokenRefreshEvery
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		wait = tokenRefreshEvery
		if k.renew(ctx) != nil {
			wait = min(tokenRetryEvery, tokenRefreshEvery)
		}
	}
}

// startStep returns environment with the token the next step starts with: a
// new one, tried for a few times, or else the last one the file was given.
// That one is up to tokenRefreshEvery old. The one already in environment is
// as old as the step before, and hours later no longer works.
func (k *tokenKeeper) startStep(ctx context.Context, environment []string) []string {
	if k == nil {
		return environment
	}
	for try := 0; k.renew(ctx) != nil && try < len(tokenRetryWaits); try++ {
		timer := time.NewTimer(tokenRetryWaits[try])
		select {
		case <-ctx.Done():
			timer.Stop()
			return environment
		case <-timer.C:
		}
	}
	body, err := os.ReadFile(k.path)
	if err != nil || len(body) == 0 {
		return environment
	}
	token := string(body)
	fresh := make([]string, len(environment))
	for index, entry := range environment {
		switch {
		case strings.HasPrefix(entry, "GH_TOKEN="):
			entry = "GH_TOKEN=" + token
		case strings.HasPrefix(entry, "GITHUB_TOKEN="):
			entry = "GITHUB_TOKEN=" + token
		}
		fresh[index] = entry
	}
	return fresh
}

func lastValue(environment []string, key string) string {
	value := ""
	for _, entry := range environment {
		if v, ok := strings.CutPrefix(entry, key+"="); ok {
			value = v
		}
	}
	return value
}

// lookPathIn finds an executable on the given PATH, not the runner's own.
func lookPathIn(name, path string) string {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			if resolved, err := exec.LookPath(candidate); err == nil {
				return resolved
			}
		}
	}
	return ""
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
