package deployment

import (
	"context"
	"errors"
)

// ErrNotFound is returned when a deployment does not exist.
var ErrNotFound = errors.New("deployment not found")

// ErrExists is returned when creating a deployment whose id is taken.
var ErrExists = errors.New("deployment already exists")

// Store persists deployments. Implementations return copies.
type Store interface {
	Create(ctx context.Context, d *Deployment) error
	Get(ctx context.Context, id string) (*Deployment, error)
	Update(ctx context.Context, d *Deployment) error
	List(ctx context.Context) ([]*Deployment, error)
	CountActive(ctx context.Context) (int, error)
}
