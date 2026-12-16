# QA Runner

See [VISION.md](VISION.md) for the overview.

## Development

Build:

    go build ./cmd/qa-runner

The runner embeds a static `qa-supervisor` binary (`go:embed`), so build it first. `make build` does both:

    make supervisor   # CGO_ENABLED=0 build of ./cmd/qa-supervisor into internal/runner/embedded/
    make build

Test:

    make test         # or `go test ./...`
    make test-docker  # also launches real deployments with the local Docker

CI runs `make supervisor`, `go vet ./...`, `go test -race ./...` with the Docker tests on, and `docker build`. Without the embedded binary everything compiles and the tests without Docker pass, but deployments with extra processes fail to start.

`internal/service` connects the parts: it implements the Deployment Manager's ports (fetcher, manifests, builder, router, initializer) and the Control API's manager with the packages that do the work. `TestDeployments` there drives the whole service through the API and the proxy.

The service listens on `listen` from the config (default `:8080`); `GET /healthz` returns `{"status":"ok"}`.

Per-deployment workspaces (checked-out source in `<id>/src`, temporary credentials in `<id>/secrets`) live under `workdir` from the config (default `/var/lib/qa-runner/workspaces`, created with mode 0700). Deployment IDs must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`.

## Running it

Docker must be installed on the server. QA Runner runs in a container of its own that controls the host's Docker:

```sh
docker build -t qa-runner .
docker run -d --name qa-runner --restart unless-stopped --network host \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /etc/qa-runner:/etc/qa-runner:ro \
  -v qa-runner-data:/var/lib/qa-runner \
  qa-runner
```

- `/etc/qa-runner/config.yml` is the configuration below.
- `--network host` is needed: the proxy reaches deployments by their addresses on their own Docker networks.
- `/var/lib/qa-runner` keeps the deployment records, so running deployments stay reachable when QA Runner restarts. Deployments aren't started again after the server itself restarts; they are reported as `failed`.
- **Access to the Docker socket is as good as root on the server**, and QA Runner builds and runs the code it is asked to. Use a server for nothing else, and give API tokens only to Shipwerk.
- API requests carry repository credentials. Put a proxy with HTTPS in front of the Control API, and don't expose `listen` itself.

## Configuration

The runner reads a YAML file whose path is in `QA_RUNNER_CONFIG` (`internal/config`). Parsing is strict (unknown keys are errors) and all problems are reported together with their field names. If the variable is unset, defaults plus env overrides are used, but `domain` and `credentials` are required, so startup fails without them.

```yaml
listen: ":8080"                  # Control API; default ":8080"
proxy_listen: ":80"              # wildcard proxy; default ":80"
url_scheme: http                 # of deployments' public URLs: http (default) or https
workdir: /var/lib/qa-runner/workspaces   # default shown; everything else in it is removed
state_dir: /var/lib/qa-runner/state      # deployment records; default "state" next to workdir
domain: qa.example.com           # required: wildcard base domain (lowercase DNS name, no scheme, `*.` or port)
limits:
  max_deployments: 10            # concurrent, >= 1 (default 10)
  memory_mb_per_deployment: 1024 # 0 = unlimited
  cpus_per_deployment: 1.0       # 0 = unlimited
expiry:
  default_ttl: 24h               # default 24h
  max_ttl: 72h                   # default 72h, >= default_ttl
  cleanup_interval: 5m           # default 5m
credentials:                     # required, at least one
  - name: shipwerk-main          # unique, [a-z0-9][a-z0-9_-]*
    token_file: /etc/qa-runner/shipwerk-main.token   # or `token:` inline; exactly one
sidecars:                        # replaces the default catalog if present
  postgres:                      # only postgres is supported
    versions: ["14", "15", "16"]
    default_version: "16"        # default: last listed version
```

Env overrides: `QA_RUNNER_LISTEN` overrides `listen`, `QA_RUNNER_PROXY_LISTEN` overrides `proxy_listen`, `QA_RUNNER_WORKDIR` overrides `workdir`.

## Wildcard proxy

Deployments are reached by subdomains of `domain` only. A second HTTP listener (`proxy_listen`) routes requests by `Host` header to the registered deployment (`internal/routing`).

Responses: unknown host `404` ("no such deployment"), deployment without upstream yet `503` with `Retry-After: 5`, unreachable upstream `502`. The original `Host` is preserved and `X-Forwarded-*` headers are set. WebSockets work; there is no response timeout.

DNS needs a wildcard record, e.g. `*.qa.example.com` pointing at the server. The runner serves plain HTTP: TLS for the wildcard certificate must be terminated by an external front proxy or load balancer that forwards the original `Host` header; set `url_scheme: https` then, so that deployments' URLs say so. The front proxy needs a wildcard certificate, or one per deployment on demand: `GET /certificate?domain=<name>` on the Control API answers `200` for the base domain and existing deployments and `404` otherwise, as Caddy's `on_demand_tls` `ask` expects. `deploy/` has a Compose setup that does this. The Control API listens separately and is never reachable via a wildcard subdomain.

Tokens must be at least 16 characters (trailing whitespace is trimmed). Prefer `token_file` and keep the config and token files readable only by the runner user (mode 0600). Tokens are never logged or printed.

## Seed command

After the service and its dependencies have started and before a deployment is reported running, the Test Data Initializer (`internal/seed`) runs the project's seed command inside the service container via `sh -c`.

- The command is optional: if the manifest does not define one (or it is blank), seeding is skipped.
- The command inherits the container environment (manifest `env`, dependency variables such as `DATABASE_URL`) plus `QA_DEPLOYMENT_ID`, `QA_GIT_HASH`, `QA_PROJECT` and `QA_PUBLIC_URL`. The `QA_*` variables win on conflict.
- The default timeout is 5 minutes. Output (stdout and stderr) is captured, keeping the last 64 KiB.
- A non-zero exit, timeout or exec error fails the seed; the result carries the exit code and output.

## Project manifest

A project describes how to build, run and seed its service in `qa-runner.yml` in the repository root (max 64 KiB). Parsing is strict: unknown fields are rejected, and all problems are reported together with their field path (`internal/manifest`).

```yaml
version: 1                 # required, only 1 is supported
service:                   # exactly one service for now
  build:
    context: .             # relative path, default "."; must stay inside the repo
    dockerfile: Dockerfile # default "Dockerfile"; must stay inside the repo
    args: {KEY: value}     # optional build args
  port: 8080               # required, 1-65535; the container port for public traffic
  env:                     # optional static env vars (QA_ prefix is reserved)
    LOG_LEVEL: debug
  ready:                   # optional readiness check
    path: /healthz         # HTTP GET on `port`, must start with "/"
    timeout: 60s           # default 60s, max 10m
  processes:               # optional extra processes in the same container
    - name: worker
      command: ["./worker"]
  dependencies:
    embedded: [sqlite]     # informational (allowed value: sqlite)
    sidecars:
      - name: db           # unique, matches [a-z][a-z0-9_]{0,31}
        type: postgres
        version: "16"
  seed:
    command: "./seed.sh"   # optional, run by sh -c
    timeout: 5m            # optional, max 30m
```

Environment injected by the runner: `QA_PUBLIC_URL`, `QA_DEPLOYMENT_ID`, `QA_GIT_HASH` and `QA_PROJECT` (service and seed command), and for each sidecar `<name>` the variables `QA_SIDECAR_<NAME>_URL`, `_HOST`, `_PORT`, `_USER`, `_PASSWORD` and `_DATABASE` (`<NAME>` is the uppercased name). Without `ready`, the service is ready when its TCP port accepts connections. A future version 2 may add `services:`; version 1 manifests stay valid.

The Deployment Manager calls `manifest.Load`, then `Spec.ValidateAgainst(catalog)`, and reports any error to Shipwerk. The `Catalog` interface (`Versions(type) ([]string, bool)`) is satisfied by the Server Configuration module; `MapCatalog` is a simple implementation. Types are lowercase and case-sensitive (`postgres`), and versions match exactly against the concrete versions the catalog lists (e.g. `"15"`, `"16"`; `"16"` does not match `"16.3"`). Failures wrap `ErrUnavailableSidecar` and are also a `*ValidationError` (`errors.Is(err, manifest.ErrInvalid)`). SQLite is not a sidecar; use `dependencies.embedded: [sqlite]`.

## Routing

Each deployment gets a subdomain of the wildcard domain, named
`<short-hash>-<project-slug>`, e.g. `abc123def456-myproj.qa.example.com`.

- The short hash is the first 12 characters of the git hash, lowercased.
- The project slug is the lowercased project name; each run of characters
  outside `[a-z0-9]` becomes a single `-`, leading and trailing `-` are
  trimmed, and an empty result becomes `app`.
- The label is at most 63 characters; the slug is truncated as needed.
- If the label is taken by another deployment, `-2`, `-3`, ... is appended
  (the suffix counts toward the 63-character limit). The first free label wins.
- Releasing a deployment frees its label for reuse.

## Docker requirement

`internal/runner` builds and runs deployments by shelling out to the `docker` binary, so Docker must be installed and usable by the user running qa-runner. Each deployment gets its own bridge network `qa-<ID>` and a container `qa-<ID>-svc` with no published ports; the routing proxy must be able to reach container IPs on those networks. Build logs are written to `<QA_RUNNER_LOG_DIR>/<ID>/build.log` (default: a directory under the system temp dir) and are not deleted on teardown.

## Source fetching

`internal/source` fetches a repository at an exact full commit hash (40 or 64 hex characters) into the workspace's `src` directory. Credentials are `none`, an HTTPS `token` (sent as a basic-auth header through git's environment config, never in argv, the remote URL or `.git/config`) or an `ssh_key` (including GitHub deploy keys; written to the workspace secrets directory only for the duration of the fetch). Git output and errors are redacted.

- `QA_RUNNER_FETCH_TIMEOUT` sets the timeout for a whole fetch as a Go duration (default `5m`).
- Requires `git` >= 2.31 on the host (and `openssh-client` for SSH repositories). There is no Dockerfile in this repository, so install them wherever the runner is deployed.
- Every deployment does a fresh fetch; there is no repository cache.

### PostgreSQL sidecars

A deployment may request a PostgreSQL sidecar (`qa-<ID>-postgres`, network alias `postgres`, data in volume `qa-<ID>-pgdata`), never published or routed. The offered versions come from `sidecars` in the configuration; other versions are rejected before anything is created. Start waits up to 60 s for `pg_isready`, then starts the service with `DATABASE_URL` and `PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`, `PGDATABASE`, and the same as `QA_SIDECAR_<NAME>_*` (the manifest cannot override them). The password is random per deployment. Teardown removes the sidecar and its volume before the network. A failed Start removes everything it created except the image.

## Control API

All `/v1` routes require `Authorization: Bearer <token>`. Errors look like
`{"error":{"code":"...","message":"..."}}`.

```sh
# Launch (returns 202 and Location: /v1/deployments/{id}); ttl is optional, max 72h
curl -X POST localhost:8080/v1/deployments -H "Authorization: Bearer $TOKEN" \
  -d '{"repo":"https://git.example.com/app.git","credentials":"...","hash":"88ca9684b728e0b0c3d5a1f20e4c6b7a8d9e0f12","ttl":"48h"}'

# Poll status
curl localhost:8080/v1/deployments/$ID -H "Authorization: Bearer $TOKEN"

# Shut down (idempotent)
curl -X DELETE localhost:8080/v1/deployments/$ID -H "Authorization: Bearer $TOKEN"

# Request again after expired/stopped: new id, credentials required, 409 if still active
curl -X POST localhost:8080/v1/deployments/$ID/restart -H "Authorization: Bearer $TOKEN" \
  -d '{"credentials":"...","ttl":"24h"}'
```

Every launch creates a new deployment. `repo` must be an `https://` URL and `hash` a full commit hash. `credentials` is an access token for the repository, empty for a public one. Credentials are never returned or stored.

`status` goes `queued`, `building`, `starting`, `initializing_data` (only with a seed command), `running`, and ends as `stopped`, `expired` or `failed` with a `failure_reason`; `stopping` is shown while a slow teardown goes on. `url` is where the deployment is reached. A running deployment whose service ends turns `failed` when it is next polled. When `max_deployments` run and as many wait, a launch gets `503` with the code `busy`.

### Extra processes

`Deployment.Processes` (`name` + shell `command`) run inside the single service container next to the main process. When there are none, the container is started with plain `docker run` and no supervisor is involved.

Otherwise Start creates the container with `docker create`, copies the embedded `qa-supervisor` to `/qa-supervisor` with `docker cp`, overrides the entrypoint to it and starts it. The supervisor gets `QA_PROCESSES`, a JSON list of `{name, command}` whose first entry is the main process: the image's entrypoint followed by `Command` (or the image's `Cmd`), resolved by the runner from `docker inspect`.

- Each process runs with `sh -c`; its stdout/stderr lines are prefixed `[name] ` (the main process is `main`).
- SIGTERM is forwarded to all processes; after 10 s the rest are killed.
- When the main process exits, the others are stopped and the supervisor exits with the main's exit code.
- An extra process exiting non-zero is restarted up to 3 times, 1 s apart; after that the supervisor exits 1, so the deployment shows as `failed`. An extra exiting 0 is not restarted.
- **Limit:** the image must contain a POSIX `sh`. Start checks this (`docker run --entrypoint sh <image> -c true`) and fails with a clear error otherwise. The image's original ENTRYPOINT/CMD must be set or `Command` given.
