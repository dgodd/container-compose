# container-compose

A lightweight alternative to `docker-compose` for macOS that manages containers using Apple's native `container` runtime instead of Docker.

It implements a practical subset of Compose: enough to define services, start and stop them, run one-off commands, and inspect status — without the Docker dependency.

## Prerequisites

- macOS with the [Apple `container` runtime](https://github.com/apple/container) installed and available on `$PATH`
- The container system must be running:

  ```sh
  container system start
  ```

- A compose file (`docker-compose.yml` by default; use `-f` to select another name)

Every runtime command performs a preflight check and tells you if the binary is missing or the system is not running.

## Installation

```sh
go install github.com/dgodd/container-compose@latest
```

From a checkout:

```sh
go build -o container-compose .
# optional: place it on your PATH
```

## Usage

```sh
container-compose [OPTIONS] <COMMAND> [ARGS]
```

### Global options

| Option | Description |
|---|---|
| `-f`, `--file <file>` | Compose file path (default: `docker-compose.yml`) |
| `-p`, `--project-name <name>` | Project name (default: see [Project names](#project-names)) |
| `--profile <name>` | Activate a profile; repeatable. `COMPOSE_PROFILES` is also honored (comma-separated). |
| `-h`, `--help` | Show help |
| `-v`, `--version` | Show version |

Options may also use the `--flag=value` form.

### Commands

| Command | Description |
|---|---|
| `up [services...]` | Create/start services, recreating containers whose configuration changed, then stream their logs. **Ctrl-C stops the services.** `-d`/`--detach` returns immediately instead. Supports `--force-recreate`, `--no-recreate`, and `--remove-orphans`. |
| `start [services...]` | Like `up -d`. Existing stopped containers are started; running ones are left alone. Named services include their dependencies. |
| `stop [services...]` | Stop services (dependents first). With no names, stops **all** services regardless of active profiles. |
| `restart [services...]` | Stop and start services, creating missing containers. |
| `down [services...]` | Stop and remove service containers. `--remove-orphans` also removes containers for services no longer defined; `-v`/`--volumes` also removes project volumes. |
| `rm [-f] [services...]` | Remove stopped containers. `--force` stops running containers first. |
| `status`, `ps`, `ls` | Print a `NAME/SERVICE/STATUS/IMAGE` table. `-a`/`--all` also shows project containers for services no longer in the file. Exits non-zero if any selected service is not running. |
| `logs [services...]` | Print logs. `-f`/`--follow` streams; `-n`/`--tail N` tails. With several services, each line is prefixed with the service name and following runs concurrently. |
| `exec <service> <cmd> [args...]` | Run a command in a running container (allocates a TTY when attached to one). |
| `run [--rm] [-v SRC:DST[:ro]]... <service> [cmd...]` | Run a one-off attached command in a throwaway container with a distinct name. `-v`/`--volume` adds bind mounts; `--rm` is accepted for Docker Compose compatibility (one-off containers are always removed). |
| `pull [services...]` | Pull service images. |
| `login [services...]` | Log in to the registries used by service images. ECR uses the AWS CLI; other registries use `CONTAINER_REGISTRY_USERNAME`/`CONTAINER_REGISTRY_PASSWORD` or a prompt. |
| `config` | Print the resolved configuration (after interpolation and overrides) and exit without touching the runtime. |

Every command accepts `--help`. Command options support `--flag value`, `--flag=value`, `-n5`, clustered short flags (`-fa`), and `--` to end option parsing.

`start`/`up`/`restart` pull images according to each service's `pull_policy` before creating a container. If a `run` fails with a registry authentication error (401/unauthorized/etc.), the tool attempts a `login` and retries once.

Containers are labeled with a hash of their resolved configuration. On `up`/`start`, a container whose configuration changed (image, environment, command, mounts, etc.) is stopped, removed, and recreated. Use `--force-recreate` to always recreate and `--no-recreate` to only start existing containers and report changes.

### Exit codes

`0` on success, `1` when a service operation fails (and for `status` when a service is not running), `2` for usage errors (unknown commands or options, missing arguments, unknown service names), `130` when interrupted.

### Interrupting

Ctrl-C (or SIGTERM) does not kill the tool mid-step: the running `container` command receives the signal, and multi-service commands stop before the next service. A second Ctrl-C exits immediately. After Ctrl-C, an attached `up` stops the services it started.

## Supported compose fields

| YAML field | Behavior |
|---|---|
| `services.<name>.image` | Required. |
| `services.<name>.platform` | Passed as `--platform` (e.g. `linux/amd64`). |
| `services.<name>.ports` | Short syntax is passed as `-p` (`[host-ip:]host-port:container-port[/protocol]`). Long syntax (`target`, `published`, `host_ip`, `protocol`) is converted to the short form. `mode` only matters to Swarm, and `name`/`app_protocol` are metadata, so they have no effect. |
| `services.<name>.environment` | Array or mapping form; passed as `--env`. Bare `- KEY` entries inherit from the host. |
| `services.<name>.env_file` | One or more env files, resolved relative to the compose file, overriding `.env`. Inline `environment` wins. |
| `services.<name>.volumes` | Short and long syntax. Bind mounts become `--mount type=bind` (relative sources resolve against the compose file); named volumes become `type=volume`. `:ro` / `read_only: true` map to `readonly`. Long-form `type: tmpfs` becomes `--tmpfs`. Missing bind sources are created as directories before the container is created, unless `bind.create_host_path: false` is set (then a missing source is an error). Other sub-options (`bind.propagation`, `bind.selinux`, `volume.nocopy`, `volume.subpath`, `tmpfs.size`, `tmpfs.mode`, `consistency`) cannot be expressed by the runtime and are ignored with a warning. |
| `services.<name>.command` | String (split with shell quoting rules) or list; appended after the image. |
| `services.<name>.entrypoint` | String (split with shell quoting rules) or list (exec form); the first element is passed as `--entrypoint`, the rest become leading args. |
| `services.<name>.working_dir` | Passed as `--workdir`. |
| `services.<name>.user` | Passed as `--user`. |
| `services.<name>.labels` | List or mapping; passed as `--label`. |
| `services.<name>.cap_add`, `cap_drop` | Passed as `--cap-add` / `--cap-drop`. |
| `services.<name>.tmpfs` | Passed as `--tmpfs`. |
| `services.<name>.dns` | Passed as `--dns`. |
| `services.<name>.networks` | Each entry is passed as `--network` (networks are not created). |
| `services.<name>.init` | Passed as `--init`. |
| `services.<name>.read_only` | Passed as `--read-only`. |
| `services.<name>.shm_size` | Passed as `--shm-size`. |
| `services.<name>.depends_on` | Short list or long mapping form. Used for startup ordering and dependency inclusion. `condition: service_healthy` waits for the dependency's healthcheck to pass. `condition: service_completed_successfully` runs the dependency in the foreground (`container run` without `--detach`, or `container start --attach` for an existing container) and only continues if it exits with status 0; an attached `up` does not follow its logs afterwards. If that dependency is already running, the tool waits for it to stop, but cannot see its exit status. A service is skipped if one of its dependencies failed. |
| `services.<name>.healthcheck` | `test` (string, `CMD`, `CMD-SHELL`, `NONE`), `interval`, `retries`, `start_period`, `start_interval`, `disable`. Run with `container exec` when a dependent uses `service_healthy`; failures during `start_period` do not count. A probe running longer than `timeout` (default 30s) is killed and counts as a failure. |
| `services.<name>.profiles` | Services are included when one of their profiles is active. |
| `services.<name>.pull_policy` | `always`, `never`, or `missing` (default). |
| `services.<name>.stop_grace_period` | Passed to `stop --time` (duration or seconds). |
| `services.<name>.deploy.resources.limits.memory` | Passed as `--memory`. |
| `services.<name>.deploy.resources.limits.cpus` | Passed as `--cpus`. |
| container_name | Used verbatim as the container name. |
| top-level `name` | Used as the project name when `-p`/`COMPOSE_PROJECT_NAME` are absent. |
| top-level `networks` | Created on `up`/`start` unless `external: true`. Service references resolve to `<project>_<name>`, or the explicit `name` if set. |
| top-level `volumes` | Created on `up`/`start` unless `external: true`. Named volume sources resolve to `<project>_<name>`, or the explicit `name` if set. |

### Parsed but not supported

These are accepted so existing files load, but they are ignored (a warning is printed): `restart`, `hostname`, `privileged`, `extra_hosts`, and the volume sub-options listed above. Other unknown fields are silently ignored.

## Variable interpolation and `.env`

`${VAR}`, `$VAR`, and the Compose operators `:-`, `-`, `:?`, `?`, `:+`, `+` are expanded in compose and override files. `$$` escapes a literal `$`.

Values come from a `.env` file next to the compose file, overlaid by the process environment (the shell wins).

## Project names

Container names are `<project>-<service>` unless `container_name` is set. The project name is resolved in this order:

1. `-p` / `--project-name`
2. `COMPOSE_PROJECT_NAME`
3. top-level `name` in the compose file
4. the compose file's directory name

The result is lowercased and sanitized to valid container-name characters.

## Project tracking and orphans

Every container is labeled with `com.dgodd.container-compose.project` and `.service`. `ps -a` lists all containers for the project, including **orphans** (containers whose service has been removed from the compose file). Pass `--remove-orphans` to `up`/`start` or `down` to stop and delete them.

## Networks and volumes

Top-level `networks` and `volumes` are created on `up`/`start` (unless `external: true`) and labeled with the project. Runtime names are `<project>_<name>` unless a `name` is set, and service references (including named volume sources) are resolved accordingly. `down` removes project networks it created; `down -v` additionally removes project volumes. Resources that are declared `external` or given an explicit `name` are not removed.

## Override files

Alongside the base file, the tool looks for `<stem>.override<ext>` (for both `.yml`/`.yaml` and both `docker-compose`/`compose` stems) and deep-merges it. Maps merge recursively, slices are replaced, and scalars are overwritten.

## How it works

The tool shells out to Apple's `container` binary with commands like:

```sh
container inspect <name>
container run --detach --name <name> --mount type=bind,source=<abs>,target=<path> <image>
container start <name>
container stop <name>
container delete <name>
```

Service containers are **persistent**: they are not created with `--rm`, so `stop`/`start` work as expected. Use `down` or `rm` to remove them. One-off `run` containers use `--rm`.

Set `CONTAINER_COMPOSE_DNS_DOMAIN` to pass `--dns-domain <domain>` to the runtime; no DNS domain is configured by default.

## Version check

After any runtime command (not `config`), the tool compares:

- the local `container --version` with the latest [apple/container release](https://github.com/apple/container/releases), and
- its own version with the latest [container-compose release](https://github.com/dgodd/container-compose/releases).

If either differs, it prints a notice with a link at the end of the command. Latest releases are fetched from the GitHub API and cached for 24 hours. Development builds (`Version == "dev"`) skip the self-check. Set `CONTAINER_COMPOSE_DISABLE_VERSION_CHECK=1` to disable all checks.

## Development

```sh
gofmt -l .
go vet ./...
go test ./...
```

CI runs the same checks before building the darwin/amd64 and darwin/arm64 binaries.

## License

See [LICENSE](LICENSE).
