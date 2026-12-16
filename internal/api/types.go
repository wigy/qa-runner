package api

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned by a Manager when a deployment does not exist.
var ErrNotFound = errors.New("deployment not found")

// ErrConflict is returned by Manager.Restart when the original deployment is
// still active (queued, building, starting, initializing data or running).
var ErrConflict = errors.New("deployment is still active")

// ErrBusy is returned by Manager.Launch and Restart when the server runs as
// many deployments as it may and the queue is full.
var ErrBusy = errors.New("no capacity for another deployment")

// Settings is the server configuration consumed by the API.
type Settings interface {
	// APITokens returns the accepted Shipwerk bearer tokens.
	APITokens() []string
	// DefaultTTL is used when a launch request gives no ttl.
	DefaultTTL() time.Duration
	// MaxTTL is the largest accepted ttl.
	MaxTTL() time.Duration
}

// Status is the lifecycle status of a deployment.
type Status string

const (
	StatusQueued           Status = "queued"
	StatusBuilding         Status = "building"
	StatusStarting         Status = "starting"
	StatusInitializingData Status = "initializing_data"
	StatusRunning          Status = "running"
	StatusStopping         Status = "stopping" // being torn down
	StatusFailed           Status = "failed"
	StatusStopped          Status = "stopped"
	StatusExpired          Status = "expired"
)

// Deployment is the API view of a deployment.
type Deployment struct {
	ID            string
	Repo          string
	Hash          string
	Status        Status
	URL           string
	ExpiresAt     *time.Time
	CreatedAt     time.Time
	FailureReason string
}

// LaunchRequest describes a deployment to launch.
type LaunchRequest struct {
	Repo, Credentials, Hash string
	TTL                     time.Duration
}

// Manager manages deployments on behalf of the API.
type Manager interface {
	Launch(ctx context.Context, r LaunchRequest) (Deployment, error)
	Get(ctx context.Context, id string) (Deployment, error)  // ErrNotFound
	Stop(ctx context.Context, id string) (Deployment, error) // ErrNotFound
	// Restart launches the same repo and hash as deployment id again as a new
	// deployment. ttl <= 0 means the default. ErrNotFound if id is unknown,
	// ErrConflict if the deployment is still active.
	Restart(ctx context.Context, id, credentials string, ttl time.Duration) (Deployment, error)
}
