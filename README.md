# QA Runner

See [VISION.md](VISION.md) for the overview.

## Development

Build:

    go build ./cmd/qa-runner

Test:

    go test ./...

The service listens on `QA_RUNNER_LISTEN` (default `:8080`); `GET /healthz` returns `{"status":"ok"}`.

## Docker requirement

`internal/runner` builds and runs deployments by shelling out to the `docker` binary, so Docker must be installed and usable by the user running qa-runner. Each deployment gets its own bridge network `qa-<ID>` and a container `qa-<ID>-svc` with no published ports; the routing proxy must be able to reach container IPs on those networks. Build logs are written to `<QA_RUNNER_LOG_DIR>/<ID>/build.log` (default: a directory under the system temp dir) and are not deleted on teardown.
