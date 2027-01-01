# Runners

A runner takes jobs from the control plane and runs their steps. Add as many as you like. The
control plane makes no decision based on where a run happens. Each runner needs its own
token and network access to the control plane. It needs no inbound route.

```sh
machinist token create mac-mini --runner
```

A runner's token can take runs and report on its own runs, and nothing else. It cannot sign
in to the web app or use the API. Save the printed token in the file `token_file` names, readable only by the runner's user.

Upgrade the control plane and runners together.

## Local runner

Each step is a process on that machine, in a private workspace, with a private home for each
run and an environment built from an allowlist. Use a dedicated OS account.

```yaml
control_plane: http://10.0.0.5:7331
token_file: .machinist/runner.token
data_directory: .machinist/runner
slots: 2
labels: [macos, arm64]   # optional; target this host with runs_on
env: [ANTHROPIC_API_KEY]
```

`slots` is how many jobs it runs at once. Set `GH_TOKEN` to a token for the bot, then:

```sh
machinist runner check --repo owner/name
```

```sh
machinist runner start
```

`runner check` runs one step that reaches the repository with the runner's token. On Linux,
use `deploy/systemd/machinist-runner.service` so that a crashed runner's steps stop with it.

### What steps can use

A step gets `PATH`, `LANG`, `TMPDIR`, the proxy and CA variables, `GH_TOKEN`, the variables
Machinist sets (see [Factory files](factory.md#what-a-step-gets)) and the variables named in
`env`. Nothing else from the runner's environment reaches a step. The runner refuses to
start when a variable in `env` is unset.

`HOME` is a private directory that is removed after the job. With `login: true`, steps get
the OS user's own `HOME`, `USER` and `LOGNAME` instead, so a tool such as Claude Code can use
a login made on that machine. See [Credentials](credentials.md).

### Which jobs a runner takes

When a local runner starts, it looks for `agy`, `claude`, `codex` and `pi` on its `PATH`.
It takes only jobs whose pipeline's agents all use a harness it found, so a job that needs
Antigravity waits for a runner that has it instead of failing on one that doesn't. An agent
with its own `command` is not checked. Install a harness and restart the runner for it to
count.

A Docker runner probes its image at startup for `agy`, `claude`, `codex` and `pi` (unless
`docker.harnesses` lists them explicitly), so it reports the image's harnesses on the Runners
page and only takes jobs its image can run.

A Kubernetes runner takes any job whose `runs_on` labels it advertises, because its image decides which harnesses exist.

### Targeting hosts with labels

Set `labels:` in `runner.yaml` to advertise host capabilities such as `macos`, `gpu`, `vpc`, or `k8s`. Labels are trimmed, lowercased, deduplicated, and validated to `[a-z0-9][a-z0-9._-]*`.

```yaml
control_plane: http://10.0.0.5:7331
labels: [macos, arm64, xcode-16]
```

A pipeline (via `runs_on:` in `factory/pipelines/*.yaml`, or legacy `factory/presets/*.yaml`) or a job/automation request (via `runs_on` in the API or automation front matter) can require one or more labels. A runner claims a job only when it advertises **every** label in the job's `runs_on` list. Jobs with no `runs_on` match any runner.

The Runners page shows each runner's harnesses and label pills. When no online runner can run a pipeline,
the Settings overview says which harness or label is missing. Queued jobs that wait for one are
named on the Runners page and on the job's page, with the harnesses or labels they wait for. A
`machinist agent <name>` call in a shell comment does not count.

## Docker runner

Run each job in an ephemeral, hardened container on a single Linux or macOS host, without
Kubernetes. Add a `docker:` block to `runner.yaml` (leaving out `docker:` and `kubernetes:`
keeps the bare-metal local runner unchanged).

```yaml
control_plane: http://10.0.0.5:7331
token_file: .machinist/runner.token
data_directory: .machinist/runner
slots: 2

docker:
  image: ghcr.io/owainlewis/machinist-runner:latest
  runtime: ""            # default vanilla Docker (runc); set "runsc" for gVisor
  network: ""            # optional Docker network (e.g. internal bridge with egress proxy)
  proxy_url: ""          # optional HTTP egress proxy URL
  memory: "4g"           # default container memory limit
  cpus: 2                # default CPU limit
  pids_limit: 512        # prevent fork bombs
  env: [ANTHROPIC_API_KEY]
  # harnesses: [claude, codex]  # optional; probed from the image when omitted
```

### Hardened defaults

Every Docker run starts a fresh container with:

- `--rm` so containers are removed as soon as the run finishes
- non-root `--user` matching the runner user (or `1000:1000` if started as root)
- `--read-only` root filesystem
- `--cap-drop=ALL` and `--security-opt=no-new-privileges`
- `--pids-limit` (default `512`), `--memory` (default `4g`), and `--cpus` (default `2`)
- isolated per-run mounts for workspace, control directory, home, `/tmp`, and exchange (never
  mounting the host user's home directory)
- secret values (`GH_TOKEN` and `env` variables) passed through process environment (`-e NAME`),
  never on the command line or in `request.json`

Step output and progress stream live to the control plane as `events.jsonl` is written inside
the run's mounted exchange directory, just like the local runner. Cancelling a job or hitting
the run's deadline, when it has one, runs `docker rm -f` so no orphan container remains.

Docker runners do not support `login: true`.

### 1-line gVisor upgrade (`runtime: runsc`)

By default, Docker uses its standard OCI runtime (`runc`). On Linux, Machinist logs a note at
startup when `runtime` is unset to remind operators that `runc` is active and `runtime: runsc`
is available for untrusted repositories.

To run containers under gVisor:

1. Install `runsc` and register it in `/etc/docker/daemon.json` (`runsc install && systemctl reload docker`).
2. Set one line in `runner.yaml`:

   ```yaml
   docker:
     image: ghcr.io/owainlewis/machinist-runner:latest
     runtime: runsc
   ```

`machinist runner check` and `machinist runner start` verify via `docker info` that Docker
reports the configured runtime installed before taking work, and report `Docker (runsc)` on
the Runners page (or `Docker` with the default runtime).

### Checking and starting

Set `GH_TOKEN` (unless the control plane uses a GitHub App) and any variables listed in `env`,
then run:

```sh
machinist runner check --repo owner/name --config runner.yaml
```

```sh
machinist runner start --config runner.yaml
```

To restrict outbound traffic, attach the container to an internal Docker bridge with `network:`
and point `proxy_url:` at an HTTP CONNECT egress proxy.

## Kubernetes runner

The runner is a process in the cluster that starts one gVisor Job per run, streaming
activity while it runs.

```yaml
control_plane: http://machinist-control-plane.machinist-system.svc:7341
token_file: /etc/machinist/token/token
data_directory: /var/lib/machinist-runner
slots: 4

kubernetes:
  context: my-cluster
  namespace: machinist-runners
  image: "registry.example/runner@sha256:..."
  secret: machinist-agent
  proxy_url: http://machinist-egress:3128
  # allowed_hosts: [registry.example.com]
```

The cluster needs a `gvisor` RuntimeClass and a CNI that enforces NetworkPolicy.

1.  Install the namespace, network policies and egress proxy:

    ```sh
    machinist kubernetes install --config runner.yaml
    ```

2.  Create the one Secret that each Job reads. It must hold `GH_TOKEN`, and every other
    variable in it reaches the steps. `env` is not used. The runner process never reads
    the Secret's values.

    ```sh
    kubectl -n machinist-runners create secret generic machinist-agent \
      --from-literal=GH_TOKEN=... --from-literal=ANTHROPIC_API_KEY=...
    ```

3.  Run the same check, then start the runner:

    ```sh
    machinist runner check --repo owner/name --config runner.yaml
    ```

Kubernetes runners have no `login` option. To allow more hosts, such as a private package
registry, add them to `allowed_hosts` and run `kubernetes install` again.

### Running the runner in the cluster

`deploy/kubernetes/runner-daemon` holds a Deployment, its RBAC and its `runner.yaml`. It uses
the control plane image. Before first use, apply the overlay and create these Secrets:

| Secret | Namespace | Holds |
| --- | --- | --- |
| `machinist-github` | `machinist-system` | `GH_TOKEN` for the control plane |
| `machinist-runner-token` | `machinist-system` | `token`, from `machinist token create <name> --runner` |
| `machinist-agent` | `machinist-runners` | `GH_TOKEN` and the variables steps need |

## Watching the fleet

The Runners page lists every runner that has asked for work, with where it runs, the
agent harnesses it has, how many of its slots are busy and the runs it holds. It also says how many
runs are waiting for a free slot and how long the oldest has waited. A runner that has
made no contact for 90 seconds shows as not responding. Revoking a runner's token removes
it from the list.

A runner taken out of service, such as an old laptop, stays listed as not responding. Remove
it from the Runners page, or with `DELETE /api/v1/runners/{name}`, once it holds no running
job. Removing a runner that is online or still holds a run answers `409 Conflict`. A removed
runner that asks for work again comes back.

## Stopping a runner

A runner told to stop (`SIGTERM`, as from `systemctl restart machinist-runner`) takes no new runs.
Each run it is doing stops at the end of the step it is on, with the state that step saved, and its
job resumes from the next step, on this runner once it is back or on another. A long step that saves
its state part way ([factory.md](factory.md#saving-a-long-step-part-way)) stops at its next save, and
its job resumes there. The runner exits when
the last of those steps ends, however long that takes, so a restart or a deploy cuts no step short.
This needs nothing from the control plane, which may be restarting too.

A run's first step, and one whose last step couldn't save its state, has nowhere to resume from, so
that run goes on to its next saved step.

An agent can take hours over a step, so don't wait on the command:

```sh
systemctl restart --no-block machinist-runner
journalctl -fu machinist-runner
```

The packaged unit sets `KillMode=mixed`, so only the runner gets the `SIGTERM`, and
`TimeoutStopSec=infinity`. An installed unit with a shorter `TimeoutStopSec` still cuts steps at
that time, so update it.

For a limit, set `drain_timeout` in `runner.yaml`, below `TimeoutStopSec`. To stop at once, run
`systemctl kill -s KILL machinist-runner`. A step stopped either way counts as no failure and runs no
`on_failure` hook: the run's lease expires and the job starts again from that step, with the state
the job last saved.

### Pausing the fleet for a deploy

Restarting one runner leaves the others taking work. To bring every runner to a stop first, or to
keep work back while you check a new build, pause the fleet on the control plane:

```sh
curl -X PUT -H "Authorization: Bearer $TOKEN" -d '{"reason":"deploy","mode":"steps"}' $URL/api/v1/fleet/pause
curl -X DELETE -H "Authorization: Bearer $TOKEN" $URL/api/v1/fleet/pause
```

While the fleet is paused, no runner is given a new run, and queued runs wait. The mode says what
happens to the runs already going:

- `runs` (the default): they carry on to their end. A job's run holds every step from checkout to
  publish, so this can take hours.
- `steps`: each finishes the step it is running and then stops, with the state that step saved.
  The heartbeat tells the runner to park it. Its job stays working and resumes from the next step
  once the pause is lifted. The fleet is idle as soon as the longest current step ends. A long step
  that saves its state part way ([factory.md](factory.md#saving-a-long-step-part-way)) stops at its
  next save instead, and its job resumes in that step. A run whose last step couldn't save its state, and a
  run's first step, go on as in `runs`.

`GET /api/v1/runners` shows `"paused"` with the reason and `"pause_mode"`. Restart each runner once
it is idle, then resume. Both calls need a full operator token. The pause is kept in the database, so
it outlasts a control plane restart. Parking needs a runner built with it. An older runner treats a
`steps` pause as `runs`.

### Turbo mode

The local model behind `pi` is free but slow. Turbo mode, the switch at the top of the Jobs page,
runs Sonnet (Claude Code's `sonnet`) wherever an agent would have run on `pi`, as its first choice
or a fallback. Its other choices stay. A step that is running carries on as it is: the runner reads
the switch as each step starts, from the run it was given and then from each heartbeat, and sets
`MACHINIST_TURBO=1` in the step's environment. If every choice an agent has in turbo mode is out of
credit, it runs on `pi` as usual rather than wait.

```sh
curl -X PUT -H "Authorization: Bearer $TOKEN" $URL/api/v1/fleet/turbo
curl -X DELETE -H "Authorization: Bearer $TOKEN" $URL/api/v1/fleet/turbo
```

Both need `run` scope, and `GET` says whether it is on, who switched it and when. The switch is kept
in the database. It needs a runner built with it, and does nothing on a Docker or Kubernetes runner
after a run has started: those keep what the run began with.

### Switching Antigravity off

The Antigravity switch at the top of the Jobs page is on as a rule. While it is off, every agent
treats Antigravity (`agy`, with its Gemini and its Claude models) as out of credit and runs on its
next choice. An agent already running on it carries on; the next one to start does not, even in a
step that was running before the switch. An agent with no other choice waits, as it does for credit,
and tries again every 3 hours.

The runner hears it with the run it is given and with each heartbeat, and keeps it in a file beside
the seat locks (`off/agy` in `MACHINIST_SEAT_DIR`) that `machinist agent` reads. Antigravity's real
credit is kept apart, so switching it on again doesn't forget that a quota ran out.

```sh
curl -X PUT -H "Authorization: Bearer $TOKEN" $URL/api/v1/fleet/skip-agy     # off
curl -X DELETE -H "Authorization: Bearer $TOKEN" $URL/api/v1/fleet/skip-agy  # on again
```

Scopes and storage are as for turbo mode. It needs a runner built with it, and does nothing on a
Docker or Kubernetes runner.

### Drain PR queue mode

The switch beside Turbo on the Jobs page. While it is on, a pipeline that hands out new work hands
out none, so the pull requests already open can merge. Jobs already on the board, their fixes and
merge conflicts carry on. Machinist only passes it on: each step of a run given out while it is on
has `MACHINIST_DRAIN=1`, and the pipeline decides what that means for it. The board marks the queued
issues as held and gives each a **Bypass block** button ([the backlog](factory.md)).

No kind of job has a limit of its own, so conflicts and fixes may fill every runner. Whether or not
the mode is on, a job whose issue was marked "Do this next" (`factory:priority`), or whose pull
request has `queue:priority`, goes to the next free runner when it is sent back, ahead of other fixes.

```sh
curl -X PUT -H "Authorization: Bearer $TOKEN" $URL/api/v1/fleet/drain
curl -X DELETE -H "Authorization: Bearer $TOKEN" $URL/api/v1/fleet/drain
```

Scopes and storage are as for turbo mode. The runner that runs the dispatch must be built with it.

## Low disk

Before it takes a run, a runner checks the free space where its `data_directory` lives. Below
`min_free_gb` (default `20`) it leaves runs queued and polls again, and the runner list
(`GET /api/v1/runners`) gives why as `hold`. It takes work again once space is back.

## When a runner is lost

A run has a 10-minute lease, renewed every 30 seconds. If a runner dies, the lease expires,
the run is marked interrupted, and the job starts again from the first step on any runner.
Until then the old steps can overlap with the new run. Git then rejects the push from
whichever falls behind. Unpushed work is lost.
