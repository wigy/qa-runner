package deployment

import (
	"errors"
	"regexp"
	"testing"
	"time"
)

func TestComputeExpiry(t *testing.T) {
	created := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	def, max := 24*time.Hour, 72*time.Hour
	tests := []struct {
		name      string
		requested time.Duration
		wantTTL   time.Duration
		wantErr   error
	}{
		{"default", 0, def, nil},
		{"custom", time.Hour, time.Hour, nil},
		{"exact max", max, max, nil},
		{"above max", max + time.Second, 0, ErrTTLTooLarge},
		{"negative", -time.Second, 0, ErrInvalidTTL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ttl, exp, err := ComputeExpiry(created, tc.requested, def, max)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if ttl != tc.wantTTL || !exp.Equal(created.Add(tc.wantTTL)) {
				t.Errorf("ttl=%v exp=%v", ttl, exp)
			}
		})
	}
}

func TestNewIDFormat(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewID()
		if !re.MatchString(id) {
			t.Fatalf("bad id %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}
