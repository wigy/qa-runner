# QA Runner

See [VISION.md](VISION.md) for the overview.

## Development

Build:

    go build ./cmd/qa-runner

Test:

    go test ./...

The service listens on `QA_RUNNER_LISTEN` (default `:8080`); `GET /healthz` returns `{"status":"ok"}`.

Per-deployment workspaces (checked-out source in `<id>/src`, temporary credentials in `<id>/secrets`) live under `QA_RUNNER_WORKDIR` (default `/var/lib/qa-runner/workspaces`, created with mode 0700). Deployment IDs must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`.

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
