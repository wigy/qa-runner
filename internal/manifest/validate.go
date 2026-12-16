package manifest

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Problem is one validation problem at a field path.
type Problem struct {
	Field   string
	Message string
}

// ValidationError lists every problem found in a manifest. It matches
// ErrInvalid with errors.Is.
type ValidationError struct {
	Problems []Problem

	// unavailable marks catalog failures; it makes the error match
	// ErrUnavailableSidecar as well.
	unavailable bool
}

func (e *ValidationError) Error() string {
	var b strings.Builder
	b.WriteString("invalid " + FileName + ":")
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
func (e *ValidationError) Is(target error) bool {
	return target == ErrInvalid || (target == ErrUnavailableSidecar && e.unavailable)
}

var (
	envKeyRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	sidecarNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// build applies defaults and validates, returning the Spec and all problems.
func build(raw *rawSpec) (*Spec, []Problem) {
	var ps []Problem
	add := func(field, format string, args ...any) {
		ps = append(ps, Problem{Field: field, Message: fmt.Sprintf(format, args...)})
	}

	spec := &Spec{}
	if raw.Version == nil {
		add("version", "unsupported manifest version 0 (supported: 1); version is required")
	} else if *raw.Version != 1 {
		add("version", "unsupported manifest version %d (supported: 1)", *raw.Version)
	} else {
		spec.Version = 1
	}

	rs := raw.Service
	if rs == nil {
		add("service", "required")
		return spec, ps
	}
	s := &spec.Service

	s.Build.Context = rs.Build.Context
	if s.Build.Context == "" {
		s.Build.Context = defaultContext
	}
	s.Build.Dockerfile = rs.Build.Dockerfile
	if s.Build.Dockerfile == "" {
		s.Build.Dockerfile = defaultDockerfile
	}
	s.Build.Args = rs.Build.Args
	if !filepath.IsLocal(s.Build.Context) {
		add("service.build.context", "must be a relative path inside the repository, got %q", s.Build.Context)
	}
	if !filepath.IsLocal(s.Build.Dockerfile) {
		add("service.build.dockerfile", "must be a relative path inside the repository, got %q", s.Build.Dockerfile)
	}

	s.Port = rs.Port
	if rs.Port == 0 {
		add("service.port", "required")
	} else if rs.Port < 1 || rs.Port > 65535 {
		add("service.port", "must be between 1 and 65535, got %d", rs.Port)
	}

	s.Env = rs.Env
	keys := make([]string, 0, len(rs.Env))
	for k := range rs.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := fmt.Sprintf("service.env.%s", k)
		switch {
		case !envKeyRe.MatchString(k):
			add(f, "invalid env var name %q (must match %s)", k, envKeyRe)
		case strings.HasPrefix(k, "QA_"):
			add(f, "env var names starting with QA_ are reserved for the runner")
		}
	}

	if rs.Ready != nil {
		r := &Ready{Path: rs.Ready.Path, Timeout: defaultReadyTO}
		if !strings.HasPrefix(r.Path, "/") {
			add("service.ready.path", "must start with \"/\", got %q", r.Path)
		}
		if rs.Ready.Timeout != "" {
			d, err := time.ParseDuration(rs.Ready.Timeout)
			switch {
			case err != nil:
				add("service.ready.timeout", "invalid duration %q", rs.Ready.Timeout)
			case d <= 0 || d > maxReadyTO:
				add("service.ready.timeout", "must be greater than 0 and at most %s, got %s", maxReadyTO, d)
			default:
				r.Timeout = d
			}
		}
		s.Ready = r
	}

	seen := map[string]bool{}
	for i, p := range rs.Processes {
		f := fmt.Sprintf("service.processes[%d]", i)
		if p.Name == "" {
			add(f+".name", "must not be empty")
		} else if seen[p.Name] {
			add(f+".name", "duplicate process name %q", p.Name)
		}
		seen[p.Name] = true
		if len(p.Command) == 0 || p.Command[0] == "" {
			add(f+".command", "must not be empty")
		}
		s.Processes = append(s.Processes, Process{Name: p.Name, Command: p.Command})
	}

	seenEmb := map[string]bool{}
	for i, e := range rs.Dependencies.Embedded {
		f := fmt.Sprintf("service.dependencies.embedded[%d]", i)
		if e != "sqlite" {
			add(f, "unknown embedded dependency %q (allowed: sqlite)", e)
		} else if seenEmb[e] {
			add(f, "duplicate embedded dependency %q", e)
		}
		seenEmb[e] = true
	}
	s.Embedded = rs.Dependencies.Embedded

	seenSc := map[string]bool{}
	for i, sc := range rs.Dependencies.Sidecars {
		f := fmt.Sprintf("service.dependencies.sidecars[%d]", i)
		if !sidecarNameRe.MatchString(sc.Name) {
			add(f+".name", "invalid sidecar name %q (must match %s)", sc.Name, sidecarNameRe)
		} else if seenSc[sc.Name] {
			add(f+".name", "duplicate sidecar name %q", sc.Name)
		}
		seenSc[sc.Name] = true
		if sc.Type == "" {
			add(f+".type", "must not be empty")
		}
		if sc.Version == "" {
			add(f+".version", "must not be empty")
		}
		s.Sidecars = append(s.Sidecars, Sidecar{Name: sc.Name, Type: sc.Type, Version: sc.Version})
	}

	s.Seed.Command = rs.Seed.Command
	if rs.Seed.Timeout != "" {
		d, err := time.ParseDuration(rs.Seed.Timeout)
		switch {
		case err != nil:
			add("service.seed.timeout", "invalid duration %q", rs.Seed.Timeout)
		case d < 0 || d > maxSeedTO:
			add("service.seed.timeout", "must be between 0 and %s, got %s", maxSeedTO, d)
		default:
			s.Seed.Timeout = d
		}
	}

	return spec, ps
}
