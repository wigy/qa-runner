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

	"github.com/wigy/qa-runner/internal/config"
	"github.com/wigy/qa-runner/internal/service"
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

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	svc, err := service.New(cfg, os.Getenv("QA_RUNNER_LOG_DIR"))
	if err != nil {
		log.Fatal(err)
	}
	if err := svc.Recover(ctx); err != nil {
		log.Printf("recovery: %v", err) // the rest can still be served
	}
	go svc.RunCleanup(ctx)

	servers := []*http.Server{
		{Addr: cfg.Listen, Handler: svc.API, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second},
		// No response timeouts: streaming and WebSockets must keep working.
		{Addr: cfg.ProxyListen, Handler: svc.Proxy, ReadHeaderTimeout: 15 * time.Second},
	}
	errCh := make(chan error, len(servers))
	for _, s := range servers {
		go func() { errCh <- s.ListenAndServe() }()
	}
	log.Printf("Control API listening on %s, proxy for *.%s on %s", cfg.Listen, cfg.Domain, cfg.ProxyListen)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	case <-ctx.Done():
		log.Print("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, s := range servers {
			if err := s.Shutdown(shutdownCtx); err != nil {
				log.Printf("shutdown: %v", err)
			}
		}
		svc.Shutdown(shutdownCtx)
	}
}
