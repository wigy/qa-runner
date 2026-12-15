// Package expiry finds deployments past their TTL and tears them down.
package expiry

import (
	"context"
	"time"
)

// Deployment is the subset of a deployment record the sweeper needs.
type Deployment struct {
	ID        string
	Status    string    // e.g. running, starting, closed, expired, failed
	ExpiresAt time.Time // launch time + effective TTL, set at launch
}

// DeploymentSource lists active deployments: not closed by Shipwerk,
// and not already expired or failed.
type DeploymentSource interface {
	ListActive(ctx context.Context) ([]Deployment, error)
}

// Expirer tears down containers, sidecars, checkout and route, and marks the
// record expired. It must be idempotent.
type Expirer interface {
	Expire(ctx context.Context, id string) error
}

// Settings provides the sweep interval (default owned by Server Configuration).
type Settings interface {
	ExpiryInterval() time.Duration
}
