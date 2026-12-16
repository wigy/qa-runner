SUPERVISOR := internal/runner/embedded/qa-supervisor

.PHONY: supervisor build test
# The supervisor is a static binary embedded into the runner (go:embed).
supervisor:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(SUPERVISOR) ./cmd/qa-supervisor

build: supervisor
	go build -o bin/qa-runner ./cmd/qa-runner

test: supervisor
	go test ./...
