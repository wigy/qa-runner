package routing

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fakeUpstream(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func register(t *testing.T, r *Registry, id, project, hash, upstream string) Allocation {
	t.Helper()
	a, err := r.Allocate(id, project, hash)
	if err != nil {
		t.Fatal(err)
	}
	if upstream != "" {
		if err := r.SetUpstream(id, upstream); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func do(h http.Handler, host string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "http://"+host+"/x", nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func addr(s *httptest.Server) string { return strings.TrimPrefix(s.URL, "http://") }

func TestProxyRoutesByHost(t *testing.T) {
	r := newTestRegistry(t)
	u1 := fakeUpstream(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("one")) })
	u2 := fakeUpstream(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("two")) })
	a1 := register(t, r, "d1", "proja", "abc123def456", addr(u1))
	a2 := register(t, r, "d2", "projb", "abc123def456", addr(u2))
	p := NewProxy(r)
	if got := do(p, a1.Host).Body.String(); got != "one" {
		t.Errorf("host1 body = %q", got)
	}
	if got := do(p, a2.Host).Body.String(); got != "two" {
		t.Errorf("host2 body = %q", got)
	}
}

func TestProxyPreservesHost(t *testing.T) {
	r := newTestRegistry(t)
	var host, xfh string
	u := fakeUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		host, xfh = req.Host, req.Header.Get("X-Forwarded-Host")
	})
	a := register(t, r, "d1", "myproj", "abc123def456", addr(u))
	if rec := do(NewProxy(r), a.Host); rec.Code != 200 {
		t.Fatalf("code = %d", rec.Code)
	}
	if host != a.Host || xfh != a.Host {
		t.Errorf("Host = %q, X-Forwarded-Host = %q, want %q", host, xfh, a.Host)
	}
}

func TestProxyUnknownHost(t *testing.T) {
	r := newTestRegistry(t)
	register(t, r, "d1", "myproj", "abc123def456", "127.0.0.1:1")
	p := NewProxy(r)
	for _, h := range []string{"nope.qa.example.com", "abc123def456-myproj.other.com", "qa.example.com"} {
		rec := do(p, h)
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such deployment") {
			t.Errorf("%s: code %d body %q", h, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyNoUpstreamYet(t *testing.T) {
	r := newTestRegistry(t)
	a := register(t, r, "d1", "myproj", "abc123def456", "")
	rec := do(NewProxy(r), a.Host)
	if rec.Code != 503 || rec.Header().Get("Retry-After") != "5" {
		t.Errorf("code %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestProxyUpstreamDown(t *testing.T) {
	r := newTestRegistry(t)
	u := httptest.NewServer(http.NotFoundHandler())
	a := register(t, r, "d1", "myproj", "abc123def456", addr(u))
	u.Close()
	if rec := do(NewProxy(r), a.Host); rec.Code != 502 {
		t.Errorf("code = %d", rec.Code)
	}
}

func TestProxyAfterRelease(t *testing.T) {
	r := newTestRegistry(t)
	u := fakeUpstream(t, func(w http.ResponseWriter, _ *http.Request) {})
	a := register(t, r, "d1", "myproj", "abc123def456", addr(u))
	p := NewProxy(r)
	if rec := do(p, a.Host); rec.Code != 200 {
		t.Fatalf("before release: %d", rec.Code)
	}
	r.Release("d1")
	if rec := do(p, a.Host); rec.Code != 404 {
		t.Errorf("after release: %d", rec.Code)
	}
}

func TestProxyHostWithPort(t *testing.T) {
	r := newTestRegistry(t)
	u := fakeUpstream(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	a := register(t, r, "d1", "myproj", "abc123def456", addr(u))
	rec := do(NewProxy(r), a.Host+":8443")
	if rec.Code != 200 || rec.Body.String() != "ok" {
		t.Errorf("code %d body %q", rec.Code, rec.Body.String())
	}
}
