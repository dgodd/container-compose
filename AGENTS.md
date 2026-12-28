# container-compose — Agent Guide

## Overview

`container-compose` is a lightweight Go tool that reads a `docker-compose.yml` file and manages containers using the macOS-native `container` runtime (Apple's container platform). It implements a practical subset of Docker Compose semantics: enough to start, stop, restart, remove, exec into, and inspect a set of services.

## Project structure

```
container-compose/
├── main.go               # Entry point: global flags → command lookup → config → dispatch
├── cli.go                # Global/command flag parsing, command table, usage and help
├── commands.go           # Command handlers (cmdUp, cmdStop, …) and log prefixing
├── config.go             # Compose model, interpolation, .env, overrides, ordering
├── fields.go             # Long/short syntax types: ports, volumes, depends_on, healthcheck
├── health.go             # Healthcheck probing and dependency readiness (healthTracker)
├── interrupt.go          # SIGINT/SIGTERM handling and the interrupted() check
├── service.go            # Runtime methods: inspect/run/stop/restart/exec/pull/logs
├── project.go            # Label-based container listing and orphan detection
├── resources.go          # Top-level network/volume creation and removal
├── auth.go               # Registry login and auth-retry for `run`
├── versioncheck.go       # Post-command local vs latest apple/container check
├── runner.go             # Runner interface over the `container` CLI + preflight
├── *_test.go             # Unit tests (fake Runner, pure-function tests)
├── docker-compose.yml    # Service definitions (consumed at runtime)
├── AGENTS.md             # This file
├── README.md             # User-facing documentation
├── go.mod / go.sum       # Go module (gopkg.in/yaml.v3, golang.org/x/term)
├── .github/workflows/    # GitHub Actions CI (gofmt, vet, test, build, release)
└── tmp/                  # Local working directory (gitignored)
```

Everything stays in `package main`. If complexity grows further, extract a package rather than adding more files to `main`.

## Key design decisions

- **No Docker dependency** — The tool shells out to a `container` binary (Apple's runtime), not Docker. CLI flags and inspect JSON are specific to this runtime.
- **Testable runtime boundary** — All `container` calls go through the `Runner` interface (`Run` for streaming, `Output` for capture, `OutputTimeout` for capture with a deadline (healthcheck probes), `RunCaptureStderr` for auth retry, `RunIO` for explicit streams such as password stdin or prefixed logs). Command logic should not call `exec.Command` directly; tests use `fakeRunner`. The only other external command, `aws`, goes through the `awsCommand` seam. `ensureRuntime` is the only preflight hook.
- **Command table** — Each command is a `commandDef` in `cli.go` (flags, help text, handler). `run` validates the command, its flags (including `--help`) and its minimum positional arguments (`MinArgs`) before loading the compose file or touching the runtime. Handlers take `(*cmdEnv, *parsedArgs)` and return an exit code.
- **Errors and exit codes** — Report failures with `reportError`/`outcome.fail` (logged as `ERROR: …`), and usage problems (unknown options, missing arguments, unknown service names) with `usageError` (exit 2). Exit 1 means an operation failed; 130 means interrupted.
- **Interrupts** — `main` installs `handleSignals`; loops over services check `interrupted()` between steps. SIGTERM is forwarded to tracked child processes; Ctrl-C already reaches them through the terminal. Cleanup paths (`stopServices`) intentionally ignore interrupts.
- **Persistent service containers** — Long-lived containers are *not* created with `--rm`; `stop`/`start` are meaningful and `down`/`rm` remove containers. One-off `run` uses `--rm`.
- **YAML-driven** — Reads the compose file from the current directory by default; `-f`/`--file` selects another. Relative paths (volumes, env_file) resolve against the compose file's directory, not the CWD.
- **Namespaced names** — Containers are `"<project>-<service>"` unless `container_name` is set. Project name precedence: `-p` → `COMPOSE_PROJECT_NAME` → top-level `name` → compose dir basename, then sanitized.
- **Config tracking** — Every container is labeled with `com.dgodd.container-compose.{project,service,config-hash}`. The hash is computed from the detached `container run` arguments (excluding tracking labels) whatever mode the container is actually run in (`DesiredConfigHash`), so `up`/`start` can detect and recreate changed containers, and a foreground run-to-completion container does not look changed. The project/service labels also drive `ps -a` and orphan removal via `container list`.

## Config pipeline (`config.go`)

1. Build an env map from `.env` + `os.Environ()` (shell wins).
2. Read the base file, expand `${VAR}` / `$VAR` (operators `:-`, `-`, `:?`, `?`, `:+`, `+`, and `$$` escape), decode to a generic map.
3. Find and deep-merge an override file (`<stem>.override<ext>`, both `.yml`/`.yaml` and `docker-compose`/`compose` stems). Maps merge, slices replace, scalars overwrite.
4. Decode into `Config`/`Service`, then resolve project name, `Service.Key` (raw name), `Service.Name` (container name).
5. `sortedServices` topologically sorts on **raw service keys** (dependencies first), appending cycles at the end.
6. Service `ports` and `volumes` accept both short and long syntax (`fields.go`) and are normalized at decode time: ports to the runtime's short string form, volumes to `ServiceVolume{Type, Source, Target, ReadOnly, NoCreateHostPath, Ignored}`. `Ignored` lists long-syntax sub-options the runtime cannot express; `Config.Warnings` reports them.
7. Service `networks` references and named volume sources are resolved to project-scoped runtime names (`<project>_<name>`, or `name:` if set); external resources are left as-is.

## `container inspect` JSON format

```json
[{
  "configuration": { "image": { "reference": "docker.io/library/redis:7-alpine" } },
  "status": {
    "state": "running",
    "networks": [{ "ipv4Address": "...", "ipv4Gateway": "...", "hostname": "...", "network": "..." }]
  }
}]
```

- `status.state` — `"running"` or another state when stopped. **Status is a nested object**, not a top-level string.
- `status.networks[].ipv4Address` / `ipv4Gateway` — network details.
- `configuration.image.reference` — used for image-mismatch detection on containers without a config-hash label.
- `configuration.labels` — holds the tracking labels, including the config hash.
- There is no exit status in the parts of the output this tool reads; a container's exit status is only known from an attached `run`/`start --attach`.
- Errors containing `container not found` become `ErrContainerNotFound` (wrapped), so callers can distinguish "not created" from a runtime failure.

## Runtime mapping notes

- Platforms pass through as `--platform linux/amd64` (the runtime supports `--os`/`--arch` too).
- Volumes are translated to `--mount type=bind|volume,...`; `:ro`/`read_only` becomes `readonly`, and `type: tmpfs` becomes `--tmpfs <target>`. `--mount` accepts only `type`, `source`, `target` and `readonly`, and `--tmpfs` only a path, so other long-syntax sub-options are warned about and ignored.
- Before `container run`, `prepareBindSources` creates missing bind sources as directories (as Compose does), or fails if `bind.create_host_path: false`. This also applies to `run -v`.
- The runtime can only bind-mount directories, so a bind of a regular file that another bind mount already exposes at the same container path is skipped (e.g. `.git/:/app/.git` beside `./:/app` in a git worktree, where `.git` is a file).
- The runtime passes everything after the image to the container's process, so every option, including the tracking labels, must come before the image. `buildRunArgs` returns options and positional arguments separately for this.
- String `command`/`entrypoint` values are split with shell quoting rules (`ShellCommand`), as Docker Compose does; lists are used as-is.
- `stop_grace_period` maps to `stop --time <seconds>`.
- `pull_policy` (`always`/`never`/`missing`) is enforced by `EnsureImage` before `container run`.
- Top-level `networks`/`volumes` are created on `up`/`start` (`container network|volume create`) when missing and labeled with the project; `down` removes labeled project networks, and `down -v` removes labeled volumes. External/named resources are not removed.
- Healthchecks run as `container exec <name> <probe>` through `OutputTimeout`; a probe that exceeds `timeout` (default 30s) is killed on our side and counts as a failure. Failures within `start_period` (polled every `start_interval`) don't count toward `retries`.
- Port long syntax is converted to `[host_ip:]published:target[/protocol]`; `mode` is Swarm-only and `name`/`app_protocol` are metadata, so they have no runtime effect.
- Registry auth failures during `run` trigger a one-time login + retry (`auth.go`); `login` logs in to each image's registry up front. `RunCaptureStderr` exists on `Runner` to support this.
- The runtime has no `--hostname`, `--privileged`, or `--add-host`; those fields are parsed, warned about, and ignored.
- After runtime commands, `versioncheck.go` compares `container --version` with the latest apple/container release and the tool's own `Version` with the latest container-compose release (24h cache, `CONTAINER_COMPOSE_DISABLE_VERSION_CHECK` opt-out). Dev builds skip the self-check. The `versionCheck` hook is stubbed in `TestMain` so tests stay offline.

## Commands

- **`start` / `up`** — For each selected service, in dependency order: skip it if a dependency failed, then wait for `service_healthy` dependencies; if running and unchanged, skip; if stopped, `container start`; if absent, `EnsureImage` then `container run --detach`. Containers whose config-hash label differs are stopped, removed, and recreated (`--force-recreate`/`--no-recreate` override this).
  - Services that another selected service depends on with `service_completed_successfully` go through `runToCompletion` instead: `container run` in the foreground (`RunOptions.Foreground`: no `--detach`, no `-i`) or `container start --attach`, and a non-zero exit fails them. If such a container is already running, the tool polls until it stops and treats it as successful, since the exit status isn't available.
  - `up` without `-d` then follows the logs of the long-running services (not run-to-completion ones); if that ends because of an interrupt, it stops them. `start` is always detached.
- **`stop`** — `container stop` in reverse dependency order. Defaults to all services (ignores profiles) unless names are given.
- **`restart`** — Stop if running, then start existing or create missing. Does not wait for healthchecks or run completion dependencies.
- **`down`** — Stop (if running) then `container delete`, reverse dependency order. `--remove-orphans` also deletes project containers for services no longer defined. Project-wide `down` removes labeled project networks; `-v` also removes labeled volumes.
- **`rm [-f]`** — Delete stopped containers; `--force` stops them first.
- **`status` / `ps` / `ls`** — Print a table from `container inspect`; `-a` adds project containers (including orphans) from `container list`. Exits non-zero if any selected service is not running.
- **`logs`** — Service names accepted; `-f` follows multiple services concurrently; `-n`/`--tail N` tails. Multiple services get `name | ` line prefixes via `prefixWriter`.
- **`exec <service> <cmd>`** — `container exec`, with `-i` and `-t` when attached to a TTY.
- **`run [--rm] [-v SRC:DST]... <service> [cmd...]`** — One-off attached `container run --rm` under `<name>-run-<pid>`. Options must come before the service name. `-v`/`--volume` adds mounts (parsed and resolved like compose volumes); `--rm` is accepted and ignored for Docker Compose compatibility. Waits for `service_healthy` dependencies first, but does not start dependencies.
- **`pull`** — `container image pull`, honoring platform.
- **`login`** — Log in to each distinct registry used by the selected services (ECR via AWS CLI; others via env vars or prompt), then retry a failed `run` once.
- **`config`** — Print resolved YAML via `Config.PrintableYAML`; does not touch the runtime.

## Testing

- `go build ./... && go vet ./... && go test ./...`
- `gofmt -l .` must be empty.
- Pure logic (interpolation, env files, volume/image translation, ordering, arg building) is covered without the runtime. Add tests there rather than shelling out.
- `fakeRunner` (in `test_helpers_test.go`) records calls (it is goroutine-safe) and can script responses. `runtimeRunner` answers the preflight check; `stubInterrupted` fakes Ctrl-C. `sleep` is stubbed in `TestMain` (and `now` per test) for health polling; `fakeRunner.timeouts` records probe deadlines.
- The fake `container` script approach (a shell script named `container` early on `PATH`) is useful for checking real-process behaviour such as signals and timeouts without the runtime.
- Run `go test -race ./...` when touching concurrent code (`logs -f`, attached `up`).

## Unfinished / TODO

- `restart` policies and `hostname`/`privileged`/`extra_hosts` are not supported by the runtime (warned and ignored).
- External or explicitly named networks/volumes are not created or removed; only resources carrying the project label are managed.
- Not yet verified against the real runtime: that attached `container run` and `container start --attach` return the container's exit status (`service_completed_successfully` relies on this).
- A run-to-completion dependency that is already running when `up` starts is treated as successful once it stops, because its exit status isn't available.
- A timed-out healthcheck probe kills the local `container exec` client; whether the process inside the container is stopped too is up to the runtime.
- `restart` and `run` don't run `service_completed_successfully` dependencies, and `restart` doesn't wait for healthchecks.
- Volume sub-options other than `bind.create_host_path` (`propagation`, `selinux`, `nocopy`, `subpath`, tmpfs `size`/`mode`, `consistency`) can't be expressed by the runtime; they are warned about and ignored.
