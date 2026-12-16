package runner

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

func pgDep(version string) Deployment {
	d := dep("a", 3000)
	d.Sidecars = []Sidecar{{Kind: "postgres", Version: version}}
	return d
}

func pgRunner(t *testing.T, f *fakeEngine) *Runner {
	r := newRunner(t, f)
	r.readyInterval = time.Millisecond
	r.readyTimeout = 50 * time.Millisecond
	return r
}

func TestCatalog(t *testing.T) {
	c := DefaultCatalog()
	for _, v := range []string{"14", "15", "16", "17"} {
		if img, ok := c.Image("postgres", v); !ok || img != "postgres:"+v {
			t.Fatalf("%s: %q %v", v, img, ok)
		}
	}
	if _, ok := c.Image("postgres", "13"); ok {
		t.Fatal("13 must be rejected")
	}
	if _, ok := c.Image("mysql", "8"); ok {
		t.Fatal("mysql must be rejected")
	}
}

func TestUnknownVersionRejectedBeforeCreate(t *testing.T) {
	f := &fakeEngine{}
	_, err := pgRunner(t, f).Start(context.Background(), pgDep("13"))
	if !errors.Is(err, ErrUnknownSidecarVersion) || !strings.Contains(err.Error(), "14, 15, 16, 17") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("resources touched: %v", f.calls)
	}
}

func TestPostgresEnv(t *testing.T) {
	env := postgresEnv(map[string]string{"A": "1", "DATABASE_URL": "evil", "PGHOST": "evil"}, Sidecar{User: "u", Database: "d"}, "pw")
	want := map[string]string{
		"A": "1", "DATABASE_URL": "postgres://u:pw@postgres:5432/d?sslmode=disable",
		"PGHOST": "postgres", "PGPORT": "5432", "PGUSER": "u", "PGPASSWORD": "pw", "PGDATABASE": "d",
	}
	if len(env) != len(want) {
		t.Fatalf("env = %v", env)
	}
	for k, v := range want {
		if env[k] != v {
			t.Fatalf("%s = %q, want %q", k, env[k], v)
		}
	}
}

func TestStartOrderAndOpts(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "10.0.0.2"}}
	d := pgDep("16")
	d.Env["DATABASE_URL"] = "evil"
	if _, err := pgRunner(t, f).Start(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	want := []string{"network", "run qa-a-postgres", "exec qa-a-postgres pg_isready -U app", "run qa-a-svc"}
	if strings.Join(f.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %v", f.calls)
	}
	pg, svc := f.runOpts[0], f.runOpts[1]
	if pg.Image != "postgres:16" || pg.Network != "qa-a" || len(pg.Aliases) != 1 || pg.Aliases[0] != "postgres" ||
		len(pg.Volumes) != 1 || pg.Volumes[0].Name != "qa-a-pgdata" || pg.Env["POSTGRES_DB"] != "app" || pg.Env["POSTGRES_USER"] != "app" {
		t.Fatalf("postgres opts = %+v", pg)
	}
	pw := pg.Env["POSTGRES_PASSWORD"]
	if svc.Env["DATABASE_URL"] != "postgres://app:"+pw+"@postgres:5432/app?sslmode=disable" || svc.Env["PGPASSWORD"] != pw {
		t.Fatalf("svc env = %v", svc.Env)
	}
}

func TestReadinessTimeoutCleansUp(t *testing.T) {
	f := &fakeEngine{execErr: errors.New("no response")}
	r := pgRunner(t, f)
	_, err := r.Start(context.Background(), pgDep("16"))
	if err == nil || !strings.Contains(err.Error(), "not ready") || !strings.Contains(err.Error(), "runtime") {
		t.Fatalf("err = %v", err)
	}
	if f.execs < 2 {
		t.Fatalf("execs = %d", f.execs)
	}
	for _, c := range f.calls {
		if c == "run qa-a-svc" {
			t.Fatal("service started")
		}
	}
	got := strings.Join(f.calls, "|")
	for _, w := range []string{"volrm qa-a-pgdata", "netrm"} {
		if !strings.Contains(got, w) {
			t.Fatalf("missing %q in %v", w, f.calls)
		}
	}
	if h, _ := r.Status(context.Background(), "a"); h != HealthFailed {
		t.Fatalf("health = %s", h)
	}
}

func TestServiceRunFailureRedactsPassword(t *testing.T) {
	f := &fakeEngine{}
	f.runErr = map[string]error{}
	r := pgRunner(t, f)
	// Make the service run fail with an error that echoes the password.
	var pw string
	f.runErr["qa-a-svc"] = nil
	eng := &leakyEngine{fakeEngine: f, pw: &pw}
	r.Engine = eng
	_, err := r.Start(context.Background(), pgDep("16"))
	if err == nil || pw == "" || strings.Contains(err.Error(), pw) {
		t.Fatalf("err = %v (pw %q)", err, pw)
	}
}

type leakyEngine struct {
	*fakeEngine
	pw *string
}

func (l *leakyEngine) Run(ctx context.Context, o RunOpts) (string, error) {
	if p := o.Env["POSTGRES_PASSWORD"]; p != "" {
		*l.pw = p
	}
	if o.Name == "qa-a-svc" {
		return "", errors.New("docker run -e DATABASE_URL=" + o.Env["DATABASE_URL"])
	}
	return l.fakeEngine.Run(ctx, o)
}

func TestTeardownRemovesSidecarAndVolumeIdempotent(t *testing.T) {
	f := &fakeEngine{}
	r := pgRunner(t, f)
	for i := 0; i < 2; i++ {
		if err := r.Teardown(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.rmVolume) != 2 || f.rmVolume[0] != "qa-a-pgdata" {
		t.Fatalf("volumes = %v", f.rmVolume)
	}
	got := strings.Join(f.calls[:9], "|")
	if strings.Index(got, "volrm") > strings.Index(got, "netrm") {
		t.Fatalf("network removed before volume: %v", f.calls)
	}
}

func TestNoSidecarsUnchanged(t *testing.T) {
	f := &fakeEngine{state: ContainerState{Running: true, IP: "10.0.0.2"}}
	if _, err := newRunner(t, f).Start(context.Background(), dep("a", 80)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.calls, "|") != "network|run qa-a-svc" || f.runOpts[0].Env["DATABASE_URL"] != "" {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestPasswords(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{32}$`)
	a, _ := newPassword()
	b, _ := newPassword()
	if !re.MatchString(a) || !re.MatchString(b) || a == b {
		t.Fatalf("passwords %q %q", a, b)
	}
}
