package api

import (
	"testing"
	"time"
)

func strp(s string) *string { return &s }

func TestResolveTTL(t *testing.T) {
	s := stdSettings()
	d, err := resolveTTL(s, nil)
	if err != nil || d != 24*time.Hour {
		t.Fatalf("absent: %v %v", d, err)
	}
	for in, want := range map[string]time.Duration{"24h": 24 * time.Hour, "72h": 72 * time.Hour, "30m": 30 * time.Minute} {
		d, err := resolveTTL(s, strp(in))
		if err != nil || d != want {
			t.Errorf("%s: %v %v", in, d, err)
		}
	}
	for _, in := range []string{"72h1s", "100h"} {
		_, err := resolveTTL(s, strp(in))
		if err == nil || err.Code != "ttl_too_large" || err.Status != 400 {
			t.Errorf("%s: %v", in, err)
		}
	}
	_, err = resolveTTL(s, strp("96h"))
	if err.Message != "ttl 96h0m0s exceeds maximum of 72h0m0s" {
		t.Errorf("message = %q", err.Message)
	}
	for _, in := range []string{"abc", "-1h", "0", ""} {
		_, err := resolveTTL(s, strp(in))
		if err == nil || err.Code != "invalid_request" || err.Status != 400 {
			t.Errorf("%q: %v", in, err)
		}
	}
}
