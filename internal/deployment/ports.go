package deployment

import (
	"context"

	"github.com/wigy/qa-runner/internal/manifest"
)

// Credentials is an opaque secret used to fetch a repository. It is held in
// memory only and never printed or stored on the deployment record.
type Credentials struct{ Token string }

// String redacts the secret.
func (Credentials) String() string { return "[redacted]" }

// GoString redacts the secret.
func (Credentials) GoString() string { return "Credentials{[redacted]}" }

// Source identifies what to fetch.
type Source struct {
	Repo, GitHash string
	Credentials   Credentials
}

// Manifest is the project manifest of a deployment.
type Manifest struct {
	InitCommand string         // the seed command; empty: none
	Spec        *manifest.Spec // the whole manifest, for the Builder and Initializer
}

// Image is a built container image.
type Image struct{ Ref string }

// Handle is a started service: the address to route to.
type Handle struct{ Addr string }

// Fetcher checks the source out into destDir.
type Fetcher interface {
	Fetch(ctx context.Context, src Source, destDir string) error
}

// ManifestReader reads the project manifest from a checkout.
type ManifestReader interface {
	Read(checkoutDir string) (*Manifest, error)
}

// Builder builds and runs the service and its sidecars.
type Builder interface {
	Build(ctx context.Context, id string, checkoutDir string, m *Manifest) (Image, error)
	// Start starts the service and sidecars.
	Start(ctx context.Context, id string, img Image, m *Manifest, hostname string) (Handle, error)
	// Stop removes service and sidecar containers; idempotent.
	Stop(ctx context.Context, id string) error
}

// Router allocates hostnames and routes traffic.
type Router interface {
	Allocate(ctx context.Context, id string) (hostname string, err error)
	Register(ctx context.Context, hostname string, target Handle) error
	// Release frees the hostname and route; idempotent.
	Release(ctx context.Context, id string) error
}

// Initializer seeds test data.
type Initializer interface {
	Init(ctx context.Context, id string, m *Manifest, h Handle) error
}

// Inspector reports which deployments have containers or routes. It is
// implemented by the Build & Container Runner and the Router and is optional.
type Inspector interface {
	// ListDeploymentIDs returns the ids of deployments that have containers or routes.
	ListDeploymentIDs(ctx context.Context) ([]string, error)
}
