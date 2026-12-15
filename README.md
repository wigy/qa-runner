# QA Runner

See [VISION.md](VISION.md) for the overview.

## Development

Build:

    go build ./cmd/qa-runner

Test:

    go test ./...

The service listens on `QA_RUNNER_LISTEN` (default `:8080`); `GET /healthz` returns `{"status":"ok"}`.
