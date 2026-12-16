// Package runner builds a deployment's container image and runs its single
// service container, isolated from other deployments.
//
// Each deployment gets its own user-defined bridge network "qa-<ID>" and a
// service container "qa-<ID>-svc" that publishes no host ports. The service's
// internal address (the container IP on that network plus the service port) is
// returned in ServiceInfo; the routing proxy resolves the service through it
// and must be able to reach the network.
//
// The package shells out to the docker binary, so Docker must be installed and
// the user running qa-runner must be allowed to use it.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Label keys put on every container, image and network created here.
const (
	LabelManaged    = "qa-runner"
	LabelDeployment = "qa-runner.deployment"
)

// Health is the state of a deployment as seen by the Deployment Manager.
type Health string

// Health values.
const (
	HealthBuilding Health = "building"
	HealthStarting Health = "starting"
	HealthRunning  Health = "running"
	HealthFailed   Health = "failed"
	HealthStopped  Health = "stopped"
)

// Deployment is the input describing what to build and run. The manifest
// module fills it in.
type Deployment struct {
	ID           string // unique, lowercase DNS-safe
	SourceDir    string // checked-out source
	Dockerfile   string // path inside SourceDir, default "Dockerfile"
	BuildContext string // path inside SourceDir, default "."
	BuildArgs    map[string]string
	Port         int // port the service listens on in the container
	Env          map[string]string
	Command      []string // optional command override
	Sidecars     []Sidecar
	// Processes are extra commands run inside the service container next to
	// the main process (Command, or the image's own command). They need a POSIX
	// sh in the image.
	Processes []Process
}

// Process is an extra process of the service container. Command runs with
// "sh -c" and its output is prefixed with "[Name] " in the container log.
type Process struct {
	Name    string
	Command string
}

// ServiceInfo is the internal address of a started service, for routing.
type ServiceInfo struct {
	ContainerID string
	Host        string
	Port        int
}

// Limits are optional per-container resource limits. Empty means unlimited.
type Limits struct {
	Memory string // e.g. "512m"
	CPUs   string // e.g. "1.5"
}

var idRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// NetworkName returns the network name of a deployment.
func NetworkName(id string) string { return "qa-" + id }

// ContainerName returns the service container name of a deployment.
func ContainerName(id string) string { return "qa-" + id + "-svc" }

// ImageTag returns the image tag of a deployment.
func ImageTag(id string) string { return "qa-runner/" + id + ":latest" }

type deployState struct {
	dep      Deployment
	building bool
	buildErr error
	startErr error
}

// Runner builds and runs deployments through an Engine.
type Runner struct {
	Engine Engine
	LogDir string // build logs go to <LogDir>/<ID>/build.log
	Limits Limits
	// Catalog maps sidecar kinds and versions to images. Nil means StaticCatalog.
	Catalog SidecarCatalog

	// Sidecar readiness polling; zero values mean the defaults.
	readyTimeout  time.Duration
	readyInterval time.Duration

	// dial is the TCP probe used when the image has no HEALTHCHECK.
	dial func(ctx context.Context, addr string) error

	// supervisorBin overrides the embedded supervisor binary (tests).
	supervisorBin []byte

	mu    sync.Mutex
	state map[string]*deployState
}

// New returns a Runner. An empty logDir defaults to a directory under os.TempDir().
func New(e Engine, logDir string) *Runner {
	if logDir == "" {
		logDir = filepath.Join(os.TempDir(), "qa-runner-logs")
	}
	return &Runner{Engine: e, LogDir: logDir}
}

// get returns a copy of the deployment's state taken under the lock, or nil.
func (r *Runner) get(id string) *deployState {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.state[id]
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

func (r *Runner) update(id string, f func(*deployState)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == nil {
		r.state = map[string]*deployState{}
	}
	s := r.state[id]
	if s == nil {
		s = &deployState{}
		r.state[id] = s
	}
	f(s)
}

func (d Deployment) validate() error {
	if !idRe.MatchString(d.ID) {
		return fmt.Errorf("invalid deployment id %q", d.ID)
	}
	return nil
}

// inside joins rel to base and rejects results escaping base.
func inside(base, rel string) (string, error) {
	p := filepath.Join(base, rel)
	r, err := filepath.Rel(base, p)
	if err != nil || filepath.IsAbs(rel) || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes source directory", rel)
	}
	return p, nil
}

func (r *Runner) buildLogPath(id string) string {
	return filepath.Join(r.LogDir, id, "build.log")
}

// Build builds the deployment's image, streaming output to the build log file.
func (r *Runner) Build(ctx context.Context, d Deployment) error {
	if err := d.validate(); err != nil {
		return err
	}
	df, bc := d.Dockerfile, d.BuildContext
	if df == "" {
		df = "Dockerfile"
	}
	if bc == "" {
		bc = "."
	}
	dfPath, err := inside(d.SourceDir, df)
	if err != nil {
		return err
	}
	ctxDir, err := inside(d.SourceDir, bc)
	if err != nil {
		return err
	}
	r.update(d.ID, func(s *deployState) { s.dep = d; s.building = true; s.buildErr = nil })

	err = r.build(ctx, d, dfPath, ctxDir)
	r.update(d.ID, func(s *deployState) { s.building = false; s.buildErr = err })
	return err
}

func (r *Runner) build(ctx context.Context, d Deployment, dfPath, ctxDir string) error {
	if err := os.MkdirAll(filepath.Dir(r.buildLogPath(d.ID)), 0o755); err != nil {
		return err
	}
	f, err := os.Create(r.buildLogPath(d.ID))
	if err != nil {
		return err
	}
	defer f.Close()
	err = r.Engine.Build(ctx, BuildOpts{Tag: ImageTag(d.ID), Dockerfile: dfPath, ContextDir: ctxDir, DeploymentID: d.ID, Args: d.BuildArgs}, f)
	if err != nil {
		fmt.Fprintf(f, "\nbuild failed: %v\n", err)
		return fmt.Errorf("build %s: %w", d.ID, err)
	}
	return nil
}

// Start creates the deployment's network and service container and returns
// the service's internal address.
func (r *Runner) Start(ctx context.Context, d Deployment) (ServiceInfo, error) {
	if err := d.validate(); err != nil {
		return ServiceInfo{}, err
	}
	if d.Port <= 0 || d.Port > 65535 {
		return ServiceInfo{}, fmt.Errorf("invalid port %d", d.Port)
	}
	if err := r.checkSidecars(d); err != nil {
		return ServiceInfo{}, err
	}
	r.update(d.ID, func(s *deployState) { s.dep = d; s.startErr = nil })
	info, err := r.start(ctx, d)
	if err != nil {
		r.update(d.ID, func(s *deployState) { s.startErr = err })
	}
	return info, err
}

func (r *Runner) start(ctx context.Context, d Deployment) (ServiceInfo, error) {
	network := NetworkName(d.ID)
	if err := r.Engine.CreateNetwork(ctx, network, d.ID); err != nil {
		r.cleanupFailed(d.ID)
		return ServiceInfo{}, fmt.Errorf("create network: %w", err)
	}
	env := d.Env
	var secret string
	if len(d.Sidecars) > 0 {
		sc := d.Sidecars[0].withDefaults()
		var err error
		if secret, err = r.startPostgres(ctx, d.ID, sc); err != nil {
			r.cleanupFailed(d.ID)
			return ServiceInfo{}, redact(err, secret)
		}
		env = postgresEnv(d.Env, sc, secret)
	}
	opts := RunOpts{
		Name:         ContainerName(d.ID),
		Image:        ImageTag(d.ID),
		Network:      network,
		DeploymentID: d.ID,
		Env:          env,
		Command:      d.Command,
		Memory:       r.Limits.Memory,
		CPUs:         r.Limits.CPUs,
	}
	var id string
	var err error
	if len(d.Processes) == 0 {
		id, err = r.Engine.Run(ctx, opts)
	} else {
		id, err = r.runSupervised(ctx, d, opts)
	}
	if err != nil {
		r.cleanupFailed(d.ID)
		return ServiceInfo{}, redact(fmt.Errorf("run container: %w", err), secret)
	}
	st, err := r.Engine.Inspect(ctx, id)
	if err != nil {
		r.cleanupFailed(d.ID)
		return ServiceInfo{}, fmt.Errorf("inspect container: %w", err)
	}
	if st.IP == "" {
		r.cleanupFailed(d.ID)
		return ServiceInfo{}, errors.New("container has no IP on its network")
	}
	return ServiceInfo{ContainerID: id, Host: st.IP, Port: d.Port}, nil
}

// Status reports the deployment's health.
func (r *Runner) Status(ctx context.Context, id string) (Health, error) {
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("invalid deployment id %q", id)
	}
	s := r.get(id)
	if s == nil {
		// Unknown to this process (e.g. after a restart): ask the engine.
		s = &deployState{}
	}
	if s.building {
		return HealthBuilding, nil
	}
	if s.buildErr != nil || s.startErr != nil {
		return HealthFailed, nil
	}
	st, err := r.Engine.Inspect(ctx, ContainerName(id))
	if errors.Is(err, ErrNotFound) {
		return HealthStopped, nil
	}
	if err != nil {
		return "", err
	}
	return r.mapState(ctx, st, s.dep.Port), nil
}

func (r *Runner) mapState(ctx context.Context, st ContainerState, port int) Health {
	if st.Status == "paused" {
		// docker reports Running=true for paused containers.
		return HealthStopped
	}
	if !st.Running {
		switch {
		case st.Status == "created" || st.Status == "restarting":
			return HealthStarting
		case st.Status == "dead" || st.ExitCode != 0:
			return HealthFailed
		default:
			return HealthStopped
		}
	}
	switch st.Health {
	case "healthy":
		return HealthRunning
	case "unhealthy":
		return HealthFailed
	case "starting":
		return HealthStarting
	}
	if st.IP == "" {
		return HealthStarting
	}
	if port == 0 {
		// Port unknown (state lost on restart): cannot probe.
		return HealthRunning
	}
	dial := r.dial
	if dial == nil {
		dial = tcpDial
	}
	if dial(ctx, net.JoinHostPort(st.IP, strconv.Itoa(port))) != nil {
		return HealthStarting
	}
	return HealthRunning
}

func tcpDial(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

// Logs returns the build log followed by the current runtime log.
func (r *Runner) Logs(id string) io.Reader {
	var buf bytes.Buffer
	if idRe.MatchString(id) {
		if b, err := os.ReadFile(r.buildLogPath(id)); err == nil {
			buf.Write(b)
		}
		// Ask the engine even for IDs unknown to this process (restart).
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = r.Engine.Logs(ctx, ContainerName(id), &buf)
	}
	return &buf
}

// Teardown stops and removes the container, sidecars, volumes, image and
// network. It is idempotent, missing resources are not errors, and it keeps
// going after a failing step. Log files are kept.
func (r *Runner) Teardown(ctx context.Context, id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid deployment id %q", id)
	}
	err := r.removeResources(ctx, id, ImageTag(id))
	r.mu.Lock()
	delete(r.state, id)
	r.mu.Unlock()
	return err
}

// cleanupFailed removes the partial resources of a failed Start. It does not
// inherit the caller's cancellation, which may be why Start failed.
func (r *Runner) cleanupFailed(id string) {
	cctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_ = r.removeResources(cctx, id)
}

// removeResources removes the deployment's containers, sidecar, volume and
// network, and the given images. A failed Start uses it without an image so
// that a retry does not need a rebuild.
func (r *Runner) removeResources(ctx context.Context, id string, images ...string) error {
	var errs []error
	step := func(name string, err error) {
		if err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	c := ContainerName(id)
	step("stop container", r.Engine.Stop(ctx, c))
	step("remove container", r.Engine.RemoveContainer(ctx, c))
	pg := PostgresContainerName(id)
	step("stop sidecar", r.Engine.Stop(ctx, pg))
	step("remove sidecar", r.Engine.RemoveContainer(ctx, pg))
	step("remove sidecar volume", r.Engine.RemoveVolume(ctx, PostgresVolumeName(id)))
	for _, img := range images {
		step("remove image", r.Engine.RemoveImage(ctx, img))
	}
	step("remove network", r.Engine.RemoveNetwork(ctx, NetworkName(id)))
	return errors.Join(errs...)
}
