// Package api implements the qa-runner Control API.
package api

import (
	"net/http"

	"github.com/wigy/qa-runner/internal/runner"
)

// Deps holds the dependencies of the API handlers. Later specs extend it.
type Deps struct {
	// Runner builds and runs deployments; may be nil.
	Runner *runner.Runner
	// Settings provides tokens and TTL limits; may be nil until routes are mounted.
	Settings Settings
	// Manager handles deployments; may be nil until routes are mounted.
	Manager Manager
}

// NewServer builds the HTTP handler serving the Control API.
func NewServer(deps Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	if deps.Settings != nil && deps.Manager != nil {
		registerDeploymentRoutes(mux, deps.Settings, deps.Manager)
	}
	return mux
}

func handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}
