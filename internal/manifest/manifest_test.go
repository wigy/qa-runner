package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wigy/qa-runner/internal/seed"
)

const full = `
version: 1
service:
  build:
    context: app
    dockerfile: docker/Dockerfile
    args: {KEY: value}
  port: 8080
  env:
    LOG_LEVEL: debug
  ready:
    path: /healthz
    timeout: 30s
  processes:
    - name: worker
      command: ["./worker", "--x"]
  dependencies:
    embedded: [sqlite]
    sidecars:
      - name: db
        type: postgres
        version: "16"
  seed:
    command: "./seed.sh"
    timeout: 5m
`

func TestParseFull(t *testing.T) {
	got, err := Parse(strings.NewReader(full))
	if err != nil {
		t.Fatal(err)
	}
	want := &Spec{Version: 1, Service: Service{
		Build:     Build{Context: "app", Dockerfile: "docker/Dockerfile", Args: map[string]string{"KEY": "value"}},
		Port:      8080,
		Env:       map[string]string{"LOG_LEVEL": "debug"},
		Ready:     &Ready{Path: "/healthz", Timeout: 30 * time.Second},
		Processes: []Process{{Name: "worker", Command: []string{"./worker", "--x"}}},
		Embedded:  []string{"sqlite"},
		Sidecars:  []Sidecar{{Name: "db", Type: "postgres", Version: "16"}},
		Seed:      Seed{Command: "./seed.sh", Timeout: 5 * time.Minute},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseMinimalDefaults(t *testing.T) {
	got, err := Parse(strings.NewReader("version: 1\nservice:\n  port: 3000\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Service.Build.Context != "." || got.Service.Build.Dockerfile != "Dockerfile" || got.Service.Port != 3000 {
		t.Errorf("got %+v", got)
	}
	if got.Service.Ready != nil {
		t.Errorf("ready should be nil")
	}
	got, err = Parse(strings.NewReader("version: 1\nservice:\n  port: 3000\n  ready:\n    path: /\n"))
	if err != nil || got.Service.Ready.Timeout != 60*time.Second {
		t.Errorf("ready default: %+v %v", got, err)
	}
}

func TestParseInvalid(t *testing.T) {
	svc := func(body string) string { return "version: 1\nservice:\n  port: 80\n" + body }
	tests := []struct {
		name, in, want string
	}{
		{"bad version", "version: 2\nservice:\n  port: 80\n", "unsupported manifest version 2 (supported: 1)"},
		{"missing version", "service:\n  port: 80\n", "version"},
		{"missing service", "version: 1\n", "service"},
		{"missing port", "version: 1\nservice:\n  env: {A: b}\n", "service.port"},
		{"port range", "version: 1\nservice:\n  port: 70000\n", "service.port"},
		{"unknown field", svc("  bogus: 1\n"), "bogus"},
		{"context escape", svc("  build:\n    context: ../x\n"), "service.build.context"},
		{"absolute dockerfile", svc("  build:\n    dockerfile: /etc/Dockerfile\n"), "service.build.dockerfile"},
		{"reserved env", svc("  env:\n    QA_PROJECT: x\n"), "service.env.QA_PROJECT"},
		{"bad env key", svc("  env:\n    1A: x\n"), "service.env.1A"},
		{"ready path", svc("  ready:\n    path: healthz\n"), "service.ready.path"},
		{"ready timeout", svc("  ready:\n    path: /\n    timeout: 11m\n"), "service.ready.timeout"},
		{"dup process", svc("  processes:\n    - {name: a, command: [x]}\n    - {name: a, command: [x]}\n"), "service.processes[1].name"},
		{"empty process cmd", svc("  processes:\n    - {name: a}\n"), "service.processes[0].command"},
		{"dup sidecar", svc("  dependencies:\n    sidecars:\n      - {name: db, type: p, version: '1'}\n      - {name: db, type: p, version: '1'}\n"), "service.dependencies.sidecars[1].name"},
		{"bad sidecar name", svc("  dependencies:\n    sidecars:\n      - {name: DB, type: p, version: '1'}\n"), "service.dependencies.sidecars[0].name"},
		{"empty type", svc("  dependencies:\n    sidecars:\n      - {name: db, version: '1'}\n"), "service.dependencies.sidecars[0].type"},
		{"empty version", svc("  dependencies:\n    sidecars:\n      - {name: db, type: p}\n"), "service.dependencies.sidecars[0].version"},
		{"unknown embedded", svc("  dependencies:\n    embedded: [mysql]\n"), "service.dependencies.embedded[0]"},
		{"dup embedded", svc("  dependencies:\n    embedded: [sqlite, sqlite]\n"), "service.dependencies.embedded[1]"},
		{"bad duration", svc("  seed:\n    timeout: soon\n"), "service.seed.timeout"},
		{"seed too long", svc("  seed:\n    timeout: 31m\n"), "service.seed.timeout"},
		{"negative seed", svc("  seed:\n    timeout: -1s\n"), "service.seed.timeout"},
		{"too large", "version: 1\n# " + strings.Repeat("x", MaxSize), "size limit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tc.in))
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestParseMultipleProblems(t *testing.T) {
	in := "version: 3\nservice:\n  port: 0\n  build:\n    context: ../x\n  env:\n    QA_X: y\n"
	_, err := Parse(strings.NewReader(in))
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v", err)
	}
	if len(ve.Problems) != 4 {
		t.Errorf("problems = %+v", ve.Problems)
	}
	for _, f := range []string{"version", "service.port", "service.build.context", "service.env.QA_X"} {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("missing %q in %q", f, err)
		}
	}
}

func TestParseSyntaxError(t *testing.T) {
	_, err := Parse(strings.NewReader("version: 1\nservice: [\n  port: 80\n  : :\n"))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "line ") {
		t.Errorf("no line number: %v", err)
	}
}

func TestLoadNotFound(t *testing.T) {
	_, err := Load(t.TempDir())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "qa-runner.yml") {
		t.Errorf("message = %q", err)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(full), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := Load(dir)
	if err != nil || spec.Service.Port != 8080 {
		t.Fatalf("spec=%+v err=%v", spec, err)
	}
}

func TestSeedConfig(t *testing.T) {
	s := Service{Seed: Seed{Command: "./seed.sh", Timeout: time.Minute}}
	want := seed.Config{Command: "./seed.sh", Timeout: time.Minute}
	if got := s.SeedConfig(); got != want {
		t.Errorf("got %+v want %+v", got, want)
	}
}
