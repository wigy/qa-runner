package routing

import (
	"strconv"
	"strings"
	"testing"
)

func TestLabel(t *testing.T) {
	long := strings.Repeat("a", 100)
	tests := []struct {
		name, project, hash string
		n                   int
		want                string
	}{
		{"basic", "MyProj", "ABC123DEF4567890", 1, "abc123def456-myproj"},
		{"n zero no suffix", "myproj", "abc123def456", 0, "abc123def456-myproj"},
		{"suffix", "myproj", "abc123def456", 2, "abc123def456-myproj-2"},
		{"slug runs", "  My__Cool.Project!! ", "abc123def456", 1, "abc123def456-my-cool-project"},
		{"empty project", "", "abc123def456", 1, "abc123def456-app"},
		{"symbols only", "!!!", "abc123def456", 1, "abc123def456-app"},
		{"short hash", "p", "ABC", 1, "abc-p"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Label(tt.project, tt.hash, tt.n); got != tt.want {
				t.Errorf("Label = %q, want %q", got, tt.want)
			}
		})
	}

	for _, n := range []int{1, 2, 10, 12345} {
		for _, p := range []string{long, long[:49] + "-" + long, strings.Repeat("ab-", 40)} {
			got := Label(p, "abc123def4567890", n)
			if len(got) > 63 {
				t.Errorf("Label(n=%d) len = %d > 63: %q", n, len(got), got)
			}
			if !validLabel(got) {
				t.Errorf("Label(n=%d) = %q is not a valid DNS label", n, got)
			}
			if n >= 2 && !strings.HasSuffix(got, "-"+strconv.Itoa(n)) {
				t.Errorf("Label(n=%d) = %q lost its suffix", n, got)
			}
		}
	}
}
