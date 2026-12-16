package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/qa-runner/internal/deployment"
	"github.com/wigy/qa-runner/internal/manifest"
	"github.com/wigy/qa-runner/internal/routing"
	"github.com/wigy/qa-runner/internal/runner"
	"github.com/wigy/qa-runner/internal/seed"
	"github.com/wigy/qa-runner/internal/source"
	"github.com/wigy/qa-runner/internal/workspace"
)

// The adapters below implement the Deployment Manager's ports with the
// packages that do the work. The manager gives each deployment a directory,
// laid out as a workspace: the checkout in src, temporary keys in secrets.

const (
	readyInterval = 500 * time.Millisecond
	// defaultReady is how long a service without a ready section may take
	// until its port accepts connections.
	defaultReady = 60 * time.Second
	// outputTail is how much of a failed command's output a reason quotes.
	outputTail = 2048
)

func sourceDir(dir string) string { return filepath.Join(dir, "src") }

type fetcher struct{ f *source.Fetcher }

func (a fetcher) Fetch(ctx context.Context, src deployment.Source, dir string) error {
	ws := &workspace.Workspace{ID: filepath.Base(dir), Dir: dir, SourceDir: sourceDir(dir), SecretsDir: filepath.Join(dir, "secrets")}
	for _, d := range []string{ws.SourceDir, ws.SecretsDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	req := source.Request{RepoURL: src.Repo, Hash: src.GitHash}
	if t := src.Credentials.Token; t != "" {
		req.Creds = source.Credentials{Kind: source.KindToken, Token: t}
	}
	_, err := a.f.Fetch(ctx, ws, req)
	return err
}

type manifests struct{ offered manifest.Catalog }

func (a manifests) Read(dir string) (*deployment.Manifest, error) {
	spec, err := manifest.Load(sourceDir(dir))
	if err != nil {
		return nil, err
	}
	if err := spec.ValidateAgainst(a.offered); err != nil {
		return nil, err
	}
	return &deployment.Manifest{InitCommand: strings.TrimSpace(spec.Service.Seed.Command), Spec: spec}, nil
}

// project is a repository's name, the last part of its URL.
func project(repo string) string {
	if u, err := url.Parse(repo); err == nil {
		repo = u.Path
	}
	return strings.TrimSuffix(path.Base(strings.TrimRight(repo, "/")), ".git")
}

type router struct {
	reg   *routing.Registry
	store deployment.Store
}

func (a *router) Allocate(ctx context.Context, id string) (string, error) {
	d, err := a.store.Get(ctx, id)
	if err != nil {
		return "", err
	}
	al, err := a.reg.Allocate(id, project(d.Repo), d.GitHash)
	return al.Host, err
}

// Register routes a hostname. After a restart the registry is empty, and
// the deployment's record gives the hostname back to it.
func (a *router) Register(ctx context.Context, host string, h deployment.Handle) error {
	if al, ok := a.reg.LookupHost(host); ok {
		return a.reg.SetUpstream(al.DeploymentID, h.Addr)
	}
	all, err := a.store.List(ctx)
	if err != nil {
		return err
	}
	for _, d := range all {
		if d.Hostname == host && d.IsActive() {
			label, _, _ := strings.Cut(host, ".")
			return a.reg.Restore(append(a.reg.List(), routing.Allocation{DeploymentID: d.ID, Subdomain: label, Host: host, Upstream: h.Addr}))
		}
	}
	return fmt.Errorf("no deployment has hostname %q", host)
}

func (a *router) Release(_ context.Context, id string) error {
	a.reg.Release(id)
	return nil
}

type builder struct {
	run    *runner.Runner
	engine runner.Engine
	store  deployment.Store
	url    func(host string) string
}

// describe is what the build runner needs to know about a deployment.
func (a *builder) describe(d *deployment.Deployment, dir string, m *deployment.Manifest, host string) runner.Deployment {
	s := m.Spec.Service
	env := map[string]string{}
	for k, v := range s.Env {
		env[k] = v
	}
	env["QA_PUBLIC_URL"] = a.url(host)
	env["QA_DEPLOYMENT_ID"] = d.ID
	env["QA_GIT_HASH"] = d.GitHash
	env["QA_PROJECT"] = project(d.Repo)
	out := runner.Deployment{ID: d.ID, SourceDir: sourceDir(dir), Dockerfile: s.Build.Dockerfile, BuildContext: s.Build.Context,
		BuildArgs: s.Build.Args, Port: s.Port, Env: env}
	for _, sc := range s.Sidecars {
		out.Sidecars = append(out.Sidecars, runner.Sidecar{Name: sc.Name, Kind: sc.Type, Version: sc.Version})
	}
	for _, p := range s.Processes {
		out.Processes = append(out.Processes, runner.Process{Name: p.Name, Command: shellCommand(p.Command)})
	}
	return out
}

// shellCommand writes an argument list for sh -c.
func shellCommand(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return "exec " + strings.Join(q, " ")
}

func (a *builder) Build(ctx context.Context, id, dir string, m *deployment.Manifest) (deployment.Image, error) {
	d, err := a.store.Get(ctx, id)
	if err != nil {
		return deployment.Image{}, err
	}
	if err := a.run.Build(ctx, a.describe(d, dir, m, d.Hostname)); err != nil {
		return deployment.Image{}, err
	}
	return deployment.Image{Ref: runner.ImageTag(id)}, nil
}

func (a *builder) Start(ctx context.Context, id string, _ deployment.Image, m *deployment.Manifest, host string) (deployment.Handle, error) {
	d, err := a.store.Get(ctx, id)
	if err != nil {
		return deployment.Handle{}, err
	}
	info, err := a.run.Start(ctx, a.describe(d, "", m, host))
	if err != nil {
		return deployment.Handle{}, err
	}
	addr := info.Host + ":" + strconv.Itoa(info.Port)
	if err := a.waitReady(ctx, id, addr, m.Spec.Service.Ready); err != nil {
		return deployment.Handle{}, err
	}
	return deployment.Handle{Addr: addr}, nil
}

// waitReady waits until the service answers: its ready path, or without one
// its own health check or its port.
func (a *builder) waitReady(ctx context.Context, id, addr string, ready *manifest.Ready) error {
	timeout := defaultReady
	if ready != nil && ready.Timeout > 0 {
		timeout = ready.Timeout
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	last := "its port doesn't accept connections"
	for {
		switch h, err := a.run.Status(wctx, id); {
		case err != nil:
			last = err.Error()
		case h == runner.HealthFailed || h == runner.HealthStopped:
			return fmt.Errorf("the service stopped or is unhealthy; its output ends:\n%s", a.logTail(id))
		case ready != nil && ready.Path != "":
			// Asked whatever the port's state: a service may answer before
			// its image's health check has run.
			if last = get(wctx, client, "http://"+addr+ready.Path); last == "" {
				return nil
			}
		case h == runner.HealthRunning:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wctx.Done():
			return fmt.Errorf("the service wasn't ready after %s (%s); its output ends:\n%s", timeout, last, a.logTail(id))
		case <-time.After(readyInterval):
		}
	}
}

// get returns why a URL doesn't answer with success, or "".
func get(ctx context.Context, c *http.Client, url string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err.Error()
	}
	res, err := c.Do(req)
	if err != nil {
		return err.Error()
	}
	res.Body.Close()
	if res.StatusCode >= 400 {
		return req.URL.Path + " answers " + res.Status
	}
	return ""
}

func (a *builder) logTail(id string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var buf bytes.Buffer
	_ = a.engine.Logs(ctx, runner.ContainerName(id), &buf)
	return tail(buf.String())
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > outputTail {
		s = "…" + strings.ToValidUTF8(s[len(s)-outputTail:], "")
	}
	return s
}

func (a *builder) Stop(ctx context.Context, id string) error { return a.run.Teardown(ctx, id) }

// exited tells whether a deployment's service container has ended, with the
// end of its output.
func (a *builder) exited(ctx context.Context, id string) (string, bool) {
	st, err := a.engine.Inspect(ctx, runner.ContainerName(id))
	switch {
	case errors.Is(err, runner.ErrNotFound):
		return "the service's container is gone", true
	case err != nil || st.Running || st.Status == "restarting":
		return "", false
	}
	return fmt.Sprintf("the service stopped with exit code %d; its output ends:\n%s", st.ExitCode, a.logTail(id)), true
}

type initializer struct {
	b    *builder
	seed *seed.Initializer
}

func newInitializer(b *builder) initializer { return initializer{b, seed.New(dockerExec{})} }

func (a initializer) Init(ctx context.Context, id string, m *deployment.Manifest, _ deployment.Handle) error {
	d, err := a.b.store.Get(ctx, id)
	if err != nil {
		return err
	}
	res := a.seed.Run(ctx, seed.Deployment{ID: id, Hash: d.GitHash, Project: project(d.Repo), URL: a.b.url(d.Hostname),
		ContainerID: runner.ContainerName(id)}, m.Spec.Service.SeedConfig())
	if res.Err != nil {
		return fmt.Errorf("%w; its output ends:\n%s", res.Err, tail(res.Output))
	}
	return nil
}

// dockerExec runs seed commands with docker exec.
type dockerExec struct{}

func (dockerExec) Exec(ctx context.Context, req seed.ExecRequest, out io.Writer) (int, error) {
	args := []string{"exec"}
	for k, v := range req.Env {
		args = append(args, "-e", k+"="+v)
	}
	cmd := exec.CommandContext(ctx, "docker", append(append(args, req.ContainerID), req.Command...)...)
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func dockerOutput(ctx context.Context, args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// inspector tells the manager after a restart which deployments have
// containers. One recorded as running whose service container has ended
// isn't listed, so that it counts as lost (containers aren't restarted with
// the server, and their addresses would change).
type inspector struct {
	store deployment.Store
	exec  func(ctx context.Context, args ...string) (string, error)
}

func (a inspector) ListDeploymentIDs(ctx context.Context) ([]string, error) {
	out, err := a.exec(ctx, "ps", "-a", "--filter", "label="+runner.LabelDeployment,
		"--format", `{{.Label "`+runner.LabelDeployment+`"}} {{.Names}} {{.State}}`)
	if err != nil {
		return nil, err
	}
	up := map[string]bool{} // deployment → its service runs
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		up[f[0]] = up[f[0]] || f[1] == runner.ContainerName(f[0]) && f[2] == "running"
	}
	var ids []string
	for id, running := range up {
		if !running {
			if d, err := a.store.Get(ctx, id); err == nil && d.State == deployment.Running {
				continue
			}
		}
		ids = append(ids, id)
	}
	return ids, nil
}
