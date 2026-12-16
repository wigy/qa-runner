package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// KindPostgres is the only sidecar kind.
const KindPostgres = "postgres"

const (
	postgresAlias    = "postgres"
	postgresPort     = "5432"
	postgresDataPath = "/var/lib/postgresql/data"
	defaultPGName    = "app"

	defaultReadyTimeout  = 60 * time.Second
	defaultReadyInterval = 500 * time.Millisecond
	sidecarLogTail       = 4096
)

// Sidecar is a backing service started next to the service container.
type Sidecar struct {
	Name     string // the manifest's name for it; gives QA_SIDECAR_<NAME>_* variables
	Kind     string // "postgres"
	Version  string // "16"
	Database string // default "app"
	User     string // default "app"
}

func (s Sidecar) withDefaults() Sidecar {
	if s.Database == "" {
		s.Database = defaultPGName
	}
	if s.User == "" {
		s.User = defaultPGName
	}
	return s
}

// SidecarCatalog maps a sidecar kind and version to a container image.
type SidecarCatalog interface {
	Image(kind, version string) (image string, ok bool)
}

// StaticCatalog is a fixed catalog: kind -> version -> image tag suffix is
// derived as "<kind>:<version>" for the listed versions.
type StaticCatalog map[string][]string

// DefaultCatalog offers PostgreSQL 14 to 17, pinned by major tag.
func DefaultCatalog() StaticCatalog {
	return StaticCatalog{KindPostgres: {"14", "15", "16", "17"}}
}

// Image implements SidecarCatalog.
func (c StaticCatalog) Image(kind, version string) (string, bool) {
	for _, v := range c[kind] {
		if v == version {
			return kind + ":" + version, true
		}
	}
	return "", false
}

// Versions returns the offered versions of a kind.
func (c StaticCatalog) Versions(kind string) []string {
	return append([]string(nil), c[kind]...)
}

// ErrUnknownSidecarVersion is returned for a sidecar kind or version that the
// catalog does not offer.
var ErrUnknownSidecarVersion = errors.New("unknown sidecar version")

var pgIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// PostgresContainerName returns the sidecar container name of a deployment.
func PostgresContainerName(id string) string { return "qa-" + id + "-postgres" }

// PostgresVolumeName returns the sidecar data volume name of a deployment.
func PostgresVolumeName(id string) string { return "qa-" + id + "-pgdata" }

func (r *Runner) catalog() SidecarCatalog {
	if r.Catalog != nil {
		return r.Catalog
	}
	return DefaultCatalog()
}

// checkSidecars validates the requested sidecars; nothing is created.
func (r *Runner) checkSidecars(d Deployment) error {
	if len(d.Sidecars) > 1 {
		return errors.New("at most one sidecar is supported")
	}
	for _, sc := range d.Sidecars {
		if sc.Kind != KindPostgres {
			return fmt.Errorf("%w: unsupported sidecar kind %q", ErrUnknownSidecarVersion, sc.Kind)
		}
		sc = sc.withDefaults()
		if !pgIdentRe.MatchString(sc.Database) || !pgIdentRe.MatchString(sc.User) {
			return fmt.Errorf("invalid postgres database %q or user %q", sc.Database, sc.User)
		}
		cat := r.catalog()
		if _, ok := cat.Image(sc.Kind, sc.Version); !ok {
			offered := ""
			if vl, ok := cat.(interface{ Versions(string) []string }); ok {
				v := vl.Versions(sc.Kind)
				sort.Strings(v)
				offered = " (offered: " + strings.Join(v, ", ") + ")"
			}
			return fmt.Errorf("%w: %s %q%s", ErrUnknownSidecarVersion, sc.Kind, sc.Version, offered)
		}
	}
	return nil
}

// newPassword returns 32 random hex characters.
func newPassword() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// postgresEnv returns the service env: the manifest env plus the connection
// variables, which the manifest cannot override.
func postgresEnv(manifest map[string]string, sc Sidecar, password string) map[string]string {
	env := make(map[string]string, len(manifest)+6)
	for k, v := range manifest {
		env[k] = v
	}
	env["DATABASE_URL"] = fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", sc.User, password, postgresAlias, postgresPort, sc.Database)
	env["PGHOST"] = postgresAlias
	env["PGPORT"] = postgresPort
	env["PGUSER"] = sc.User
	env["PGPASSWORD"] = password
	env["PGDATABASE"] = sc.Database
	if sc.Name != "" {
		p := "QA_SIDECAR_" + strings.ToUpper(sc.Name) + "_"
		env[p+"URL"] = env["DATABASE_URL"]
		env[p+"HOST"] = postgresAlias
		env[p+"PORT"] = postgresPort
		env[p+"USER"] = sc.User
		env[p+"PASSWORD"] = password
		env[p+"DATABASE"] = sc.Database
	}
	return env
}

// redact removes secret from the error text.
func redact(err error, secret string) error {
	if err == nil || secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "***"))
}

// startPostgres runs the sidecar and waits until it accepts connections. It
// returns the generated password, also on error.
// postgresCaps are the capabilities the postgres image entrypoint needs to
// fix ownership of its data directory and drop to the postgres user.
var postgresCaps = []string{"CHOWN", "FOWNER", "DAC_OVERRIDE", "SETUID", "SETGID"}

func (r *Runner) startPostgres(ctx context.Context, id string, sc Sidecar) (string, error) {
	image, ok := r.catalog().Image(sc.Kind, sc.Version)
	if !ok {
		return "", fmt.Errorf("%w: %s %q", ErrUnknownSidecarVersion, sc.Kind, sc.Version)
	}
	pw, err := newPassword()
	if err != nil {
		return "", fmt.Errorf("generate password: %w", err)
	}
	name := PostgresContainerName(id)
	_, err = r.Engine.Run(ctx, RunOpts{
		Name:         name,
		Image:        image,
		Network:      NetworkName(id),
		DeploymentID: id,
		Aliases:      []string{postgresAlias},
		CapAdd:       postgresCaps,
		Volumes:      []Volume{{Name: PostgresVolumeName(id), Path: postgresDataPath}},
		Env:          map[string]string{"POSTGRES_DB": sc.Database, "POSTGRES_USER": sc.User, "POSTGRES_PASSWORD": pw},
	})
	if err != nil {
		return pw, fmt.Errorf("run postgres sidecar: %w", err)
	}
	return pw, r.waitPostgres(ctx, name, sc.User)
}

func (r *Runner) waitPostgres(ctx context.Context, name, user string) error {
	timeout, interval := r.readyTimeout, r.readyInterval
	if timeout <= 0 {
		timeout = defaultReadyTimeout
	}
	if interval <= 0 {
		interval = defaultReadyInterval
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		_, last = r.Engine.Exec(wctx, name, []string{"pg_isready", "-h", "127.0.0.1", "-U", user})
		if last == nil {
			return nil
		}
		select {
		case <-wctx.Done():
			var logs bytes.Buffer
			lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = r.Engine.Logs(lctx, name, &logs)
			lcancel()
			b := logs.Bytes()
			if len(b) > sidecarLogTail {
				b = b[len(b)-sidecarLogTail:]
			}
			return fmt.Errorf("postgres sidecar not ready after %s: %v; logs:\n%s", timeout, last, b)
		case <-time.After(interval):
		}
	}
}
