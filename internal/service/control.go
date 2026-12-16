package service

import (
	"context"
	"errors"
	"time"

	"github.com/wigy/qa-runner/internal/api"
	"github.com/wigy/qa-runner/internal/deployment"
	"github.com/wigy/qa-runner/internal/expiry"
)

// stopWait is how long a request waits for a teardown, which goes on after
// it; the API's write timeout is longer.
const stopWait = 20 * time.Second

// control implements the Control API's Manager with the Deployment Manager.
type control struct {
	m *deployment.Manager
	b *builder
}

func (c *control) view(d *deployment.Deployment) api.Deployment {
	exp := d.ExpiresAt
	out := api.Deployment{ID: d.ID, Repo: d.Repo, Hash: d.GitHash, Status: api.Status(d.State),
		ExpiresAt: &exp, CreatedAt: d.CreatedAt, FailureReason: d.Error}
	if d.IsActive() {
		out.URL = c.b.url(d.Hostname)
	}
	return out
}

func apiError(err error) error {
	switch {
	case errors.Is(err, deployment.ErrNotFound):
		return api.ErrNotFound
	case errors.Is(err, deployment.ErrQueueFull):
		return api.ErrBusy
	}
	return err
}

func (c *control) Launch(ctx context.Context, r api.LaunchRequest) (api.Deployment, error) {
	d, err := c.m.Launch(ctx, deployment.LaunchRequest{Repo: r.Repo, GitHash: r.Hash, TTL: r.TTL,
		Credentials: deployment.Credentials{Token: r.Credentials}})
	if err != nil {
		return api.Deployment{}, apiError(err)
	}
	return c.view(d), nil
}

// Get returns a deployment. One whose service has ended since it started is
// marked failed here: this is where Shipwerk finds out.
func (c *control) Get(ctx context.Context, id string) (api.Deployment, error) {
	d, err := c.m.Get(ctx, id)
	if err != nil {
		return api.Deployment{}, apiError(err)
	}
	if d.State == deployment.Running {
		if why, ended := c.b.exited(ctx, id); ended {
			return c.finish(ctx, id, func(ctx context.Context) error { return c.m.Fail(ctx, id, why) })
		}
	}
	return c.view(d), nil
}

func (c *control) Stop(ctx context.Context, id string) (api.Deployment, error) {
	return c.finish(ctx, id, func(ctx context.Context) error { return c.m.Stop(ctx, id) })
}

// finish runs a teardown that the end of the request doesn't interrupt, and
// returns the deployment as it is when the teardown is done or stopWait has
// passed (then it is stopping).
func (c *control) finish(ctx context.Context, id string, teardown func(context.Context) error) (api.Deployment, error) {
	done := make(chan error, 1)
	go func() { done <- teardown(context.WithoutCancel(ctx)) }()
	select {
	case err := <-done:
		if err != nil {
			return api.Deployment{}, apiError(err)
		}
	case <-time.After(stopWait):
	}
	d, err := c.m.Get(ctx, id)
	if err != nil {
		return api.Deployment{}, apiError(err)
	}
	return c.view(d), nil
}

func (c *control) Restart(ctx context.Context, id, credentials string, ttl time.Duration) (api.Deployment, error) {
	d, err := c.m.Get(ctx, id)
	if err != nil {
		return api.Deployment{}, apiError(err)
	}
	if d.IsActive() {
		return api.Deployment{}, api.ErrConflict
	}
	return c.Launch(ctx, api.LaunchRequest{Repo: d.Repo, Hash: d.GitHash, Credentials: credentials, TTL: max(ttl, 0)})
}

// active, expirer and known give the expiry cleanup the manager's records.

type active struct{ m *deployment.Manager }

func (a active) ListActive(ctx context.Context) ([]expiry.Deployment, error) {
	all, err := a.m.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []expiry.Deployment
	for _, d := range all {
		if d.IsActive() {
			out = append(out, expiry.Deployment{ID: d.ID, Status: string(d.State), ExpiresAt: d.ExpiresAt})
		}
	}
	return out, nil
}

type expirer struct{ m *deployment.Manager }

func (e expirer) Expire(ctx context.Context, id string) error { return e.m.Expire(ctx, id) }

type known struct{ m *deployment.Manager }

func (k known) IDs(ctx context.Context) (map[string]bool, error) {
	all, err := k.m.List(ctx)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, d := range all {
		ids[d.ID] = true
	}
	return ids, nil
}
