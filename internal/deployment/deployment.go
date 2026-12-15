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
	ID         string
	Repo       string
	GitHash    string
	State      State
	Hostname   string
	TTL        time.Duration
	ExpiresAt  time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
	Error      string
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
