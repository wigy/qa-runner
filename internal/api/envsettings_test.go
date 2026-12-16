package api

import (
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadEnvSettings(t *testing.T) {
	s, err := LoadEnvSettings(env(map[string]string{"QA_RUNNER_API_TOKENS": " a , ,b,,"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.APITokens(); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("tokens = %q", got)
	}
	if s.DefaultTTL() != 24*time.Hour || s.MaxTTL() != 72*time.Hour {
		t.Errorf("defaults = %v %v", s.DefaultTTL(), s.MaxTTL())
	}
	s, err = LoadEnvSettings(env(map[string]string{"QA_RUNNER_API_TOKENS": "a", "QA_RUNNER_DEFAULT_TTL": "1h", "QA_RUNNER_MAX_TTL": "2h"}))
	if err != nil || s.DefaultTTL() != time.Hour || s.MaxTTL() != 2*time.Hour {
		t.Errorf("custom: %v", err)
	}
}

func TestLoadEnvSettingsErrors(t *testing.T) {
	tests := map[string]map[string]string{
		"missing token":     {},
		"blank tokens":      {"QA_RUNNER_API_TOKENS": " , "},
		"max too large":     {"QA_RUNNER_API_TOKENS": "a", "QA_RUNNER_MAX_TTL": "73h"},
		"default above max": {"QA_RUNNER_API_TOKENS": "a", "QA_RUNNER_DEFAULT_TTL": "10h", "QA_RUNNER_MAX_TTL": "5h"},
		"bad duration":      {"QA_RUNNER_API_TOKENS": "a", "QA_RUNNER_DEFAULT_TTL": "x"},
	}
	for name, m := range tests {
		if _, err := LoadEnvSettings(env(m)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
