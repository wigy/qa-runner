package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const tok = "s3cret-token-abcdefgh"

const full = `
listen: ":9090"
workdir: /tmp/ws
domain: qa.example.com
limits:
  max_deployments: 4
  memory_mb_per_deployment: 512
  cpus_per_deployment: 1.5
expiry:
  default_ttl: 12h
  max_ttl: 48h
  cleanup_interval: 1m
credentials:
  - name: shipwerk-main
    token: s3cret-token-abcdefgh
sidecars:
  postgres:
    versions: ["15", "16"]
    default_version: "15"
`

const minimal = `
domain: qa.example.com
credentials:
  - name: a
    token: s3cret-token-abcdefgh
`

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func noEnv(string) string { return "" }

func mustLoad(t *testing.T, content string) *Config {
	t.Helper()
	cfg, err := Load(writeFile(t, "c.yml", content), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoadValid(t *testing.T) {
	got := mustLoad(t, full)
	want := &Config{
		Listen: ":9090", Workdir: "/tmp/ws", Domain: "qa.example.com",
		ProxyListen: ":80",
		URLScheme:   "http",
		StateDir:    "/tmp/state",
		Limits:      Limits{MaxDeployments: 4, MemoryMBPerDeployment: 512, CPUsPerDeployment: 1.5},
		Expiry:      Expiry{DefaultTTL: 12 * time.Hour, MaxTTL: 48 * time.Hour, CleanupInterval: time.Minute},
		Credentials: []Credential{{Name: "shipwerk-main", Token: tok}},
		Sidecars:    map[string]SidecarType{"postgres": {Versions: []string{"15", "16"}, DefaultVersion: "15"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestLoadDefaults(t *testing.T) {
	got := mustLoad(t, minimal)
	if got.Listen != ":8080" || got.Workdir != "/var/lib/qa-runner/workspaces" {
		t.Errorf("listen/workdir: %q %q", got.Listen, got.Workdir)
	}
	if got.Expiry.DefaultTTL != 24*time.Hour || got.Expiry.MaxTTL != 72*time.Hour || got.Expiry.CleanupInterval != 5*time.Minute {
		t.Errorf("expiry: %+v", got.Expiry)
	}
	if got.Limits.MaxDeployments != 10 {
		t.Errorf("max deployments: %d", got.Limits.MaxDeployments)
	}
	want := map[string]SidecarType{"postgres": {Versions: []string{"14", "15", "16"}, DefaultVersion: "16"}}
	if !reflect.DeepEqual(got.Sidecars, want) {
		t.Errorf("sidecars: %#v", got.Sidecars)
	}
}

func TestSidecarDefaultVersionIsLast(t *testing.T) {
	got := mustLoad(t, minimal+"sidecars:\n  postgres:\n    versions: [\"14\", \"15\"]\n")
	if got.Sidecars["postgres"].DefaultVersion != "15" {
		t.Errorf("got %q", got.Sidecars["postgres"].DefaultVersion)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	env := map[string]string{"QA_RUNNER_LISTEN": ":1234", "QA_RUNNER_WORKDIR": "/other"}
	cfg, err := Load(writeFile(t, "c.yml", full), func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":1234" || cfg.Workdir != "/other" {
		t.Errorf("got %q %q", cfg.Listen, cfg.Workdir)
	}
}

func TestLoadNoPath(t *testing.T) {
	_, err := Load("", noEnv)
	var ve *ValidationError
	if !errors.As(err, &ve) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ValidationError, got %v", err)
	}
	if !hasField(ve, "domain") || !hasField(ve, "credentials") {
		t.Errorf("missing domain/credentials problems: %v", err)
	}
}

func hasField(ve *ValidationError, field string) bool {
	for _, p := range ve.Problems {
		if p.Field == field {
			return true
		}
	}
	return false
}

func TestValidateProblems(t *testing.T) {
	short := "domain: qa.example.com\ncredentials:\n  - {name: a, token: short}\n"
	tests := []struct {
		name   string
		yaml   string
		fields []string
	}{
		{"missing domain", "credentials:\n  - {name: a, token: " + tok + "}\n", []string{"domain"}},
		{"domain scheme", "domain: https://qa.example.com\ncredentials:\n  - {name: a, token: " + tok + "}\n", []string{"domain"}},
		{"domain wildcard", "domain: \"*.qa.example.com\"\ncredentials:\n  - {name: a, token: " + tok + "}\n", []string{"domain"}},
		{"domain port", "domain: qa.example.com:8080\ncredentials:\n  - {name: a, token: " + tok + "}\n", []string{"domain"}},
		{"ttl ordering", minimal + "expiry: {default_ttl: 10h, max_ttl: 1h}\n", []string{"expiry.max_ttl"}},
		{"zero cleanup", minimal + "expiry: {cleanup_interval: 0s}\n", []string{"expiry.cleanup_interval"}},
		{"zero max deployments", minimal + "limits: {max_deployments: 0}\n", []string{"limits.max_deployments"}},
		{"negative limits", minimal + "limits: {memory_mb_per_deployment: -1, cpus_per_deployment: -1}\n",
			[]string{"limits.memory_mb_per_deployment", "limits.cpus_per_deployment"}},
		{"no credentials", "domain: qa.example.com\n", []string{"credentials"}},
		{"duplicate names", "domain: qa.example.com\ncredentials:\n  - {name: a, token: " + tok + "}\n  - {name: a, token: " + tok + "x}\n", []string{"credentials[1].name"}},
		{"bad name", "domain: qa.example.com\ncredentials:\n  - {name: A_b, token: " + tok + "}\n", []string{"credentials[0].name"}},
		{"short token", short, []string{"credentials[0].token"}},
		{"both token and file", "domain: qa.example.com\ncredentials:\n  - {name: a, token: " + tok + ", token_file: /x}\n", []string{"credentials[0]"}},
		{"neither token nor file", "domain: qa.example.com\ncredentials:\n  - {name: a}\n", []string{"credentials[0]"}},
		{"whitespace-only inline token", "domain: qa.example.com\ncredentials:\n  - {name: a, token: \"   \"}\n", []string{"credentials[0].token"}},
		{"missing token file", "domain: qa.example.com\ncredentials:\n  - {name: a, token_file: /nonexistent/tok}\n", []string{"credentials[0].token_file"}},
		{"unknown sidecar", minimal + "sidecars:\n  mysql: {versions: [\"8\"]}\n", []string{"sidecars.mysql"}},
		{"empty versions", minimal + "sidecars:\n  postgres: {versions: []}\n", []string{"sidecars.postgres.versions"}},
		{"empty version", minimal + "sidecars:\n  postgres: {versions: [\"\"], default_version: \"\"}\n", []string{"sidecars.postgres.versions[0]"}},
		{"duplicate versions", minimal + "sidecars:\n  postgres: {versions: [\"15\", \"15\"]}\n", []string{"sidecars.postgres.versions[1]"}},
		{"default not offered", minimal + "sidecars:\n  postgres: {versions: [\"15\"], default_version: \"9\"}\n", []string{"sidecars.postgres.default_version"}},
		{"bad duration", minimal + "expiry: {default_ttl: soon}\n", []string{"expiry.default_ttl"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeFile(t, "c.yml", tt.yaml), noEnv)
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("want ValidationError, got %v", err)
			}
			for _, f := range tt.fields {
				if !hasField(ve, f) {
					t.Errorf("missing problem for %q in: %v", f, err)
				}
			}
		})
	}
}

func TestValidateReportsAll(t *testing.T) {
	_, err := Load(writeFile(t, "c.yml", "expiry: {default_ttl: 10h, max_ttl: 1h}\n"), noEnv)
	for _, f := range []string{"domain", "credentials", "expiry.max_ttl"} {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("error lacks %q: %v", f, err)
		}
	}
}

func TestUnknownKeyRejected(t *testing.T) {
	_, err := Load(writeFile(t, "c.yml", minimal+"domian: x\n"), noEnv)
	if err == nil || !strings.Contains(err.Error(), "domian") {
		t.Fatalf("got %v", err)
	}
}

func TestTokenFile(t *testing.T) {
	tf := writeFile(t, "tok", tok+"\n\n")
	cfg := mustLoad(t, "domain: qa.example.com\ncredentials:\n  - {name: a, token_file: "+tf+"}\n")
	if cfg.Credentials[0].Token != tok {
		t.Errorf("token %q", cfg.Credentials[0].Token)
	}
}

func TestValidateToken(t *testing.T) {
	cfg := mustLoad(t, "domain: qa.example.com\ncredentials:\n  - {name: one, token: "+tok+"}\n  - {name: two, token: another-token-123456}\n")
	if name, ok := cfg.ValidateToken("another-token-123456"); !ok || name != "two" {
		t.Errorf("got %q %v", name, ok)
	}
	for _, bad := range []string{"wrong-token-abcdefgh", "", tok[:10], tok + "x"} {
		if name, ok := cfg.ValidateToken(bad); ok || name != "" {
			t.Errorf("%q accepted as %q", bad, name)
		}
	}
}

func TestBlankTokenFileRejected(t *testing.T) {
	tf := writeFile(t, "blank.token", "\n")
	_, err := Load(writeFile(t, "c.yml", "domain: qa.example.com\ncredentials:\n  - {name: a, token_file: "+tf+"}\n"), noEnv)
	var ve *ValidationError
	if !errors.As(err, &ve) || !strings.Contains(err.Error(), "credentials[0].token") {
		t.Fatalf("expected token problem, got %v", err)
	}
	// A config with an empty credential must never accept the empty token.
	cfg := &Config{Credentials: []Credential{{Name: "a"}}}
	if _, ok := cfg.ValidateToken(""); ok {
		t.Error("empty token accepted")
	}
	if cfg.Validate() == nil {
		t.Error("empty token passed Validate")
	}
}

func TestClampTTL(t *testing.T) {
	cfg := mustLoad(t, minimal)
	tests := []struct {
		in      time.Duration
		want    time.Duration
		wantErr bool
	}{
		{0, 24 * time.Hour, false},
		{time.Hour, time.Hour, false},
		{72 * time.Hour, 72 * time.Hour, false},
		{72*time.Hour + time.Second, 0, true},
		{-time.Second, 0, true},
	}
	for _, tt := range tests {
		got, err := cfg.ClampTTL(tt.in)
		if tt.wantErr {
			if !errors.Is(err, ErrTTLTooLong) {
				t.Errorf("%s: err %v", tt.in, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("%s: got %s, %v", tt.in, got, err)
		}
	}
}

func TestCheckSidecar(t *testing.T) {
	cfg := mustLoad(t, minimal)
	if err := cfg.CheckSidecar("postgres", "15"); err != nil {
		t.Errorf("valid: %v", err)
	}
	if err := cfg.CheckSidecar("mysql", "8"); err == nil || !strings.Contains(err.Error(), "postgres") {
		t.Errorf("unknown type: %v", err)
	}
	err := cfg.CheckSidecar("postgres", "9")
	if err == nil || !strings.Contains(err.Error(), "14, 15, 16") {
		t.Errorf("unknown version: %v", err)
	}
}

func TestResolveSidecarVersion(t *testing.T) {
	cfg := mustLoad(t, minimal)
	if v, err := cfg.ResolveSidecarVersion("postgres", ""); err != nil || v != "16" {
		t.Errorf("got %q %v", v, err)
	}
	if v, err := cfg.ResolveSidecarVersion("postgres", "14"); err != nil || v != "14" {
		t.Errorf("got %q %v", v, err)
	}
	if _, err := cfg.ResolveSidecarVersion("redis", ""); err == nil {
		t.Error("want error for unknown type")
	}
}

func TestCredentialRedaction(t *testing.T) {
	cfg := mustLoad(t, minimal)
	for _, s := range []string{
		fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg),
		fmt.Sprintf("%v %+v %#v", *cfg, cfg.Credentials, cfg.Credentials[0]),
	} {
		if strings.Contains(s, tok) {
			t.Errorf("token leaked: %s", s)
		}
	}
}

func TestProxyAndStateSettings(t *testing.T) {
	load := func(yaml string, env map[string]string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "c.yml")
		yaml += "\ndomain: qa.example.com\ncredentials: [{name: a, token: 0123456789abcdef}]\n"
		if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p, func(k string) string { return env[k] })
	}
	c, err := load("proxy_listen: \":81\"\nurl_scheme: https\nworkdir: /w/ws\nstate_dir: /s", nil)
	if err != nil || c.ProxyListen != ":81" || c.URLScheme != "https" || c.StateDir != "/s" {
		t.Errorf("%+v %v", c, err)
	}
	if c, err = load("", map[string]string{"QA_RUNNER_PROXY_LISTEN": ":82", "QA_RUNNER_WORKDIR": "/w/ws"}); err != nil || c.ProxyListen != ":82" || c.StateDir != "/w/state" {
		t.Errorf("%+v %v", c, err)
	}
	for _, bad := range []string{"url_scheme: ftp", "workdir: /w\nstate_dir: /w", "workdir: /w\nstate_dir: /w/state"} {
		if _, err := load(bad, nil); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
