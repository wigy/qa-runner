package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
)

// ErrNotFound means the container, image or network does not exist.
var ErrNotFound = errors.New("not found")

// BuildOpts are the inputs of Engine.Build.
type BuildOpts struct {
	Tag          string
	Dockerfile   string // path of the Dockerfile
	ContextDir   string // build context directory
	DeploymentID string
	Args         map[string]string // build args
}

// RunOpts are the inputs of Engine.Run.
type RunOpts struct {
	Name         string
	Image        string
	Network      string
	DeploymentID string
	Env          map[string]string
	Command      []string
	Entrypoint   string   // overrides the image entrypoint when set
	Memory       string   // empty = unlimited
	CPUs         string   // empty = unlimited
	Aliases      []string // extra network aliases
	Volumes      []Volume // named volumes to mount
	CapAdd       []string // capabilities added back after --cap-drop=ALL
}

// Volume is a named volume mounted into a container. The volume is created
// by the engine with the deployment's labels.
type Volume struct {
	Name string
	Path string // mount path in the container
}

// ContainerState is the subset of docker inspect used by the Runner.
type ContainerState struct {
	Status   string // created, running, exited, ...
	Running  bool
	ExitCode int
	Health   string // "", starting, healthy or unhealthy
	IP       string // IP on the deployment network
}

// Engine is the container engine abstraction, faked in tests.
type Engine interface {
	Build(ctx context.Context, o BuildOpts, logw io.Writer) error
	Run(ctx context.Context, o RunOpts) (containerID string, err error)
	Inspect(ctx context.Context, id string) (ContainerState, error)
	Logs(ctx context.Context, id string, w io.Writer) error
	Stop(ctx context.Context, id string) error
	RemoveContainer(ctx context.Context, id string) error
	RemoveImage(ctx context.Context, tag string) error
	CreateNetwork(ctx context.Context, name, deploymentID string) error
	RemoveNetwork(ctx context.Context, name string) error
	// Exec runs a command inside a running container and returns its stdout.
	Exec(ctx context.Context, id string, cmd []string) ([]byte, error)
	RemoveVolume(ctx context.Context, name string) error
	// Create creates a container without starting it (docker create). With
	// CopyTo and Start it is the split form of Run.
	Create(ctx context.Context, o RunOpts) (containerID string, err error)
	// CopyTo copies a local file into a container at dst (docker cp).
	CopyTo(ctx context.Context, id, src, dst string) error
	// Start starts a created container.
	Start(ctx context.Context, id string) error
	// InspectImage returns the image's default entrypoint and command.
	InspectImage(ctx context.Context, image string) (ImageConfig, error)
	// CheckShell fails when the image has no POSIX sh.
	CheckShell(ctx context.Context, image string) error
}

// ImageConfig is the subset of docker image inspect used by the Runner.
type ImageConfig struct {
	Entrypoint []string
	Cmd        []string
}

// ExecError is a failed command; Output holds its stdout and stderr.
type ExecError struct {
	Cmd    string
	Err    error
	Output string
}

func (e *ExecError) Error() string {
	return fmt.Sprintf("%s: %v: %s", e.Cmd, e.Err, strings.TrimSpace(e.Output))
}

func (e *ExecError) Unwrap() error { return e.Err }

// execFunc runs a command and returns its stdout. On failure the error is an
// *ExecError whose Output holds stderr (and stdout).
type execFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

func defaultExec(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), &ExecError{Cmd: name + " " + strings.Join(args, " "), Err: err, Output: stderr.String() + stdout.String()}
	}
	return stdout.Bytes(), nil
}

// streamFunc runs a command, streaming its combined stdout and stderr to w.
type streamFunc func(ctx context.Context, w io.Writer, name string, args ...string) error

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func defaultStream(ctx context.Context, w io.Writer, name string, args ...string) error {
	tail := &tailBuffer{max: 4096}
	mw := io.MultiWriter(w, tail)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = mw
	cmd.Stderr = mw
	if err := cmd.Run(); err != nil {
		return &ExecError{Cmd: name + " " + strings.Join(args, " "), Err: err, Output: string(tail.buf)}
	}
	return nil
}

// DockerCLI implements Engine with the docker binary.
type DockerCLI struct {
	exec execFunc
	// stream is used by Build to stream output; when nil Build uses exec and
	// writes the output after the command ends.
	stream streamFunc
}

// NewDockerCLI returns an Engine running the docker binary from PATH.
func NewDockerCLI() *DockerCLI { return &DockerCLI{exec: defaultExec, stream: defaultStream} }

// notFoundCmd reports whether a "not found" failure of the docker command
// means a missing resource.
func notFoundCmd(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "stop", "rm", "rmi", "inspect":
		return true
	case "network", "volume":
		return len(args) > 1 && args[1] == "rm"
	}
	return false
}

func (d *DockerCLI) run(ctx context.Context, args ...string) ([]byte, error) {
	out, err := d.exec(ctx, "docker", args...)
	if err != nil && notFoundCmd(args) {
		var ee *ExecError
		text := err.Error()
		if errors.As(err, &ee) {
			text = ee.Output
		}
		low := strings.ToLower(text)
		if strings.Contains(low, "no such") || strings.Contains(low, "not found") {
			return out, fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return out, err
	}
	return out, err
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func labelArgs(id string) []string {
	return []string{"--label", LabelManaged + "=1", "--label", LabelDeployment + "=" + id}
}

// Build runs docker build, writing its output to logw.
func (d *DockerCLI) Build(ctx context.Context, o BuildOpts, logw io.Writer) error {
	args := []string{"build", "-t", o.Tag, "-f", o.Dockerfile, "--label", LabelManaged + "=1", "--label", LabelDeployment + "=" + o.DeploymentID}
	for _, k := range sortedKeys(o.Args) {
		args = append(args, "--build-arg", k+"="+o.Args[k])
	}
	args = append(args, o.ContextDir)
	if d.stream != nil {
		if err := d.stream(ctx, logw, "docker", args...); err != nil {
			return err
		}
		return nil
	}
	out, err := d.run(ctx, args...)
	_, _ = logw.Write(out)
	return err
}

// Run starts a detached container and returns its ID.
func (d *DockerCLI) Run(ctx context.Context, o RunOpts) (string, error) {
	return d.create(ctx, "run", o, "-d")
}

// Create creates a container without starting it and returns its ID.
func (d *DockerCLI) Create(ctx context.Context, o RunOpts) (string, error) {
	return d.create(ctx, "create", o)
}

func (d *DockerCLI) create(ctx context.Context, verb string, o RunOpts, extra ...string) (string, error) {
	args := append([]string{verb}, extra...)
	args = append(args, "--name", o.Name, "--network", o.Network)
	args = append(args, labelArgs(o.DeploymentID)...)
	args = append(args, "--cap-drop=ALL", "--security-opt", "no-new-privileges")
	for _, c := range o.CapAdd {
		args = append(args, "--cap-add", c)
	}
	for _, a := range o.Aliases {
		args = append(args, "--network-alias", a)
	}
	for _, v := range o.Volumes {
		args = append(args, "--mount", "type=volume,src="+v.Name+",dst="+v.Path+
			",volume-label="+LabelManaged+"=1,volume-label="+LabelDeployment+"="+o.DeploymentID)
	}
	if o.Memory != "" {
		args = append(args, "--memory", o.Memory)
	}
	if o.CPUs != "" {
		args = append(args, "--cpus", o.CPUs)
	}
	if o.Entrypoint != "" {
		args = append(args, "--entrypoint", o.Entrypoint)
	}
	for _, k := range sortedKeys(o.Env) {
		args = append(args, "-e", k+"="+o.Env[k])
	}
	args = append(args, o.Image)
	args = append(args, o.Command...)
	out, err := d.run(ctx, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// CopyTo copies the local file src to dst inside the container.
func (d *DockerCLI) CopyTo(ctx context.Context, id, src, dst string) error {
	_, err := d.run(ctx, "cp", src, id+":"+dst)
	return err
}

// Start starts a created container.
func (d *DockerCLI) Start(ctx context.Context, id string) error {
	_, err := d.run(ctx, "start", id)
	return err
}

// InspectImage returns the image's entrypoint and command.
func (d *DockerCLI) InspectImage(ctx context.Context, image string) (ImageConfig, error) {
	out, err := d.run(ctx, "inspect", "--type", "image", image)
	if err != nil {
		return ImageConfig{}, err
	}
	var res []struct {
		Config struct {
			Entrypoint []string
			Cmd        []string
		}
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return ImageConfig{}, fmt.Errorf("parse docker inspect: %w", err)
	}
	if len(res) == 0 {
		return ImageConfig{}, fmt.Errorf("inspect %s: %w", image, ErrNotFound)
	}
	return ImageConfig{Entrypoint: res[0].Config.Entrypoint, Cmd: res[0].Config.Cmd}, nil
}

// CheckShell runs "sh -c true" in a throwaway container of the image.
func (d *DockerCLI) CheckShell(ctx context.Context, image string) error {
	_, err := d.run(ctx, "run", "--rm", "--network", "none", "--entrypoint", "sh", image, "-c", "true")
	return err
}

// Inspect returns the state of a container.
func (d *DockerCLI) Inspect(ctx context.Context, id string) (ContainerState, error) {
	out, err := d.run(ctx, "inspect", "--type", "container", id)
	if err != nil {
		return ContainerState{}, err
	}
	var res []struct {
		State struct {
			Status   string
			Running  bool
			ExitCode int
			Health   *struct{ Status string }
		}
		NetworkSettings struct {
			Networks map[string]struct{ IPAddress string }
		}
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return ContainerState{}, fmt.Errorf("parse docker inspect: %w", err)
	}
	if len(res) == 0 {
		return ContainerState{}, fmt.Errorf("inspect %s: %w", id, ErrNotFound)
	}
	r := res[0]
	st := ContainerState{Status: r.State.Status, Running: r.State.Running, ExitCode: r.State.ExitCode}
	if r.State.Health != nil {
		st.Health = r.State.Health.Status
	}
	names := make([]string, 0, len(r.NetworkSettings.Networks))
	for n := range r.NetworkSettings.Networks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if ip := r.NetworkSettings.Networks[n].IPAddress; ip != "" {
			st.IP = ip
			break
		}
	}
	return st, nil
}

// Logs writes the container's logs to w.
func (d *DockerCLI) Logs(ctx context.Context, id string, w io.Writer) error {
	if d.stream != nil {
		// docker logs replays the container's stderr on its own stderr, so
		// stream both.
		return d.stream(ctx, w, "docker", "logs", id)
	}
	out, err := d.run(ctx, "logs", id)
	_, _ = w.Write(out)
	return err
}

// Stop stops a container.
func (d *DockerCLI) Stop(ctx context.Context, id string) error {
	_, err := d.run(ctx, "stop", id)
	return err
}

// RemoveContainer force-removes a container.
func (d *DockerCLI) RemoveContainer(ctx context.Context, id string) error {
	_, err := d.run(ctx, "rm", "-f", "-v", id)
	return err
}

// RemoveImage removes an image.
func (d *DockerCLI) RemoveImage(ctx context.Context, tag string) error {
	_, err := d.run(ctx, "rmi", tag)
	return err
}

// CreateNetwork creates the deployment's bridge network.
func (d *DockerCLI) CreateNetwork(ctx context.Context, name, deploymentID string) error {
	args := append([]string{"network", "create", "--driver", "bridge"}, labelArgs(deploymentID)...)
	_, err := d.run(ctx, append(args, name)...)
	return err
}

// RemoveNetwork removes a network.
func (d *DockerCLI) RemoveNetwork(ctx context.Context, name string) error {
	_, err := d.run(ctx, "network", "rm", name)
	return err
}

// Exec runs a command inside a container with docker exec.
func (d *DockerCLI) Exec(ctx context.Context, id string, cmd []string) ([]byte, error) {
	return d.run(ctx, append([]string{"exec", id}, cmd...)...)
}

// RemoveVolume removes a named volume.
func (d *DockerCLI) RemoveVolume(ctx context.Context, name string) error {
	_, err := d.run(ctx, "volume", "rm", name)
	return err
}
