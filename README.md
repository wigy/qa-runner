# QA Runner

See [VISION.md](VISION.md) for the overview.

## Development

Build:

    go build ./cmd/qa-runner

Test:

    go test ./...

The service listens on `QA_RUNNER_LISTEN` (default `:8080`); `GET /healthz` returns `{"status":"ok"}`.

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
