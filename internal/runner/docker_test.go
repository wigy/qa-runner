package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

type call struct {
	name string
	args []string
}

func fakeCLI(out string, err error) (*DockerCLI, *[]call) {
	var calls []call
	return &DockerCLI{exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, call{name, args})
		return []byte(out), err
	}}, &calls
}

func wantArgs(t *testing.T, calls *[]call, want ...string) {
	t.Helper()
	if len(*calls) != 1 || (*calls)[0].name != "docker" || !reflect.DeepEqual((*calls)[0].args, want) {
		t.Fatalf("got %v, want docker %v", *calls, want)
	}
}

func TestBuildArgs(t *testing.T) {
	d, calls := fakeCLI("step 1\n", nil)
	var log bytes.Buffer
	err := d.Build(context.Background(), BuildOpts{Tag: "qa-runner/a:latest", Dockerfile: "/src/Dockerfile", ContextDir: "/src", DeploymentID: "a"}, &log)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, calls, "build", "-t", "qa-runner/a:latest", "-f", "/src/Dockerfile", "--label", "qa-runner=1", "--label", "qa-runner.deployment=a", "/src")
	if log.String() != "step 1\n" {
		t.Fatalf("log = %q", log.String())
	}
}

func TestRunArgs(t *testing.T) {
	o := RunOpts{Name: "qa-a-svc", Image: "qa-runner/a:latest", Network: "qa-a", DeploymentID: "a", Env: map[string]string{"B": "2", "A": "1"}, Command: []string{"serve", "--x"}}
	d, calls := fakeCLI("abc123\n", nil)
	id, err := d.Run(context.Background(), o)
	if err != nil || id != "abc123" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	wantArgs(t, calls, "run", "-d", "--name", "qa-a-svc", "--network", "qa-a",
		"--label", "qa-runner=1", "--label", "qa-runner.deployment=a",
		"--cap-drop=ALL", "--security-opt", "no-new-privileges",
		"-e", "A=1", "-e", "B=2", "qa-runner/a:latest", "serve", "--x")

	o.Memory, o.CPUs = "512m", "1.5"
	d, calls = fakeCLI("x", nil)
	if _, err := d.Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	got := strings.Join((*calls)[0].args, " ")
	if !strings.Contains(got, "--memory 512m --cpus 1.5 -e A=1") {
		t.Fatalf("limits missing: %s", got)
	}
	if strings.Contains(got, "-p ") || strings.Contains(got, "--publish") {
		t.Fatalf("must not publish ports: %s", got)
	}
}

func TestStopRemoveNetworkArgs(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		f    func(*DockerCLI) error
		want []string
	}{
		{func(d *DockerCLI) error { return d.Stop(ctx, "c") }, []string{"stop", "c"}},
		{func(d *DockerCLI) error { return d.RemoveContainer(ctx, "c") }, []string{"rm", "-f", "-v", "c"}},
		{func(d *DockerCLI) error { return d.RemoveImage(ctx, "t") }, []string{"rmi", "t"}},
		{func(d *DockerCLI) error { return d.RemoveVolume(ctx, "v") }, []string{"volume", "rm", "v"}},
		{func(d *DockerCLI) error { _, err := d.Exec(ctx, "c", []string{"pg_isready", "-U", "app"}); return err }, []string{"exec", "c", "pg_isready", "-U", "app"}},
		{func(d *DockerCLI) error { return d.RemoveNetwork(ctx, "n") }, []string{"network", "rm", "n"}},
		{func(d *DockerCLI) error { return d.CreateNetwork(ctx, "n", "a") }, []string{"network", "create", "--driver", "bridge", "--label", "qa-runner=1", "--label", "qa-runner.deployment=a", "n"}},
	}
	for _, c := range cases {
		d, calls := fakeCLI("", nil)
		if err := c.f(d); err != nil {
			t.Fatal(err)
		}
		wantArgs(t, calls, c.want...)
	}
}

func TestErrorIncludesStderrAndNotFound(t *testing.T) {
	_, err := defaultExec(context.Background(), "sh", "-c", "echo boom >&2; exit 3")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	d := &DockerCLI{exec: func(context.Context, string, ...string) ([]byte, error) {
		return nil, &ExecError{Cmd: "docker rm", Err: errors.New("exit status 1"), Output: "Error: No such container: c"}
	}}
	err = d.RemoveContainer(context.Background(), "c")
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "No such container") {
		t.Fatalf("err = %v", err)
	}
}

func TestInspectParse(t *testing.T) {
	js := `[{"State":{"Status":"running","Running":true,"ExitCode":0,"Health":{"Status":"healthy"}},
	"NetworkSettings":{"Networks":{"qa-a":{"IPAddress":"172.20.0.2"}}}}]`
	d, calls := fakeCLI(js, nil)
	st, err := d.Inspect(context.Background(), "c")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, calls, "inspect", "--type", "container", "c")
	want := ContainerState{Status: "running", Running: true, Health: "healthy", IP: "172.20.0.2"}
	if st != want {
		t.Fatalf("got %+v", st)
	}
}

func TestBuildStreamsOutput(t *testing.T) {
	var gotArgs []string
	d := &DockerCLI{stream: func(ctx context.Context, w io.Writer, name string, args ...string) error {
		gotArgs = args
		io.WriteString(w, "line 1\n")
		if w.(*bytes.Buffer).String() != "line 1\n" {
			t.Error("output not visible while build runs")
		}
		return errors.New("failed")
	}}
	var log bytes.Buffer
	if err := d.Build(context.Background(), BuildOpts{Tag: "t", Dockerfile: "/d", ContextDir: "/c", DeploymentID: "a"}, &log); err == nil {
		t.Fatal("want error")
	}
	if gotArgs[0] != "build" || log.String() != "line 1\n" {
		t.Fatalf("args=%v log=%q", gotArgs, log.String())
	}
}

func TestDefaultStreamWritesAndKeepsTail(t *testing.T) {
	var log bytes.Buffer
	err := defaultStream(context.Background(), &log, "sh", "-c", "echo out; echo boom >&2; exit 2")
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(log.String(), "out") {
		t.Fatalf("err=%v log=%q", err, log.String())
	}
}

func TestNotFoundOnlyForResourceCommands(t *testing.T) {
	d := &DockerCLI{exec: func(context.Context, string, ...string) ([]byte, error) {
		return nil, &ExecError{Cmd: "docker", Err: errors.New("exit 1"), Output: "/bin/sh: foo: not found"}
	}}
	if err := d.Build(context.Background(), BuildOpts{}, io.Discard); errors.Is(err, ErrNotFound) {
		t.Fatalf("build error wrongly ErrNotFound: %v", err)
	}
	if err := d.Stop(context.Background(), "c"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stop: %v", err)
	}
}

func TestNonzeroExitReturnsErrorWithStderr(t *testing.T) {
	d := &DockerCLI{exec: func(context.Context, string, ...string) ([]byte, error) {
		return []byte("daemon says no"), &ExecError{Cmd: "docker", Err: errors.New("exit status 1"), Output: "daemon says no"}
	}}
	ctx := context.Background()
	check := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "daemon says no") {
			t.Errorf("%s: err = %v, want error with stderr", name, err)
		}
	}
	id, err := d.Run(ctx, RunOpts{Name: "n", Image: "i", Network: "net"})
	check("run", err)
	if id != "" {
		t.Errorf("run id = %q", id)
	}
	check("create network", d.CreateNetwork(ctx, "qa-a", "a"))
	check("logs", d.Logs(ctx, "c", io.Discard))
	check("build", d.Build(ctx, BuildOpts{}, io.Discard))
}

func TestDefaultExecKeepsStderrOutOfStdout(t *testing.T) {
	out, err := defaultExec(context.Background(), "sh", "-c", "echo 'WARNING: swap limit' >&2; echo abc123")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "abc123" {
		t.Fatalf("stdout = %q", got)
	}
	d := &DockerCLI{exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return defaultExec(ctx, "sh", "-c", "echo 'WARNING: swap limit' >&2; echo abc123")
	}}
	id, err := d.Run(context.Background(), RunOpts{Name: "n", Image: "i", Network: "net", DeploymentID: "a"})
	if err != nil || id != "abc123" {
		t.Fatalf("id = %q, err = %v", id, err)
	}
}

func TestRunSidecarArgs(t *testing.T) {
	o := RunOpts{Name: "qa-a-postgres", Image: "postgres:16", Network: "qa-a", DeploymentID: "a",
		Aliases: []string{"postgres"}, CapAdd: []string{"CHOWN", "SETUID"}, Volumes: []Volume{{Name: "qa-a-pgdata", Path: "/var/lib/postgresql/data"}}}
	d, calls := fakeCLI("x", nil)
	if _, err := d.Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	wantArgs(t, calls, "run", "-d", "--name", "qa-a-postgres", "--network", "qa-a",
		"--label", "qa-runner=1", "--label", "qa-runner.deployment=a",
		"--cap-drop=ALL", "--security-opt", "no-new-privileges",
		"--cap-add", "CHOWN", "--cap-add", "SETUID",
		"--network-alias", "postgres",
		"--mount", "type=volume,src=qa-a-pgdata,dst=/var/lib/postgresql/data,volume-label=qa-runner=1,volume-label=qa-runner.deployment=a",
		"postgres:16")
}

func TestVolumeRmNotFound(t *testing.T) {
	d, _ := fakeCLI("", &ExecError{Cmd: "docker volume rm v", Err: errors.New("exit 1"), Output: "Error: No such volume: v"})
	if err := d.RemoveVolume(context.Background(), "v"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateCopyStartArgs(t *testing.T) {
	o := RunOpts{Name: "n", Image: "img", Network: "net", DeploymentID: "a", Entrypoint: "/qa-supervisor", Env: map[string]string{"A": "1"}}
	d, calls := fakeCLI("cid\n", nil)
	id, err := d.Create(context.Background(), o)
	if err != nil || id != "cid" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	wantArgs(t, calls, "create", "--name", "n", "--network", "net",
		"--label", "qa-runner=1", "--label", "qa-runner.deployment=a",
		"--cap-drop=ALL", "--security-opt", "no-new-privileges",
		"--entrypoint", "/qa-supervisor", "-e", "A=1", "img")

	d, calls = fakeCLI("", nil)
	if err := d.CopyTo(context.Background(), "cid", "/tmp/x", "/qa-supervisor"); err != nil {
		t.Fatal(err)
	}
	wantArgs(t, calls, "cp", "/tmp/x", "cid:/qa-supervisor")

	d, calls = fakeCLI("", nil)
	if err := d.Start(context.Background(), "cid"); err != nil {
		t.Fatal(err)
	}
	wantArgs(t, calls, "start", "cid")

	d, calls = fakeCLI("", nil)
	if err := d.CheckShell(context.Background(), "img"); err != nil {
		t.Fatal(err)
	}
	wantArgs(t, calls, "run", "--rm", "--network", "none", "--entrypoint", "sh", "img", "-c", "true")
}

func TestInspectImage(t *testing.T) {
	d, calls := fakeCLI(`[{"Config":{"Entrypoint":["/e"],"Cmd":["a","b"]}}]`, nil)
	c, err := d.InspectImage(context.Background(), "img")
	if err != nil || !reflect.DeepEqual(c, ImageConfig{Entrypoint: []string{"/e"}, Cmd: []string{"a", "b"}}) {
		t.Fatalf("c=%+v err=%v", c, err)
	}
	wantArgs(t, calls, "inspect", "--type", "image", "img")
}
