// Package service connects QA Runner's parts into the running service: the
// Control API, the Deployment Manager with everything it uses (source
// fetcher, manifest, build runner, routing, seeding), the wildcard proxy and
// the expiry cleanup.
package service

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/wigy/qa-runner/internal/api"
	"github.com/wigy/qa-runner/internal/config"
	"github.com/wigy/qa-runner/internal/deployment"
	"github.com/wigy/qa-runner/internal/expiry"
	"github.com/wigy/qa-runner/internal/manifest"
	"github.com/wigy/qa-runner/internal/routing"
	"github.com/wigy/qa-runner/internal/runner"
	"github.com/wigy/qa-runner/internal/source"
)

// Service is QA Runner, ready to serve.
type Service struct {
	API   http.Handler // Control API, on Config.Listen
	Proxy http.Handler // deployments by subdomain, on Config.ProxyListen

	cfg     *config.Config
	store   *deployment.FileStore
	manager *deployment.Manager
	sweeper *expiry.Sweeper
}

// New builds the service from a validated configuration. logDir keeps the
// build logs ("" for a directory under the system's temporary one).
func New(cfg *config.Config, logDir string) (*Service, error) {
	if err := os.MkdirAll(cfg.Workdir, 0o700); err != nil {
		return nil, fmt.Errorf("workdir: %w", err)
	}
	store, err := deployment.OpenFileStore(cfg.StateDir, deployment.FileStoreOptions{})
	if err != nil {
		return nil, err
	}
	reg, err := routing.NewRegistry(cfg.Domain)
	if err != nil {
		return nil, err
	}

	engine := runner.NewDockerCLI()
	run := runner.New(engine, logDir)
	run.Limits = limits(cfg.Limits)
	images, offered := runner.StaticCatalog{}, manifest.MapCatalog{}
	for name, sc := range cfg.Sidecars {
		images[name], offered[name] = sc.Versions, sc.Versions
	}
	run.Catalog = images

	b := &builder{run: run, engine: engine, store: store, url: func(host string) string { return publicURL(cfg, host) }}
	m := deployment.NewManager(deployment.Config{
		MaxDeployments: cfg.Limits.MaxDeployments,
		MaxQueue:       cfg.Limits.MaxDeployments,
		DefaultTTL:     cfg.Expiry.DefaultTTL,
		MaxTTL:         cfg.Expiry.MaxTTL,
		WorkDir:        cfg.Workdir,
	}, store, deployment.Deps{
		Fetcher:     fetcher{source.New(source.NewExecGit())},
		Manifests:   manifests{offered},
		Builder:     b,
		Router:      &router{reg: reg, store: store},
		Initializer: newInitializer(b),
		Inspector:   inspector{store: store, exec: dockerOutput},
	})

	s := &Service{cfg: cfg, store: store, manager: m, Proxy: routing.NewProxy(reg)}
	mux := http.NewServeMux()
	mux.Handle("/", api.NewServer(api.Deps{Settings: settings{cfg}, Manager: &control{m: m, b: b}}))
	mux.HandleFunc("GET /certificate", allowCertificate(cfg.Domain, reg))
	s.API = mux
	s.sweeper = &expiry.Sweeper{
		Source:    active{m},
		Expirer:   expirer{m},
		Inventory: expiry.Inventory{Workspace: expiry.WorkspaceInventory{Root: cfg.Workdir}},
		Known:     known{m},
	}
	return s, nil
}

// Recover brings the records in line with what still runs after a restart.
// Call it once, before serving.
func (s *Service) Recover(ctx context.Context) error { return s.manager.Recover(ctx, time.Now()) }

// RunCleanup expires deployments past their time and removes what is left
// over, every cleanup interval until ctx ends.
func (s *Service) RunCleanup(ctx context.Context) {
	expiry.Run(ctx, s.cfg.Expiry.CleanupInterval, func(ctx context.Context) {
		_ = s.sweeper.RunOnce(ctx) // logs its failures
		if _, err := s.store.Purge(time.Now()); err != nil {
			slog.Error("purging old records failed", "err", err)
		}
	})
}

// Shutdown waits for launches in progress until ctx ends. Running
// deployments go on; Recover finds them at the next start.
func (s *Service) Shutdown(ctx context.Context) { s.manager.Shutdown(ctx) }

// limits translates the configured limits for docker; 0 is unlimited.
func limits(l config.Limits) runner.Limits {
	var out runner.Limits
	if l.MemoryMBPerDeployment > 0 {
		out.Memory = fmt.Sprintf("%dm", l.MemoryMBPerDeployment)
	}
	if l.CPUsPerDeployment > 0 {
		out.CPUs = fmt.Sprintf("%g", l.CPUsPerDeployment)
	}
	return out
}

// publicURL is where a deployment is reached. Plain http goes straight to
// the proxy, so it carries the proxy's port; https ends at a front proxy on
// the standard port.
func publicURL(cfg *config.Config, host string) string {
	if host == "" {
		return ""
	}
	if cfg.URLScheme == "http" {
		if _, port, err := net.SplitHostPort(cfg.ProxyListen); err == nil && port != "80" && port != "" {
			host = net.JoinHostPort(host, port)
		}
	}
	return cfg.URLScheme + "://" + host
}

// allowCertificate answers a front proxy that gets certificates on demand
// (Caddy's on_demand_tls ask): 200 when domain is the base domain or a
// deployment's address, else 404, so that nobody can have certificates
// requested for names that don't exist.
func allowCertificate(base string, reg *routing.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		domain := r.URL.Query().Get("domain")
		if _, ok := reg.LookupHost(domain); !ok && domain != base {
			http.Error(w, "no such deployment", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

// settings gives the API its tokens and TTLs from the configuration.
type settings struct{ cfg *config.Config }

func (s settings) APITokens() []string {
	var out []string
	for _, c := range s.cfg.Credentials {
		out = append(out, c.Token)
	}
	return out
}
func (s settings) DefaultTTL() time.Duration { return s.cfg.Expiry.DefaultTTL }
func (s settings) MaxTTL() time.Duration     { return s.cfg.Expiry.MaxTTL }
