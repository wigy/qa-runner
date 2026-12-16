// Package config holds the validated, immutable runner configuration.
package config

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ErrTTLTooLong is wrapped by ClampTTL errors for invalid requested TTLs.
var ErrTTLTooLong = errors.New("requested ttl is not allowed")

// Config is the runner configuration. Treat it as read-only after Load.
type Config struct {
	Listen      string // Control API
	ProxyListen string // wildcard proxy
	URLScheme   string // of deployments' public URLs: http or https
	Workdir     string
	StateDir    string // the deployment records; default "state" next to Workdir
	Domain      string
	Limits      Limits
	Expiry      Expiry
	Credentials []Credential
	Sidecars    map[string]SidecarType
}

// Limits are capacity settings. Zero memory or CPUs means unlimited.
type Limits struct {
	MaxDeployments        int
	MemoryMBPerDeployment int
	CPUsPerDeployment     float64
}

// Expiry holds deployment lifetime policy.
type Expiry struct {
	DefaultTTL      time.Duration
	MaxTTL          time.Duration
	CleanupInterval time.Duration
}

// Credential is an accepted Shipwerk bearer token.
type Credential struct {
	Name  string
	Token string
}

// String redacts the token.
func (c Credential) String() string { return fmt.Sprintf("{Name:%s Token:[redacted]}", c.Name) }

// GoString redacts the token.
func (c Credential) GoString() string {
	return fmt.Sprintf("config.Credential{Name:%q, Token:\"[redacted]\"}", c.Name)
}

// SidecarType is one entry of the sidecar catalog.
type SidecarType struct {
	Versions       []string
	DefaultVersion string
}

// Default returns the default configuration (which is not valid on its own:
// domain and credentials are required).
func Default() Config {
	return Config{
		Listen:      ":8080",
		ProxyListen: ":80",
		URLScheme:   "http",
		Workdir:     "/var/lib/qa-runner/workspaces",
		Limits:      Limits{MaxDeployments: 10},
		Expiry: Expiry{
			DefaultTTL:      24 * time.Hour,
			MaxTTL:          72 * time.Hour,
			CleanupInterval: 5 * time.Minute,
		},
		Sidecars: map[string]SidecarType{
			"postgres": {Versions: []string{"14", "15", "16"}, DefaultVersion: "16"},
		},
	}
}

type rawConfig struct {
	Listen      *string `yaml:"listen"`
	ProxyListen *string `yaml:"proxy_listen"`
	URLScheme   *string `yaml:"url_scheme"`
	Workdir     *string `yaml:"workdir"`
	StateDir    *string `yaml:"state_dir"`
	Domain      *string `yaml:"domain"`
	Limits      *struct {
		MaxDeployments        *int     `yaml:"max_deployments"`
		MemoryMBPerDeployment *int     `yaml:"memory_mb_per_deployment"`
		CPUsPerDeployment     *float64 `yaml:"cpus_per_deployment"`
	} `yaml:"limits"`
	Expiry *struct {
		DefaultTTL      *string `yaml:"default_ttl"`
		MaxTTL          *string `yaml:"max_ttl"`
		CleanupInterval *string `yaml:"cleanup_interval"`
	} `yaml:"expiry"`
	Credentials []struct {
		Name      string `yaml:"name"`
		Token     string `yaml:"token"`
		TokenFile string `yaml:"token_file"`
	} `yaml:"credentials"`
	Sidecars map[string]struct {
		Versions       []string `yaml:"versions"`
		DefaultVersion string   `yaml:"default_version"`
	} `yaml:"sidecars"`
}

// Load reads the YAML file at path (if non-empty), overlays it on the
// defaults, applies the QA_RUNNER_LISTEN, QA_RUNNER_PROXY_LISTEN and
// QA_RUNNER_WORKDIR overrides,
// resolves token files and validates. Errors for invalid content are
// *ValidationError.
func Load(path string, getenv func(string) string) (*Config, error) {
	cfg := Default()
	var ps []Problem

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		var raw rawConfig
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
			return nil, &ValidationError{Problems: []Problem{{Message: "parse " + path + ": " + err.Error()}}}
		}
		ps = append(ps, overlay(&cfg, &raw)...)
	}

	if getenv != nil {
		if v := getenv("QA_RUNNER_LISTEN"); v != "" {
			cfg.Listen = v
		}
		if v := getenv("QA_RUNNER_PROXY_LISTEN"); v != "" {
			cfg.ProxyListen = v
		}
		if v := getenv("QA_RUNNER_WORKDIR"); v != "" {
			cfg.Workdir = v
		}
	}
	if cfg.StateDir == "" && cfg.Workdir != "" {
		cfg.StateDir = filepath.Join(filepath.Dir(filepath.Clean(cfg.Workdir)), "state")
	}

	ps = append(ps, cfg.problems()...)
	if len(ps) > 0 {
		return nil, &ValidationError{Problems: ps}
	}
	return &cfg, nil
}

func overlay(cfg *Config, raw *rawConfig) []Problem {
	var ps []Problem
	add := func(field, format string, args ...any) {
		ps = append(ps, Problem{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	if raw.Listen != nil {
		cfg.Listen = *raw.Listen
	}
	if raw.ProxyListen != nil {
		cfg.ProxyListen = *raw.ProxyListen
	}
	if raw.URLScheme != nil {
		cfg.URLScheme = *raw.URLScheme
	}
	if raw.Workdir != nil {
		cfg.Workdir = *raw.Workdir
	}
	if raw.StateDir != nil {
		cfg.StateDir = *raw.StateDir
	}
	if raw.Domain != nil {
		cfg.Domain = *raw.Domain
	}
	if l := raw.Limits; l != nil {
		if l.MaxDeployments != nil {
			cfg.Limits.MaxDeployments = *l.MaxDeployments
		}
		if l.MemoryMBPerDeployment != nil {
			cfg.Limits.MemoryMBPerDeployment = *l.MemoryMBPerDeployment
		}
		if l.CPUsPerDeployment != nil {
			cfg.Limits.CPUsPerDeployment = *l.CPUsPerDeployment
		}
	}
	if e := raw.Expiry; e != nil {
		dur := func(field string, s *string, dst *time.Duration) {
			if s == nil {
				return
			}
			d, err := time.ParseDuration(*s)
			if err != nil {
				add(field, "invalid duration %q", *s)
				return
			}
			*dst = d
		}
		dur("expiry.default_ttl", e.DefaultTTL, &cfg.Expiry.DefaultTTL)
		dur("expiry.max_ttl", e.MaxTTL, &cfg.Expiry.MaxTTL)
		dur("expiry.cleanup_interval", e.CleanupInterval, &cfg.Expiry.CleanupInterval)
	}
	for i, c := range raw.Credentials {
		f := fmt.Sprintf("credentials[%d]", i)
		cred := Credential{Name: c.Name}
		switch {
		case c.Token != "" && c.TokenFile != "":
			add(f, "set only one of token and token_file")
		case c.TokenFile != "":
			b, err := os.ReadFile(c.TokenFile)
			if err != nil {
				add(f+".token_file", "cannot read token file: %v", errors.Unwrap(err))
			} else {
				cred.Token = strings.TrimRight(string(b), " \t\r\n")
			}
		default:
			cred.Token = strings.TrimRight(c.Token, " \t\r\n")
		}
		if c.Token == "" && c.TokenFile == "" {
			add(f, "one of token or token_file is required")
		}
		cfg.Credentials = append(cfg.Credentials, cred)
	}
	if raw.Sidecars != nil {
		cfg.Sidecars = map[string]SidecarType{}
		for name, s := range raw.Sidecars {
			st := SidecarType{Versions: s.Versions, DefaultVersion: s.DefaultVersion}
			if st.DefaultVersion == "" && len(st.Versions) > 0 {
				st.DefaultVersion = st.Versions[len(st.Versions)-1]
			}
			cfg.Sidecars[name] = st
		}
	}
	return ps
}

// ValidateToken returns the name of the credential matching token. It
// compares against every credential in constant time per comparison.
func (c *Config) ValidateToken(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	name, ok := "", false
	for _, cr := range c.Credentials {
		if subtle.ConstantTimeCompare([]byte(token), []byte(cr.Token)) == 1 && !ok {
			name, ok = cr.Name, true
		}
	}
	return name, ok
}

// ClampTTL returns DefaultTTL for 0, the request if within (0, MaxTTL], and an
// error wrapping ErrTTLTooLong otherwise.
func (c *Config) ClampTTL(requested time.Duration) (time.Duration, error) {
	switch {
	case requested == 0:
		return c.Expiry.DefaultTTL, nil
	case requested < 0:
		return 0, fmt.Errorf("%w: %s is negative", ErrTTLTooLong, requested)
	case requested > c.Expiry.MaxTTL:
		return 0, fmt.Errorf("%w: %s exceeds maximum %s", ErrTTLTooLong, requested, c.Expiry.MaxTTL)
	}
	return requested, nil
}

// CheckSidecar reports whether typ and version are offered.
func (c *Config) CheckSidecar(typ, version string) error {
	st, err := c.sidecar(typ)
	if err != nil {
		return err
	}
	for _, v := range st.Versions {
		if v == version {
			return nil
		}
	}
	return fmt.Errorf("unknown version %q for sidecar type %q (allowed: %s)", version, typ, strings.Join(st.Versions, ", "))
}

// ResolveSidecarVersion returns the type's default version if version is empty,
// otherwise version after checking it is offered.
func (c *Config) ResolveSidecarVersion(typ, version string) (string, error) {
	st, err := c.sidecar(typ)
	if err != nil {
		return "", err
	}
	if version == "" {
		return st.DefaultVersion, nil
	}
	if err := c.CheckSidecar(typ, version); err != nil {
		return "", err
	}
	return version, nil
}

func (c *Config) sidecar(typ string) (SidecarType, error) {
	st, ok := c.Sidecars[typ]
	if !ok {
		names := make([]string, 0, len(c.Sidecars))
		for n := range c.Sidecars {
			names = append(names, n)
		}
		sortStrings(names)
		return SidecarType{}, fmt.Errorf("unknown sidecar type %q (allowed: %s)", typ, strings.Join(names, ", "))
	}
	return st, nil
}
