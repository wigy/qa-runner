// Command qa-runner runs the QA Runner service.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wigy/qa-runner/internal/api"
	"github.com/wigy/qa-runner/internal/workspace"
)

func main() {
	addr := os.Getenv("QA_RUNNER_LISTEN")
	if addr == "" {
		addr = ":8080"
	}

	workdir := os.Getenv("QA_RUNNER_WORKDIR")
	if workdir == "" {
		workdir = "/var/lib/qa-runner/workspaces"
	}
	wsm, err := workspace.New(workdir)
	if err != nil {
		log.Fatalf("workspace: %v", err)
	}
	_ = wsm // used by the Deployment Manager once wired in
	log.Printf("workspace root: %s", workdir)

	srv := &http.Server{
		Addr:         addr,
		Handler:      api.NewServer(api.Deps{}),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Printf("qa-runner listening on %s", addr)

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	case <-ctx.Done():
		log.Print("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Fatalf("shutdown error: %v", err)
		}
	}
}
