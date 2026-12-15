// Package seed runs the project's seed command inside the service container.
package seed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	// DefaultTimeout is used when Config.Timeout is zero.
	DefaultTimeout = 5 * time.Minute
	// DefaultMaxOutput is used when Config.MaxOutputBytes is zero.
	DefaultMaxOutput = 64 * 1024
)

var (
	// ErrSeedFailed is returned (wrapped) when the command exits non-zero.
	ErrSeedFailed = errors.New("seed command failed")
	// ErrSeedTimeout is returned (wrapped) when the command exceeds its timeout.
	ErrSeedTimeout = errors.New("seed command timed out")
)

// ExecRequest describes a command to run in a container.
type ExecRequest struct {
	ContainerID string
	Command     []string // argv
	Env         map[string]string
}

// ExecResult is the outcome of an exec.
type ExecResult struct {
	ExitCode int
	Output   []byte // combined stdout+stderr
}

// Executor runs a command in a running container, writing combined output to
// out. It must honour ctx cancellation by killing the exec'd process as far
// as the runtime allows.
type Executor interface {
	Exec(ctx context.Context, req ExecRequest, out io.Writer) (exitCode int, err error)
}

// Config is the seed configuration from the manifest.
type Config struct {
	Command        string        // empty = none
	Timeout        time.Duration // 0 => DefaultTimeout
	MaxOutputBytes int           // 0 => DefaultMaxOutput; the tail is kept
}

// Deployment identifies the deployment being seeded.
type Deployment struct {
	ID, Hash, Project, URL, ContainerID string
}

// Status is the outcome category of Run.
type Status string

const (
	StatusSkipped   Status = "skipped"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusTimeout   Status = "timeout"
)

// Result is the outcome of Run.
type Result struct {
	Status    Status
	ExitCode  int
	Output    string // possibly truncated, keeps the last MaxOutputBytes
	Truncated bool
	Duration  time.Duration
	Err       error // nil when skipped or succeeded
}

// Initializer runs seed commands.
type Initializer struct {
	exec Executor
}

// New returns an Initializer using exec.
func New(exec Executor) *Initializer {
	return &Initializer{exec: exec}
}

// Run executes the seed command in the deployment's container.
func (i *Initializer) Run(ctx context.Context, d Deployment, cfg Config) Result {
	cmd := strings.TrimSpace(cfg.Command)
	if cmd == "" {
		return Result{Status: StatusSkipped}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxOut := cfg.MaxOutputBytes
	if maxOut <= 0 {
		maxOut = DefaultMaxOutput
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	buf := newTailBuffer(maxOut)
	req := ExecRequest{
		ContainerID: d.ContainerID,
		Command:     []string{"sh", "-c", cmd},
		Env: map[string]string{
			"QA_DEPLOYMENT_ID": d.ID,
			"QA_GIT_HASH":      d.Hash,
			"QA_PROJECT":       d.Project,
			"QA_PUBLIC_URL":    d.URL,
		},
	}

	start := time.Now()
	code, err := i.exec.Exec(execCtx, req, buf)
	res := Result{
		ExitCode:  code,
		Duration:  time.Since(start),
		Output:    string(buf.Bytes()),
		Truncated: buf.Truncated(),
	}

	switch {
	case ctx.Err() != nil:
		// Parent cancelled (or its own deadline passed).
		res.Status, res.Err = StatusFailed, ctx.Err()
	case errors.Is(execCtx.Err(), context.DeadlineExceeded):
		res.Status = StatusTimeout
		res.Err = fmt.Errorf("%w after %s", ErrSeedTimeout, timeout)
	case err != nil:
		res.Status = StatusFailed
		res.Err = fmt.Errorf("seed exec: %w", err)
	case code != 0:
		res.Status = StatusFailed
		res.Err = fmt.Errorf("%w: exit code %d", ErrSeedFailed, code)
	default:
		res.Status = StatusSucceeded
	}
	return res
}
