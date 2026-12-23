# Configuration

There are three places to configure Machinist: [factory files](factory.md), the control
plane's `config.yaml` and each runner's `runner.yaml`. All of them are YAML. An unknown key
stops startup and names the key and its line. A file left over in TOML stops startup too,
and says to rewrite it as YAML.

Machinist reads `config.yaml` or `runner.yaml` from the current directory, or the file
`--config` names. Keep that directory in git with the factory, and start Machinist from it.
`machinist init [directory]` writes commented copies there.

Relative paths in either file are read from the file's own directory. By default
everything Machinist writes goes under `.machinist/` beside the config: the database, the
runner token and run workspaces. `init` adds `.machinist/` to `.gitignore`. Point
`database` or `data_directory` elsewhere, such as `/var/lib/machinist`, to keep state off
the checkout. Secrets never go in these files: tokens come from the environment or a token
file.

```text
my-machinist/          a git repository
  config.yaml          the control plane
  runner.yaml          a runner
  factory/pipelines/   pipelines (supports extends, inputs, gates, triggers, and harness/model overrides)
  factory/agents/      agents
  factory/prompts/     prompts
  factory/scripts/     scripts
  .machinist/          state, ignored by git
```

Pipelines in `factory/pipelines/` (legacy `factory/presets/` also remains supported) can inherit
from another pipeline with `extends: <pipeline>` and override `harness` and `model` at the pipeline
or step level without duplicating agents or scripts. See
[Extending pipelines and overriding harness or model](factory.md#extending-pipelines-and-overriding-harness-or-model).

## Control plane: config.yaml

The control plane reads its GitHub token from `GH_TOKEN`, unless `github.app` is set. Then
it makes short-lived tokens from the [GitHub App](github-app.md) for its own calls and for
each run, and needs no `GH_TOKEN`.

```yaml
server:
  listen: 127.0.0.1:7331
  # public_url: https://machinist.example.com
  database: .machinist/tickets.db
  factory: factory
  # factory_update: /var/lib/machinist/factory-update
  # factory_repository: owner/factory
  # reports:
  #   - name: build-map
  #     title: Build map
  #     command: [python3, -I, reports/buildmap.py, run]
  #     repository: owner/repo
  #     every: 20m
  #     after_merge: true
  #     after_jobs: true
  #     env: [MACHINIST_URL, MACHINIST_READ_TOKEN]
  #     dir: /var/lib/machinist/reports/build-map
  default_pipeline: default
  # run_timeout: 4h
  # retention_days: 30
  # checkpoint_retention_days: 7
  # quiet_automations: [dispatch]
  # quiet_after: 20m
  # tls_cert: /etc/machinist/tls.crt
  # tls_key: /etc/machinist/tls.key

github:
  handle: machinist-bot
  repositories: [owner/name]
  auto_merge: true
  steward_retries: 2

# github_issues:
#   label: machinist
#   allowed_users: [your-github-login]
#   # repositories: [owner/name]
#   # pipeline: default
#   # in_progress_label: in-progress
#   # poll_seconds: 60

# notify:
#   webhook: https://hooks.slack.com/services/...
```

| Key | Meaning |
| --- | --- |
| `listen` | Address for the UI, API and runners. Defaults to `127.0.0.1:7331` (or `:$PORT` when `PORT` is set on Cloud Run or with `public_url`). On loopback, requests whose Host is not `localhost`, `127.0.0.1` or `[::1]` get 421, blocking DNS rebinding |
| `public_url` | Base URL of the web app, such as `https://machinist.example.com`. Used for GitHub OAuth callbacks, invite links, and job links in webhook posts (`<public_url>/#/jobs/<id>`) |
| `trusted_proxy_hops` | Number of reverse proxies in front of the control plane (`0` to `10`, default `0`). Set `1` on Cloud Run, or `2` behind an HTTPS Load Balancer |
| `database` | SQLite file path (default `.machinist/tickets.db`) or a PostgreSQL URL (`postgres://` or `postgresql://`). Overridden by the `DATABASE_URL` environment variable. Back this up |
| `factory` | The factory directory |
| `factory_update` | Optional spool directory shared with a privileged factory updater. When set, Settings → Pipelines shows **Update factory**. See [Updating the factory from the UI](#updating-the-factory-from-the-ui) |
| `factory_repository` | The factory's GitHub repository, `owner/name`. **Update factory** installs a commit on its `main` only once that commit's CI is green, and stays off until this is set |
| `reports` | Optional pages the control plane rebuilds on a timer and shows in the web UI. See [Reports](#reports) |
| `default_pipeline` | The pipeline a job uses when it names none (legacy alias: `default_preset`). Cannot declare required [pipeline inputs](factory.md#pipeline-inputs) (inputs with no `default:`) |
| `run_timeout` | Optional deadline for one run, when its pipeline sets no `timeout`. Unset (the default), a run has no deadline: it lasts until its steps finish. A step that prints nothing for its `idle_timeout` is still stopped, and a job that runs out of model credit waits at a credit gate instead of failing. See [Time limits](factory.md#time-limits) |
| `retention_days` | Days to keep finished run activity events, saved patches, and progress rows for inactive tickets (`1` to `3650`, default `30`). Pruned hourly on the control plane leader while preserving tickets, runs, stages, and active jobs (`working`, `waiting`, `pr_ready`) |
| `checkpoint_retention_days` | Days to keep workspace checkpoints for terminal/non-waiting tickets (`1` to `3650`, default `7`). Superseded checkpoints are also cleaned up immediately when a ticket finishes, cancels, or a newer run succeeds; active `waiting` gates and resumable active jobs are never pruned |
| `quiet_automations`, `quiet_after` | Automations whose `done` jobs are deleted once they have been done for `quiet_after` (default `20m`), so a frequent automation doesn't fill the jobs board. Failed and cancelled jobs stay, and so does each automation's newest job |
| `tls_cert`, `tls_key` | Serve HTTPS, and mark the sign-in cookie Secure |
| `auth.github.enabled` | Turn on GitHub OAuth sign-in for people. Needs `GITHUB_OAUTH_CLIENT_ID` and `GITHUB_OAUTH_CLIENT_SECRET` in the environment |
| `auth.disable_token_signin` | Turn off token sign-in at `POST /api/v1/session`. Defaults to `true` when `auth.github.enabled` is `true`, and `false` otherwise |
| `auth.allow_token_only_public` | Allow token-only sign-in when `public_url` is not loopback. Defaults to `false` |
| `auth.bootstrap_admin` | First admin account in `github:<login>` format. Overridden by `MACHINIST_BOOTSTRAP_ADMIN`. Inert after the first admin signs in |
| `github.handle` | The bot's login. Use a dedicated account. With a GitHub App, runs commit as the app's bot account instead |
| `github.repositories` | Repositories Machinist works on. You can also add them on Settings → Projects, with no restart. File-backed automations name repositories listed here; UI-managed automations and `linear.projects` / `linear.teams` can also use repositories added on Settings → Projects |
| `github.auto_merge` | Controls auto-merge for pull requests. On (`true`) by default: the control plane merges low-risk pull requests once checks pass, `review` accepted the change, and `merge-gate` approved them as `low` risk. Medium- and high-risk pull requests stay open for a person. Set `false` for **observe mode**: `merge-gate` comments its verdict without merging. Steps see it as `MACHINIST_AUTO_MERGE` |
| `github.steward_retries` | Maximum automatic **PR Steward** retries per job when an open pull request fails CI or hits a merge conflict (`DIRTY` or a conflicting branch update). Defaults to `2`; `0` disables; max `5`. Never runs if a person pushed commits after the review |
| `github.app.id` | The [GitHub App](github-app.md)'s App ID. Gives each run a short-lived token |
| `github.app.private_key_file` | The app's private key file. Keep it out of git |
| `github_issues.label` | Optional trigger label on open GitHub issues that queues a job. Defaults to `machinist`. See [GitHub Issues](github-issues.md) |
| `github_issues.allowed_users` | Required non-empty list of GitHub logins when `github_issues` is configured. Machinist inspects each issue's timeline (`labeled` events) and only starts jobs for issues labeled by an allowed user (failing closed when the actor is unknown). Comments by allowed users after job start trigger follow-up runs |
| `github_issues.repositories` | Optional subset of `github.repositories` to poll for labeled issues. Defaults to all repositories in `github.repositories` |
| `github_issues.pipeline` | Optional pipeline for GitHub Issues jobs (legacy alias: `github_issues.preset`). Defaults to `server.default_pipeline`. Cannot declare required [pipeline inputs](factory.md#pipeline-inputs) (inputs with no `default:`) |
| `github_issues.in_progress_label` | Optional label added while Machinist is actively working on an issue and removed when the job returns, fails, or finishes |
| `github_issues.poll_seconds` | How often Machinist polls GitHub Issues, in seconds. Minimum `10`, defaults to `60` |
| `linear.*` | Start jobs from Linear issues. Off unless `linear.projects` or `linear.teams` is set. See [Linear](linear.md) |
| `notify.webhook` | Optional HTTP or HTTPS URL (overridden by `NOTIFY_WEBHOOK_URL`) that gets one JSON `POST` when a job pauses at an approval gate (`waiting`), needs a person on a pull request, fails, or has a running agent that has printed nothing for 3 hours. Sends a Slack-compatible `text` field plus `ticket_id`, `title`, `repo`, `state`, `created_by`, and `url` (when `server.public_url` is set). Gate alerts include the pipeline's static `gate.message` and job URL; `gate.details`, prompts, and agent output are never sent |

### Reloading without a restart

A restart is no longer needed after editing `config.yaml` or the factory directory. Run
`machinist reload` from the configuration directory (or pass `--config`) to ask the running
control plane to re-read `config.yaml` and the factory without interrupting queued or running
jobs:

```sh
machinist reload
```

`machinist reload` prints what changed. If anything in `config.yaml` or the factory is
invalid, the control plane rejects the reload, keeps what it had, and returns the error. Runs
already queued or running keep the job definition they started with; new jobs use the reloaded
configuration and factory.

To reload a remote control plane, pass `--url` and `--token` (or set `MACHINIST_URL` and
`MACHINIST_TOKEN`), or call `POST /api/v1/reload` with a full operator token.

These settings still need a control plane restart to take effect (when they differ during a
reload, `machinist reload` names them and does not apply them):

- `server.listen`
- `server.public_url`
- `server.trusted_proxy_hops`
- `server.database`
- `server.tls_cert`
- `server.tls_key`
- `auth.*`
- `notify.webhook`

Environment variables read by the control plane process (`DATABASE_URL`, `GH_TOKEN`,
`GITHUB_OAUTH_CLIENT_ID`, `GITHUB_OAUTH_CLIENT_SECRET`, `MACHINIST_BOOTSTRAP_ADMIN`,
`NOTIFY_WEBHOOK_URL`, `LINEAR_CLIENT_ID`, `LINEAR_CLIENT_SECRET`, `LINEAR_API_TOKEN`) also
need a restart when changed.

### Updating the factory from the UI

When the factory directory lives in git and is installed by something with more rights than
the control plane (root, a deploy user), `server.factory_update` lets an admin start that
install from Settings → Pipelines. The control plane never writes the factory itself: it
only drops a request in the spool directory and shows what the updater reports.

- **Green CI first.** With `server.factory_repository` set, a press of **Update factory**
  reads the commit at the head of that repository's `main` and the CI on it: every GitHub
  check run and commit status. The checks are read with the control plane's GitHub access
  (the GitHub App, which must be installed on the factory repository, or `GH_TOKEN`).
  - All green (passed, neutral or skipped): it drops the request for that commit.
  - Any failed (including cancelled or timed out): it answers `409` naming the failing
    checks, and the panel shows them. Nothing is requested.
  - Some still running, or none reported yet: it answers `202` and waits, reading the
    checks every 30 seconds for up to 30 minutes. The panel shows which checks are still
    running. Once they all pass it drops the request by itself; if one fails, or they have
    not finished in 30 minutes, it gives up and says so. A control plane restart forgets a
    wait; press the button again.
- **The request.** The control plane writes `request.json` atomically:
  `{"ref": "main", "sha": "<the green commit>", "requested_by": "...", "requested_at": "<RFC 3339>"}`.
  `POST /api/v1/factory/update` (full operator token) answers `409` while a request is waiting,
  the last status is `running`, or a wait for CI is under way.
- **The updater** (yours; for example a systemd `.path` unit on `request.json`) takes the
  request, installs the factory at `sha` (not whatever `main` has moved on to since),
  runs `machinist reload`, and puts the previous factory back if the reload fails.
- **The status.** The updater writes `status.json`, atomically:
  `{"state": "running" | "done" | "failed", "sha", "previous_sha", "changed": [paths], "message", "reload", "requested_by", "started_at", "finished_at"}`.
  `GET /api/v1/factory/update` returns `{configured, repository, ci, pending, status, error}`,
  where `ci` is a wait for CI (`state: waiting`, with the `pending` checks and `until`) or why
  the last press asked for nothing (`state: failed`, with the `failing` checks and a
  `message`). The page shows it, polling while an update is waiting or running.

The spool must be writable by the control plane's user and readable by the updater; nothing
in it is a secret.

### Reports

`server.reports` lists pages the control plane keeps up to date itself, such as a build map
of a repository's epics. Each one is a command from the factory directory that writes a
static site. The web UI shows each report in the navigation, framed on a page of its own,
with when it was last built and a **Rebuild now** button (operators and admins).

| Key | Meaning |
| --- | --- |
| `name` | Lower-case letters, digits and dashes. The page is `#/reports/<name>` and the site `/reports/<name>/` |
| `title` | What the navigation and the page call it (default: the name) |
| `command` | The command and its arguments, run with the factory directory as its working directory. No shell |
| `repository` | Optional `owner/name`. The command gets a GitHub App installation token for it as `GITHUB_TOKEN` |
| `every` | How often to rebuild it, at least `1m` (default `30m`) |
| `timeout` | How long one build may take (default `10m`) |
| `after_merge` | Also rebuild it two minutes after the merge queue service (`MACHINIST_MERGE_QUEUE_URL`) lands a batch, so it shows what merged without waiting for `every`. The control plane reads the service's `/status.json` once a minute for this |
| `after_jobs` | Also rebuild it 15 seconds after a job publishes its pull request (`pr_ready`), stops for a person (`waiting`, but not a wait for model credit) or is cancelled, so it shows the job's new state within a minute or two. The control plane looks at the latest changed jobs every 15 seconds; its first look after a start only notes where they are |
| `env` | Names of the control plane's own environment variables the command also gets, such as `MACHINIST_URL` and a read-only API token for the jobs API. Upper-case letters, digits and underscores; never `GITHUB_TOKEN` or a `MACHINIST_REPORT*` name, which Machinist sets. A name that isn't set is left out. The command gets whatever you name, secrets included, so name only what it needs |
| `dir` | Where the report lives: `site/` (served), `state/` (the command's own) and `status.json`. The control plane's user must be able to write it |

The command runs on the control plane leader, one build of a report at a time. It sees only
`PATH`, `HOME`, `LANG`, `LC_ALL`, `TZ` and `TMPDIR` from the control plane's environment, and
the variables its `env` names, plus:

- `MACHINIST_REPORT`: the report's name.
- `MACHINIST_REPORT_OUT`: an empty directory for the site. It must write `index.html` there.
- `MACHINIST_REPORT_STATE`: a directory that is kept between builds, for history and caches.
- `GITHUB_TOKEN` and `MACHINIST_REPORT_REPOSITORY`, when `repository` is set.

When the command exits `0` having written `index.html`, the new site replaces the old one in
one rename. When it fails or runs out of time, the last good site stays and the page shows the
end of what it printed. The site is served behind the usual sign-in, may be framed only by the
control plane's own pages, and may load only its own files (`connect-src 'none'`). Links in it
should open a new tab (`target="_blank"`).

`GET /api/v1/reports` lists each report with `ready`, `running`, `updated_at`, `next_at`, `ok`
and `error`. `POST /api/v1/reports/<name>/refresh` (run scope) asks for a build now.

### Merge gate, observe mode and per-repository policy

The `default` pipeline runs a read-only `merge-gate` step after `publish` and before `merge` to
triage each pull request's blast radius before handing it to the control plane:

- **`github.auto_merge: true` (default):** Enables auto-merge for low-risk approved pull
  requests. The control plane merges a pull request only when CI checks pass, `review`
  accepted the change, and `merge-gate` approved it as `low` risk. Medium- and high-risk
  changes stay open for human review with the gate's judgment posted as a PR comment.
- **`github.auto_merge: false` (observe mode):** Runs `merge-gate` in **observe mode**. The
  gate still evaluates every pull request and posts its judgment comment (`approve` or
  `human_review`, risk level, and reason) on GitHub, while the control plane never merges the
  pull request. Use observe mode to validate and tune your merge policy before enabling
  auto-merge.
- **Per-repository override:** By default, `merge-gate` applies
  `factory/prompts/merge-policy.md`. Commit `.machinist/merge-policy.md` to a repository's
  default branch to override the policy for that repository. The gate reads it from
  `origin/HEAD` rather than the PR branch, so a pull request cannot weaken its own policy.

See [Merge gate and policy](factory.md#merge-gate-and-policy) for step details and
[Merge policies](merge-policies.md) for starter templates.

## Runner: runner.yaml

See [Runners](runners.md) for each type.

| Key | Meaning |
| --- | --- |
| `control_plane` | The control plane's address |
| `token_file` | A file holding this runner's token |
| `data_directory` | Workspaces and activity, removed after each run |
| `slots` | How many runs at once |
| `drain_timeout` | The longest a stopping runner waits for running steps before it stops them (default: no limit). See [Stopping a runner](runners.md#stopping-a-runner) |
| `min_free_gb` | Free space the runner needs in `data_directory` to take a run (default `20`). See [Low disk](runners.md#low-disk) |
| `env` | Variables passed from the runner's environment to every step. See [Runners](runners.md#what-steps-can-use) |
| `login` | Give steps the OS user's home, so a tool can use its login. Local runners only |
| `docker.*` | Makes this a hardened Docker container runner (with optional `runtime: runsc` for gVisor) |
| `kubernetes.*` | Makes this a Kubernetes runner |

## Tokens, invites and users

```sh
machinist token create <name>                # full operator token: web app, API and MCP
machinist token create <name> --scope run    # scoped bot token: list, inspect, run, approve, deny and cancel jobs
machinist token create <name> --scope read   # read-only bot token: list and inspect jobs
machinist token create <name> --runner       # runner token: take runs and report on them
```

```sh
machinist token list
machinist token revoke <name>
```

When using GitHub OAuth sign-in, manage team invites and users with:

```sh
machinist invite create --github <login> --role member   # admin, member, or viewer
machinist invite list
machinist invite revoke <id>

machinist user list
machinist user set-role <id-or-login> <role>
machinist user disable <id-or-login>
machinist user enable <id-or-login>
```

These commands open the database directly (SQLite or `DATABASE_URL`), so they work before the
server starts. Revoking a token or disabling a user ends their active sessions.

A full operator token can do everything except take runs. A scoped token (`read` or `run`)
cannot sign in to the web app or manage tokens and projects. A runner token can poll for runs
and report on its own runs, and gets 403 anywhere else. `init` makes the `local` runner a
runner token. A token made before tokens had roles shows as `any` in `machinist token list`
and can do both; replace it with one of each.

## API

Every route needs `Authorization: Bearer <token>` or the sign-in cookie, except `GET /healthz`,
`GET /api/v1/auth/status`, `GET /auth/github/start`, `GET /auth/github/callback`,
`POST /api/v1/invites/prepare`, `POST /api/v1/session`, and static assets. See the
[design](designs/machinist-redesign.md#access) for the routes.
