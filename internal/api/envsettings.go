package api

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// AbsoluteMaxTTL is the hard upper bound for the configurable max ttl.
const AbsoluteMaxTTL = 72 * time.Hour

// EnvSettings is a Settings read from environment variables. It is a
// temporary stand-in until Server Configuration provides Settings.
type EnvSettings struct {
	tokens     []string
	defaultTTL time.Duration
	maxTTL     time.Duration
}

// LoadEnvSettings reads QA_RUNNER_API_TOKENS, QA_RUNNER_DEFAULT_TTL and
// QA_RUNNER_MAX_TTL using getenv.
func LoadEnvSettings(getenv func(string) string) (*EnvSettings, error) {
	s := &EnvSettings{defaultTTL: 24 * time.Hour, maxTTL: AbsoluteMaxTTL}
	for _, t := range strings.Split(getenv("QA_RUNNER_API_TOKENS"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			s.tokens = append(s.tokens, t)
		}
	}
	if len(s.tokens) == 0 {
		return nil, errors.New("QA_RUNNER_API_TOKENS must contain at least one API token")
	}
	var err error
	if v := strings.TrimSpace(getenv("QA_RUNNER_DEFAULT_TTL")); v != "" {
		if s.defaultTTL, err = time.ParseDuration(v); err != nil {
			return nil, fmt.Errorf("QA_RUNNER_DEFAULT_TTL: %w", err)
		}
	}
	if v := strings.TrimSpace(getenv("QA_RUNNER_MAX_TTL")); v != "" {
		if s.maxTTL, err = time.ParseDuration(v); err != nil {
			return nil, fmt.Errorf("QA_RUNNER_MAX_TTL: %w", err)
		}
	}
	if s.defaultTTL <= 0 || s.maxTTL <= 0 {
		return nil, errors.New("default and max ttl must be positive")
	}
	if s.maxTTL > AbsoluteMaxTTL {
		return nil, fmt.Errorf("QA_RUNNER_MAX_TTL %s exceeds the limit of %s", s.maxTTL, AbsoluteMaxTTL)
	}
	if s.defaultTTL > s.maxTTL {
		return nil, fmt.Errorf("QA_RUNNER_DEFAULT_TTL %s exceeds QA_RUNNER_MAX_TTL %s", s.defaultTTL, s.maxTTL)
	}
	return s, nil
}

func (s *EnvSettings) APITokens() []string       { return s.tokens }
func (s *EnvSettings) DefaultTTL() time.Duration { return s.defaultTTL }
func (s *EnvSettings) MaxTTL() time.Duration     { return s.maxTTL }
