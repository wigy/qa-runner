# QA Runner with the tools it runs: docker (client only), git and ssh.
# It controls the host's Docker through its socket and reaches deployments
# on their own networks, so it runs with the host's network: see README.md.
FROM golang:1.26-alpine AS build
RUN apk add --no-cache make
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN make supervisor && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /qa-runner ./cmd/qa-runner

FROM docker:28-cli
ARG VERSION=dev
LABEL org.opencontainers.image.version=$VERSION
RUN apk add --no-cache git openssh-client ca-certificates
COPY --from=build /qa-runner /usr/local/bin/qa-runner
ENV QA_RUNNER_CONFIG=/etc/qa-runner/config.yml QA_RUNNER_LOG_DIR=/var/lib/qa-runner/logs
VOLUME /var/lib/qa-runner
ENTRYPOINT ["/usr/local/bin/qa-runner"]
