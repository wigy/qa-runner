package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakeSettings struct {
	tokens   []string
	def, max time.Duration
}

func (f fakeSettings) APITokens() []string       { return f.tokens }
func (f fakeSettings) DefaultTTL() time.Duration { return f.def }
func (f fakeSettings) MaxTTL() time.Duration     { return f.max }

func stdSettings() fakeSettings {
	return fakeSettings{tokens: []string{"tok1", "tok2"}, def: 24 * time.Hour, max: 72 * time.Hour}
}

func TestRequireAuth(t *testing.T) {
	called := false
	h := requireAuth(stdSettings(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	tests := []struct {
		name, header string
		want         int
	}{
		{"no header", "", 401},
		{"wrong scheme", "Basic tok1", 401},
		{"wrong token", "Bearer nope", 401},
		{"bearer only", "Bearer ", 401},
		{"first token", "Bearer tok1", 204},
		{"second token", "Bearer tok2", 204},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called = false
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			if called != (tt.want == 204) {
				t.Errorf("called = %v", called)
			}
			if tt.want == 401 {
				if rec.Header().Get("WWW-Authenticate") != "Bearer" {
					t.Errorf("missing WWW-Authenticate")
				}
				want := `{"error":{"code":"unauthorized","message":"missing or invalid bearer token"}}` + "\n"
				if rec.Body.String() != want {
					t.Errorf("body = %q", rec.Body.String())
				}
			}
		})
	}
}

func TestHealthzNeedsNoToken(t *testing.T) {
	h := NewServer(Deps{Settings: stdSettings()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}
