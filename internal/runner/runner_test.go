package runner

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
)

type fakeEngine struct {
	buildErr error
	state    ContainerState
	inspErr  error
	stopErr  error
	rmErr    error
	calls    []string
	runOpts  []RunOpts
	networks []string
	// sidecar support
	execErr  error
	execs    int
	runErr   map[string]error
	volumes  []string
	rmVolume []string
	// supervised path
	img    ImageConfig
	shErr  error
	cpErr  error
	copied []byte
}

func (f *fakeEngine) rec(s string) { f.calls = append(f.calls, s) }
func (f *fakeEngine) Build(ctx context.Context, o BuildOpts, w io.Writer) error {
	f.rec("build " + o.Tag)
	io.WriteString(w, "building\n")
	return f.buildErr
}
func (f *fakeEngine) Run(ctx context.Context, o RunOpts) (string, error) {
	f.rec("run " + o.Name)
	if err := f.runErr[o.Name]; err != nil {
		return "", err
	}
	f.runOpts = append(f.runOpts, o)
	return "cid-" + o.DeploymentID, nil
}
func (f *fakeEngine) Inspect(ctx context.Context, id string) (ContainerState, error) {
	return f.state, f.inspErr
}
func (f *fakeEngine) Logs(ctx context.Context, id string, w io.Writer) error {
	io.WriteString(w, "runtime\n")
	return nil
}
func (f *fakeEngine) Stop(ctx context.Context, id string) error {
	f.rec("stop")
	return f.stopErr
}
func (f *fakeEngine) RemoveContainer(ctx context.Context, id string) error {
	f.rec("rm")
	return f.rmErr
}
func (f *fakeEngine) RemoveImage(ctx context.Context, tag string) error {
	f.rec("rmi")
	return f.rmErr
}
func (f *fakeEngine) CreateNetwork(ctx context.Context, name, id string) error {
	f.rec("network")
	f.networks = append(f.networks, name)
	return nil
}
func (f *fakeEngine) RemoveNetwork(ctx context.Context, name string) error {
	f.rec("netrm")
	return f.rmErr
}

func newRunner(t *testing.T, f *fakeEngine) *Runner {
	t.Helper()
	return New(f, t.TempDir())
}

func dep(id string, port int) Deployment {
	return Deployment{ID: id, SourceDir: "/src/" + id, Port: port, Env: map[string]string{"A": "1"}}
}

func TestStartReturnsInspectAddress(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "172.20.0.5"}}
	r := newRunner(t, f)
	info, err := r.Start(context.Background(), dep("a", 3000))
	if err != nil {
		t.Fatal(err)
	}
	if info != (ServiceInfo{ContainerID: "cid-a", Host: "172.20.0.5", Port: 3000}) {
		t.Fatalf("info = %+v", info)
	}
	o := f.runOpts[0]
	if o.Name != "qa-a-svc" || o.Network != "qa-a" || o.Image != "qa-runner/a:latest" || o.Env["A"] != "1" {
		t.Fatalf("run opts = %+v", o)
	}
}

func TestSeparateNetworks(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "1.2.3.4"}}
	r := newRunner(t, f)
	for _, id := range []string{"a", "b"} {
		if _, err := r.Start(context.Background(), dep(id, 80)); err != nil {
			t.Fatal(err)
		}
	}
	if f.networks[0] == f.networks[1] {
		t.Fatalf("shared network: %v", f.networks)
	}
}

func TestInvalidInput(t *testing.T) {
	r := newRunner(t, &fakeEngine{})
	if _, err := r.Start(context.Background(), dep("Bad_ID", 80)); err == nil {
		t.Fatal("want id error")
	}
	d := dep("a", 80)
	d.Dockerfile = "../evil"
	if err := r.Build(context.Background(), d); err == nil {
		t.Fatal("want path escape error")
	}
}

func TestBuildSuccessAndFailure(t *testing.T) {
	f := &fakeEngine{}
	r := newRunner(t, f)
	if err := r.Build(context.Background(), dep("a", 80)); err != nil {
		t.Fatal(err)
	}
	if f.calls[0] != "build qa-runner/a:latest" {
		t.Fatalf("calls = %v", f.calls)
	}
	b, _ := os.ReadFile(r.LogDir + "/a/build.log")
	if string(b) != "building\n" {
		t.Fatalf("log = %q", b)
	}

	f.buildErr = errors.New("boom")
	if err := r.Build(context.Background(), dep("b", 80)); err == nil {
		t.Fatal("want error")
	}
	if h, _ := r.Status(context.Background(), "b"); h != HealthFailed {
		t.Fatalf("status = %v", h)
	}
	b, _ = os.ReadFile(r.LogDir + "/b/build.log")
	if !strings.Contains(string(b), "building") || !strings.Contains(string(b), "boom") {
		t.Fatalf("log = %q", b)
	}
	out, _ := io.ReadAll(r.Logs("b"))
	if !strings.Contains(string(out), "building") {
		t.Fatalf("Logs = %q", out)
	}
}

func TestTeardownIdempotentAndContinues(t *testing.T) {
	f := &fakeEngine{stopErr: errors.New("stop failed")}
	r := newRunner(t, f)
	err := r.Teardown(context.Background(), "a")
	if err == nil || !strings.Contains(err.Error(), "stop failed") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(f.calls, ","); got != "stop,rm,stop,rm,volrm qa-a-pgdata,rmi,netrm" {
		t.Fatalf("calls = %s", got)
	}
	f.stopErr = ErrNotFound
	f.rmErr = ErrNotFound
	if err := r.Teardown(context.Background(), "a"); err != nil {
		t.Fatalf("second teardown: %v", err)
	}
}

func TestStatusMapping(t *testing.T) {
	cases := []struct {
		name string
		st   ContainerState
		err  error
		dial bool
		want Health
	}{
		{"missing", ContainerState{}, ErrNotFound, false, HealthStopped},
		{"created", ContainerState{Status: "created"}, nil, false, HealthStarting},
		{"exit0", ContainerState{Status: "exited"}, nil, false, HealthStopped},
		{"exit1", ContainerState{Status: "exited", ExitCode: 1}, nil, false, HealthFailed},
		{"paused", ContainerState{Status: "paused", Running: true, IP: "10.0.0.2"}, nil, false, HealthStopped},
		{"healthcheck starting", ContainerState{Running: true, Health: "starting", IP: "1.1.1.1"}, nil, true, HealthStarting},
		{"healthcheck healthy", ContainerState{Running: true, Health: "healthy", IP: "1.1.1.1"}, nil, false, HealthRunning},
		{"healthcheck unhealthy", ContainerState{Running: true, Health: "unhealthy"}, nil, true, HealthFailed},
		{"probe ok", ContainerState{Running: true, IP: "1.1.1.1"}, nil, true, HealthRunning},
		{"probe fails", ContainerState{Running: true, IP: "1.1.1.1"}, nil, false, HealthStarting},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRunner(t, &fakeEngine{state: c.st, inspErr: c.err})
			r.dial = func(context.Context, string) error {
				if c.dial {
					return nil
				}
				return errors.New("refused")
			}
			r.update("a", func(s *deployState) { s.dep = dep("a", 80) })
			got, err := r.Status(context.Background(), "a")
			if err != nil || got != c.want {
				t.Fatalf("got %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

func TestStatusBuilding(t *testing.T) {
	r := newRunner(t, &fakeEngine{})
	r.update("a", func(s *deployState) { s.building = true })
	if h, _ := r.Status(context.Background(), "a"); h != HealthBuilding {
		t.Fatalf("got %v", h)
	}
}

func TestTCPProbe(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	host, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	r := newRunner(t, &fakeEngine{state: ContainerState{Running: true, IP: host}})
	r.update("a", func(s *deployState) { s.dep = dep("a", port) })
	if h, _ := r.Status(context.Background(), "a"); h != HealthRunning {
		t.Fatalf("open port: %v", h)
	}
	srv.Close()
	if h, _ := r.Status(context.Background(), "a"); h != HealthStarting {
		t.Fatalf("closed port: %v", h)
	}
}

func TestStatusDuringBuildNoRace(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "1.1.1.1"}}
	r := newRunner(t, f)
	r.dial = func(context.Context, string) error { return nil }
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.Build(context.Background(), dep("race", 80))
		_, _ = r.Start(context.Background(), dep("race", 80))
	}()
	for {
		if _, err := r.Status(context.Background(), "race"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
			return
		default:
		}
	}
}

func TestStatusAfterRestartAndFailedStart(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "1.1.1.1"}}
	r := newRunner(t, f)
	if h, err := r.Status(context.Background(), "a"); err != nil || h != HealthRunning {
		t.Fatalf("unknown id with running container: %v %v", h, err)
	}
	f.inspErr = ErrNotFound
	if h, _ := r.Status(context.Background(), "a"); h != HealthStopped {
		t.Fatalf("missing container: %v", h)
	}
	r.update("b", func(s *deployState) { s.startErr = errors.New("run failed") })
	if h, _ := r.Status(context.Background(), "b"); h != HealthFailed {
		t.Fatalf("failed start: %v", h)
	}
}

func TestStartCleansUpWhenNoIP(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true}}
	r := newRunner(t, f)
	if _, err := r.Start(context.Background(), dep("a", 3000)); err == nil {
		t.Fatal("want error")
	}
	if got := strings.Join(f.calls, ","); got != "network,run qa-a-svc,stop,rm,stop,rm,volrm qa-a-pgdata,netrm" {
		t.Fatalf("calls = %s", got)
	}
}

func TestLogsAskEngineForUnknownDeployment(t *testing.T) {
	r := newRunner(t, &fakeEngine{})
	b, _ := io.ReadAll(r.Logs("zzz"))
	if !strings.Contains(string(b), "runtime") {
		t.Fatalf("logs = %q", b)
	}
}

func (f *fakeEngine) Exec(ctx context.Context, id string, cmd []string) ([]byte, error) {
	f.rec("exec " + id + " " + strings.Join(cmd, " "))
	f.execs++
	return nil, f.execErr
}
func (f *fakeEngine) RemoveVolume(ctx context.Context, name string) error {
	f.rec("volrm " + name)
	f.rmVolume = append(f.rmVolume, name)
	return f.rmErr
}

func (f *fakeEngine) Create(ctx context.Context, o RunOpts) (string, error) {
	f.rec("create " + o.Name)
	f.runOpts = append(f.runOpts, o)
	return "cid-" + o.DeploymentID, nil
}
func (f *fakeEngine) CopyTo(ctx context.Context, id, src, dst string) error {
	f.rec("cp " + id + " " + dst)
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	f.copied = b
	return f.cpErr
}
func (f *fakeEngine) Start(ctx context.Context, id string) error {
	f.rec("start " + id)
	return nil
}
func (f *fakeEngine) InspectImage(ctx context.Context, image string) (ImageConfig, error) {
	f.rec("inspect-image " + image)
	return f.img, nil
}
func (f *fakeEngine) CheckShell(ctx context.Context, image string) error {
	f.rec("check-shell " + image)
	return f.shErr
}

func supervisedRunner(t *testing.T, f *fakeEngine) *Runner {
	r := newRunner(t, f)
	r.supervisorBin = []byte("BIN")
	return r
}

func TestStartWithProcessesUsesSupervisor(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "1.2.3.4"},
		img: ImageConfig{Entrypoint: []string{"/entry.sh"}, Cmd: []string{"serve", "it's"}}}
	r := supervisedRunner(t, f)
	d := dep("a", 80)
	d.Env = map[string]string{"X": "1"}
	d.Processes = []Process{{Name: "worker", Command: "run-worker"}, {Name: "cron", Command: "run-cron"}}
	if _, err := r.Start(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "create") || strings.HasPrefix(c, "cp") || strings.HasPrefix(c, "start") || strings.HasPrefix(c, "run ") {
			seq = append(seq, c)
		}
	}
	want := []string{"create qa-a-svc", "cp cid-a /qa-supervisor", "start cid-a"}
	if strings.Join(seq, "|") != strings.Join(want, "|") {
		t.Fatalf("sequence = %v", seq)
	}
	if string(f.copied) != "BIN" {
		t.Fatalf("copied %q", f.copied)
	}
	o := f.runOpts[0]
	if o.Entrypoint != "/qa-supervisor" || len(o.Command) != 0 || o.Env["X"] != "1" {
		t.Fatalf("opts = %+v", o)
	}
	wantJSON := `[{"name":"main","command":"exec '/entry.sh' 'serve' 'it'\\''s'"},{"name":"worker","command":"run-worker"},{"name":"cron","command":"run-cron"}]`
	if o.Env["QA_PROCESSES"] != wantJSON {
		t.Fatalf("QA_PROCESSES = %s\nwant %s", o.Env["QA_PROCESSES"], wantJSON)
	}
}

func TestSupervisedCommandOverridesCmd(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "1.2.3.4"},
		img: ImageConfig{Entrypoint: []string{"tini", "--"}, Cmd: []string{"old"}}}
	r := supervisedRunner(t, f)
	d := dep("a", 80)
	d.Command = []string{"new", "arg"}
	d.Processes = []Process{{Name: "w", Command: "w"}}
	if _, err := r.Start(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if got := f.runOpts[0].Env["QA_PROCESSES"]; !strings.Contains(got, `exec 'tini' '--' 'new' 'arg'`) {
		t.Fatalf("QA_PROCESSES = %s", got)
	}
}

func TestStartWithoutProcessesSkipsSupervisor(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "1.2.3.4"}}
	r := newRunner(t, f)
	if _, err := r.Start(context.Background(), dep("a", 80)); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "create") || strings.HasPrefix(c, "cp") || strings.HasPrefix(c, "check-shell") {
			t.Fatalf("unexpected call %q", c)
		}
	}
	o := f.runOpts[0]
	if o.Entrypoint != "" || o.Env["QA_PROCESSES"] != "" {
		t.Fatalf("opts = %+v", o)
	}
}

func TestSupervisedStartFailures(t *testing.T) {
	d := dep("a", 80)
	d.Processes = []Process{{Name: "w", Command: "w"}}
	ok := ContainerState{Running: true, IP: "1.2.3.4"}

	f := &fakeEngine{state: ok, shErr: errors.New("exec: sh: not found")}
	_, err := supervisedRunner(t, f).Start(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "POSIX sh") {
		t.Fatalf("err = %v", err)
	}

	f = &fakeEngine{state: ok, img: ImageConfig{Cmd: []string{"x"}}, cpErr: errors.New("cp failed")}
	if _, err = supervisedRunner(t, f).Start(context.Background(), d); err == nil || !strings.Contains(err.Error(), "copy supervisor") {
		t.Fatalf("err = %v", err)
	}

	f = &fakeEngine{state: ok} // image without command
	if _, err = supervisedRunner(t, f).Start(context.Background(), d); err == nil {
		t.Fatal("want error for image without command")
	}

	// no embedded binary
	defer func(old func() ([]byte, error)) { embeddedSupervisor = old }(embeddedSupervisor)
	embeddedSupervisor = func() ([]byte, error) { return nil, os.ErrNotExist }
	f = &fakeEngine{state: ok}
	r := newRunner(t, f)
	if _, err = r.Start(context.Background(), d); err == nil || !strings.Contains(err.Error(), "not embedded") {
		t.Fatalf("err = %v", err)
	}

	d.Processes = []Process{{Name: "a b", Command: "x"}}
	if _, err = supervisedRunner(t, &fakeEngine{state: ok}).Start(context.Background(), d); err == nil {
		t.Fatal("want error for bad process name")
	}
}
