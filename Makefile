SUPERVISOR := internal/runner/embedded/qa-supervisor

.PHONY: supervisor build test test-docker
# The supervisor is a static binary embedded into the runner (go:embed).
supervisor:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(SUPERVISOR) ./cmd/qa-supervisor

build: supervisor
	go build -o bin/qa-runner ./cmd/qa-runner

test: supervisor
	go test ./...

# Also runs real deployments with the local Docker.
test-docker: supervisor
	QA_RUNNER_DOCKER_TESTS=1 go test -count=1 ./...
