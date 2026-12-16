// Command qa-runner runs the QA Runner service.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/wigy/qa-runner/internal/api"
	"github.com/wigy/qa-runner/internal/config"
	"github.com/wigy/qa-runner/internal/routing"
	"github.com/wigy/qa-runner/internal/runner"
	"github.com/wigy/qa-runner/internal/workspace"
)

func main() {
	cfg, err := config.Load(os.Getenv("QA_RUNNER_CONFIG"), os.Getenv)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	names := make([]string, 0, len(cfg.Credentials))
	for _, c := range cfg.Credentials {
		names = append(names, c.Name)
	}
	log.Printf("domain %s; limits: max_deployments=%d memory_mb=%d cpus=%v; credentials: %s",
		cfg.Domain, cfg.Limits.MaxDeployments, cfg.Limits.MemoryMBPerDeployment,
		cfg.Limits.CPUsPerDeployment, strings.Join(names, ", "))

	addr := cfg.Listen
	workdir := cfg.Workdir
	wsm, err := workspace.New(workdir)
	if err != nil {
		log.Fatalf("workspace: %v", err)
	}
	_ = wsm // used by the Deployment Manager once wired in
	log.Printf("workspace root: %s", workdir)

	settings, err := api.LoadEnvSettings(os.Getenv)
	if err != nil {
		log.Fatalf("api settings: %v", err)
	}
	manager := api.NewMemManager(settings, nil)

	srv := &http.Server{
		Addr: addr,
		Handler: api.NewServer(api.Deps{
			Runner:   runner.New(runner.NewDockerCLI(), os.Getenv("QA_RUNNER_LOG_DIR")),
			Settings: settings,
			Manager:  manager,
		}),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 2)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Printf("qa-runner listening on %s", addr)

	servers := []*http.Server{srv}
	if domain := os.Getenv("QA_RUNNER_DOMAIN"); domain == "" {
		log.Print("QA_RUNNER_DOMAIN is empty: wildcard proxy not started")
	} else {
		reg, err := routing.NewRegistry(domain)
		if err != nil {
			log.Fatalf("routing: %v", err)
		}
		proxyAddr := os.Getenv("QA_RUNNER_PROXY_LISTEN")
		if proxyAddr == "" {
			proxyAddr = ":80"
		}
		// No response timeouts: streaming and WebSockets must keep working.
		psrv := &http.Server{
			Addr:              proxyAddr,
			Handler:           routing.NewProxy(reg),
			ReadHeaderTimeout: 15 * time.Second,
		}
		servers = append(servers, psrv)
		go func() { errCh <- psrv.ListenAndServe() }()
		log.Printf("proxy for *.%s listening on %s", domain, proxyAddr)
	}

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	case <-ctx.Done():
		log.Print("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, s := range servers {
			if err := s.Shutdown(shutdownCtx); err != nil {
				log.Fatalf("shutdown error: %v", err)
			}
		}
	}
}
