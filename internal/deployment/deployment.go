package deployment

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"
)

var (
	// ErrTTLTooLarge is returned when the requested TTL exceeds the maximum.
	ErrTTLTooLarge = errors.New("ttl exceeds maximum")
	// ErrInvalidTTL is returned for a negative TTL.
	ErrInvalidTTL = errors.New("invalid ttl")
)

// Deployment is the record of one test deployment. Credentials are
// deliberately not part of it.
type Deployment struct {
	ID         string        `json:"id"`
	Repo       string        `json:"repo"`
	GitHash    string        `json:"git_hash"`
	State      State         `json:"state"`
	Hostname   string        `json:"hostname,omitempty"`
	Addr       string        `json:"addr,omitempty"` // service address, used to rebuild the route after a restart
	TTL        time.Duration `json:"ttl"`
	ExpiresAt  time.Time     `json:"expires_at"`
	CreatedAt  time.Time     `json:"created_at"`
	UpdatedAt  time.Time     `json:"updated_at"`
	StartedAt  *time.Time    `json:"started_at,omitempty"`
	FinishedAt *time.Time    `json:"finished_at,omitempty"`
	Error      string        `json:"error,omitempty"`
}

// clone returns a deep copy.
func (d *Deployment) clone() *Deployment {
	c := *d
	if d.StartedAt != nil {
		t := *d.StartedAt
		c.StartedAt = &t
	}
	if d.FinishedAt != nil {
		t := *d.FinishedAt
		c.FinishedAt = &t
	}
	return &c
}

// NewID returns a 12 character lowercase hex id, safe as a DNS label.
func NewID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ComputeExpiry resolves the TTL (0 means def) and the expiry time.
func ComputeExpiry(created time.Time, requested, def, max time.Duration) (time.Duration, time.Time, error) {
	if requested < 0 {
		return 0, time.Time{}, ErrInvalidTTL
	}
	ttl := requested
	if ttl == 0 {
		ttl = def
	}
	if ttl > max {
		return 0, time.Time{}, ErrTTLTooLarge
	}
	return ttl, created.Add(ttl), nil
}
