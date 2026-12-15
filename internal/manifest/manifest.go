// Package manifest defines, parses and validates the project manifest
// (qa-runner.yml) that a project keeps in the root of its repository.
//
// The manifest describes how to build the project's container, which port
// the service listens on, how dependencies are provided (embedded in the
// image, extra processes in the same container, or sidecar containers) and
// how test data is seeded.
//
// # Environment contract
//
// The runner injects QA_PUBLIC_URL, QA_DEPLOYMENT_ID, QA_GIT_HASH and
// QA_PROJECT into the service and the seed command. For each sidecar <name>
// it injects QA_SIDECAR_<NAME>_URL, _HOST, _PORT, _USER, _PASSWORD and
// _DATABASE, where <NAME> is the uppercased sidecar name. The Build Runner
// implements the injection; this package only documents and reserves the
// names: env keys with the QA_ prefix are rejected in the manifest.
//
// Readiness is optional. Without ready, the service counts as ready when its
// TCP port accepts connections.
//
// # Versioning
//
// Version 1 has a single service under the service key. A later version 2
// can add a services map; version 1 manifests stay valid because Parse
// dispatches on version.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/wigy/qa-runner/internal/seed"
	"gopkg.in/yaml.v3"
)

// FileName is the manifest file name in the repository root.
const FileName = "qa-runner.yml"

// MaxSize is the maximum accepted manifest size in bytes.
const MaxSize = 64 << 10

const (
	defaultContext    = "."
	defaultDockerfile = "Dockerfile"
	defaultReadyTO    = 60 * time.Second
	maxReadyTO        = 10 * time.Minute
	maxSeedTO         = 30 * time.Minute
)

// Spec is the validated manifest.
type Spec struct {
	Version int
	Service Service
}

// Service describes the single service of a project.
type Service struct {
	Build     Build
	Port      int
	Env       map[string]string
	Ready     *Ready
	Processes []Process
	Embedded  []string
	Sidecars  []Sidecar
	Seed      Seed
}

// Build describes how to build the container image.
type Build struct {
	Context    string
	Dockerfile string
	Args       map[string]string
}

// Ready is an HTTP GET readiness check on the service port.
type Ready struct {
	Path    string
	Timeout time.Duration
}

// Process is an extra process started in the service container.
type Process struct {
	Name    string
	Command []string
}

// Sidecar is a sidecar container provided by QA Runner.
type Sidecar struct {
	Name    string
	Type    string
	Version string
}

// Seed is the test data initialization command.
type Seed struct {
	Command string
	Timeout time.Duration
}

// SeedConfig maps the seed settings onto the Test Data Initializer config.
func (s Service) SeedConfig() seed.Config {
	return seed.Config{Command: s.Seed.Command, Timeout: s.Seed.Timeout}
}

// Errors returned by Parse and Load.
var (
	ErrNotFound = errors.New("manifest not found")
	ErrInvalid  = errors.New("invalid manifest")
)

// raw types mirror the YAML document.
type rawSpec struct {
	Version *int        `yaml:"version"`
	Service *rawService `yaml:"service"`
}

type rawService struct {
	Build struct {
		Context    string            `yaml:"context"`
		Dockerfile string            `yaml:"dockerfile"`
		Args       map[string]string `yaml:"args"`
	} `yaml:"build"`
	Port  int               `yaml:"port"`
	Env   map[string]string `yaml:"env"`
	Ready *struct {
		Path    string `yaml:"path"`
		Timeout string `yaml:"timeout"`
	} `yaml:"ready"`
	Processes []struct {
		Name    string   `yaml:"name"`
		Command []string `yaml:"command"`
	} `yaml:"processes"`
	Dependencies struct {
		Embedded []string `yaml:"embedded"`
		Sidecars []struct {
			Name    string `yaml:"name"`
			Type    string `yaml:"type"`
			Version string `yaml:"version"`
		} `yaml:"sidecars"`
	} `yaml:"dependencies"`
	Seed struct {
		Command string `yaml:"command"`
		Timeout string `yaml:"timeout"`
	} `yaml:"seed"`
}

// Load reads and parses <repoDir>/qa-runner.yml.
func Load(repoDir string) (*Spec, error) {
	f, err := os.Open(filepath.Join(repoDir, FileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s does not exist in the repository root", ErrNotFound, FileName)
		}
		return nil, fmt.Errorf("open %s: %w", FileName, err)
	}
	defer f.Close()
	return Parse(f)
}

// Parse decodes, applies defaults to and validates a manifest. Unknown fields
// are rejected. Problems are reported as a *ValidationError matching ErrInvalid.
func Parse(r io.Reader) (*Spec, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", FileName, err)
	}
	if len(data) > MaxSize {
		return nil, invalid(Problem{Field: "", Message: fmt.Sprintf("%s exceeds the size limit of %d bytes", FileName, MaxSize)})
	}

	var raw rawSpec
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		var te *yaml.TypeError
		if errors.As(err, &te) {
			var ps []Problem
			for _, m := range te.Errors {
				ps = append(ps, Problem{Message: m})
			}
			return nil, invalid(ps...)
		}
		return nil, invalid(Problem{Message: "syntax error: " + err.Error()})
	}

	spec, problems := build(&raw)
	if len(problems) > 0 {
		return nil, invalid(problems...)
	}
	return spec, nil
}

func invalid(ps ...Problem) error { return &ValidationError{Problems: ps} }
