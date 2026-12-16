package runner

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wigy/qa-runner/internal/supervisor"
)

// supervisorFS holds the static qa-supervisor binary, built by "make
// supervisor" before the runner is built. Without it supervised deployments
// fail to start with a clear error; the rest of the runner is unaffected.
//
//go:embed all:embedded
var supervisorFS embed.FS

const (
	supervisorEmbedPath = "embedded/qa-supervisor"
	// SupervisorPath is where the supervisor is copied inside the container.
	SupervisorPath = "/qa-supervisor"
)

// embeddedSupervisor reads the embedded binary; tests replace it.
var embeddedSupervisor = func() ([]byte, error) { return supervisorFS.ReadFile(supervisorEmbedPath) }

func (r *Runner) supervisorBinary() ([]byte, error) {
	if r.supervisorBin != nil {
		return r.supervisorBin, nil
	}
	b, err := embeddedSupervisor()
	if err != nil || len(b) == 0 {
		return nil, errors.New("qa-supervisor is not embedded in this runner build (run `make build`)")
	}
	return b, nil
}

// shQuote quotes s for POSIX sh.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// mainCommand resolves the main process as one shell command: the image's
// entrypoint followed by Command, or by the image's Cmd when Command is empty.
func mainCommand(img ImageConfig, command []string) (string, error) {
	args := append([]string(nil), img.Entrypoint...)
	if len(command) > 0 {
		args = append(args, command...)
	} else {
		args = append(args, img.Cmd...)
	}
	if len(args) == 0 {
		return "", errors.New("image has no entrypoint or command to supervise")
	}
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shQuote(a)
	}
	return "exec " + strings.Join(q, " "), nil
}

// runSupervised creates the container with the supervisor as its entrypoint,
// copies the supervisor in and starts it.
func (r *Runner) runSupervised(ctx context.Context, d Deployment, o RunOpts) (string, error) {
	seen := map[string]bool{"main": true}
	for _, p := range d.Processes {
		if p.Name == "" || strings.ContainsAny(p.Name, "[] \t\r\n") || strings.TrimSpace(p.Command) == "" {
			return "", fmt.Errorf("invalid extra process %q: name and command are required, and the name must not contain spaces or brackets", p.Name)
		}
		if seen[p.Name] {
			return "", fmt.Errorf("duplicate process name %q", p.Name)
		}
		seen[p.Name] = true
	}
	bin, err := r.supervisorBinary()
	if err != nil {
		return "", err
	}
	if err := r.Engine.CheckShell(ctx, o.Image); err != nil {
		return "", fmt.Errorf("extra processes need a POSIX sh in the image: %w", err)
	}
	img, err := r.Engine.InspectImage(ctx, o.Image)
	if err != nil {
		return "", fmt.Errorf("inspect image: %w", err)
	}
	mainCmd, err := mainCommand(img, d.Command)
	if err != nil {
		return "", err
	}
	entries := []supervisor.Entry{{Name: "main", Command: mainCmd}}
	for _, p := range d.Processes {
		entries = append(entries, supervisor.Entry{Name: p.Name, Command: p.Command})
	}
	js, err := json.Marshal(entries)
	if err != nil {
		return "", err
	}
	env := make(map[string]string, len(o.Env)+1)
	for k, v := range o.Env {
		env[k] = v
	}
	env[supervisor.EnvProcesses] = string(js)
	o.Env = env
	o.Entrypoint = SupervisorPath
	o.Command = nil

	dir, err := os.MkdirTemp("", "qa-supervisor-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "qa-supervisor")
	if err := os.WriteFile(src, bin, 0o755); err != nil {
		return "", err
	}
	id, err := r.Engine.Create(ctx, o)
	if err != nil {
		return "", err
	}
	if err := r.Engine.CopyTo(ctx, id, src, SupervisorPath); err != nil {
		return "", fmt.Errorf("copy supervisor: %w", err)
	}
	if err := r.Engine.Start(ctx, id); err != nil {
		return "", fmt.Errorf("start container: %w", err)
	}
	return id, nil
}
