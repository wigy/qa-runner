package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ErrInvalid is matched by errors.Is for a *ValidationError.
var ErrInvalid = errors.New("invalid config")

// Problem is one validation problem at a field path.
type Problem struct {
	Field   string
	Message string
}

// ValidationError lists every problem found in the configuration.
type ValidationError struct {
	Problems []Problem
}

func (e *ValidationError) Error() string {
	var b strings.Builder
	b.WriteString("invalid config:")
	for _, p := range e.Problems {
		b.WriteString("\n  - ")
		if p.Field != "" {
			b.WriteString(p.Field + ": ")
		}
		b.WriteString(p.Message)
	}
	return b.String()
}

// Is makes errors.Is(err, ErrInvalid) true.
func (e *ValidationError) Is(target error) bool { return target == ErrInvalid }

var (
	credNameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	sidecarNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	dnsLabelRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

const minTokenLen = 16

func sortStrings(s []string) { sort.Strings(s) }

// Validate checks the configuration and returns a *ValidationError listing
// all problems.
func (c *Config) Validate() error {
	if ps := c.problems(); len(ps) > 0 {
		return &ValidationError{Problems: ps}
	}
	return nil
}

func validDomain(d string) bool {
	if d == "" || len(d) > 253 {
		return false
	}
	for _, l := range strings.Split(d, ".") {
		if !dnsLabelRe.MatchString(l) {
			return false
		}
	}
	return true
}

func (c *Config) problems() []Problem {
	var ps []Problem
	add := func(field, format string, args ...any) {
		ps = append(ps, Problem{Field: field, Message: fmt.Sprintf(format, args...)})
	}

	if c.Listen == "" {
		add("listen", "must not be empty")
	}
	if c.ProxyListen == "" {
		add("proxy_listen", "must not be empty")
	}
	if c.URLScheme != "http" && c.URLScheme != "https" {
		add("url_scheme", "must be http or https, got %q", c.URLScheme)
	}
	if c.Workdir == "" {
		add("workdir", "must not be empty")
	} else if rel, err := filepath.Rel(c.Workdir, c.StateDir); c.StateDir != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		// Everything in workdir without a running deployment is removed.
		add("state_dir", "must not be inside workdir")
	}
	if c.Domain == "" {
		add("domain", "required")
	} else if !validDomain(c.Domain) {
		add("domain", "must be a lowercase DNS name without scheme, wildcard or port, got %q", c.Domain)
	}

	if c.Limits.MaxDeployments < 1 {
		add("limits.max_deployments", "must be at least 1, got %d", c.Limits.MaxDeployments)
	}
	if c.Limits.MemoryMBPerDeployment < 0 {
		add("limits.memory_mb_per_deployment", "must not be negative, got %d", c.Limits.MemoryMBPerDeployment)
	}
	if c.Limits.CPUsPerDeployment < 0 {
		add("limits.cpus_per_deployment", "must not be negative, got %v", c.Limits.CPUsPerDeployment)
	}

	if c.Expiry.DefaultTTL <= 0 {
		add("expiry.default_ttl", "must be greater than 0, got %s", c.Expiry.DefaultTTL)
	}
	if c.Expiry.MaxTTL < c.Expiry.DefaultTTL {
		add("expiry.max_ttl", "must be at least default_ttl (%s), got %s", c.Expiry.DefaultTTL, c.Expiry.MaxTTL)
	}
	if c.Expiry.CleanupInterval <= 0 {
		add("expiry.cleanup_interval", "must be greater than 0, got %s", c.Expiry.CleanupInterval)
	}

	if len(c.Credentials) == 0 {
		add("credentials", "required: at least one credential")
	}
	seen := map[string]bool{}
	for i, cr := range c.Credentials {
		f := fmt.Sprintf("credentials[%d]", i)
		if cr.Name == "" {
			add(f+".name", "must not be empty")
		} else if !credNameRe.MatchString(cr.Name) {
			add(f+".name", "invalid name %q (must match %s)", cr.Name, credNameRe)
		} else if seen[cr.Name] {
			add(f+".name", "duplicate credential name %q", cr.Name)
		}
		seen[cr.Name] = true
		if len(strings.TrimRight(cr.Token, " \t\r\n")) < minTokenLen {
			add(f+".token", "must be at least %d characters", minTokenLen)
		}
	}

	names := make([]string, 0, len(c.Sidecars))
	for n := range c.Sidecars {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		st := c.Sidecars[n]
		f := "sidecars." + n
		if !sidecarNameRe.MatchString(n) {
			add(f, "invalid sidecar type name %q (must match %s)", n, sidecarNameRe)
		} else if n != "postgres" {
			add(f, "unsupported sidecar type %q (allowed: postgres)", n)
		}
		if len(st.Versions) == 0 {
			add(f+".versions", "at least one version is required")
		}
		vs := map[string]bool{}
		for i, v := range st.Versions {
			if v == "" {
				add(fmt.Sprintf("%s.versions[%d]", f, i), "must not be empty")
			} else if vs[v] {
				add(fmt.Sprintf("%s.versions[%d]", f, i), "duplicate version %q", v)
			}
			vs[v] = true
		}
		if len(st.Versions) > 0 && !vs[st.DefaultVersion] {
			add(f+".default_version", "%q is not one of versions (%s)", st.DefaultVersion, strings.Join(st.Versions, ", "))
		}
	}
	return ps
}
