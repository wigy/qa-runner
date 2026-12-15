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
