package routing

import (
	"fmt"
	"sync"
	"testing"
)

func newTestRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := NewRegistry("qa.example.com")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestNewRegistryDomainNormalisation(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"*.QA.Example.com.", "qa.example.com", false},
		{".qa.example.com", "qa.example.com", false},
		{"qa.example.com", "qa.example.com", false},
		{"", "", true},
		{"*.", "", true},
		{"bad domain.com", "", true},
		{"a..b", "", true},
		{"-a.com", "", true},
		{"a_b.com", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			r, err := NewRegistry(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && r.domain != tt.want {
				t.Errorf("domain = %q, want %q", r.domain, tt.want)
			}
		})
	}
}

func TestAllocateCollision(t *testing.T) {
	r := newTestRegistry(t)
	want := []string{
		"abc123def456-myproj.qa.example.com",
		"abc123def456-myproj-2.qa.example.com",
		"abc123def456-myproj-3.qa.example.com",
	}
	for i, w := range want {
		a, err := r.Allocate(fmt.Sprintf("d%d", i+1), "MyProj", "ABC123DEF4567890")
		if err != nil {
			t.Fatal(err)
		}
		if a.Host != w {
			t.Errorf("d%d host = %q, want %q", i+1, a.Host, w)
		}
	}
}

func TestAllocateIdempotent(t *testing.T) {
	r := newTestRegistry(t)
	a1, _ := r.Allocate("d1", "p", "abc")
	a2, err := r.Allocate("d1", "p", "abc")
	if err != nil || a1 != a2 {
		t.Fatalf("got %+v, %v; want %+v", a2, err, a1)
	}
	if len(r.List()) != 1 {
		t.Errorf("List len = %d, want 1", len(r.List()))
	}
}

func TestAllocateInvalidInput(t *testing.T) {
	tests := []struct{ name, id, hash string }{
		{"empty id", "", "abc"},
		{"empty hash", "d1", ""},
		{"bad chars", "d1", "abc-123"},
		{"dot", "d1", "ab.c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newTestRegistry(t)
			if _, err := r.Allocate(tt.id, "p", tt.hash); err == nil {
				t.Error("expected error")
			}
		})
	}
}

func TestReleaseFreesLabel(t *testing.T) {
	r := newTestRegistry(t)
	a, _ := r.Allocate("d1", "p", "abc")
	r.Release("unknown") // must not panic
	r.Release("d1")
	if _, ok := r.LookupHost(a.Host); ok {
		t.Error("host still found after release")
	}
	if _, ok := r.Get("d1"); ok {
		t.Error("Get still finds released deployment")
	}
	b, _ := r.Allocate("d2", "p", "abc")
	if b.Host != a.Host {
		t.Errorf("host = %q, want reuse of %q", b.Host, a.Host)
	}
}

func TestSetUpstream(t *testing.T) {
	r := newTestRegistry(t)
	a, _ := r.Allocate("d1", "p", "abc")
	if err := r.SetUpstream("d1", "10.0.0.2:3000"); err != nil {
		t.Fatal(err)
	}
	got, _ := r.LookupHost(a.Host)
	if got.Upstream != "10.0.0.2:3000" {
		t.Errorf("upstream = %q", got.Upstream)
	}
	if g, _ := r.Get("d1"); g.Upstream != "10.0.0.2:3000" {
		t.Errorf("Get upstream = %q", g.Upstream)
	}
	if err := r.SetUpstream("nope", "x:1"); err == nil {
		t.Error("expected error for unknown deployment")
	}
}

func TestLookupHost(t *testing.T) {
	r := newTestRegistry(t)
	a, _ := r.Allocate("d1", "MyProj", "abc123")
	tests := []struct {
		host string
		ok   bool
	}{
		{"abc123-myproj.qa.example.com", true},
		{"abc123-myproj.qa.example.com:8080", true},
		{"ABC123-MyProj.QA.Example.com", true},
		{"abc123-myproj.qa.example.com.", true},
		{"abc123-other.qa.example.com", false},
		{"abc123-myproj.other.com", false},
		{"qa.example.com", false},
		{"x.abc123-myproj.qa.example.com", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got, ok := r.LookupHost(tt.host)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if ok && got != a {
				t.Errorf("got %+v, want %+v", got, a)
			}
		})
	}
}

func TestRestore(t *testing.T) {
	r := newTestRegistry(t)
	err := r.Restore([]Allocation{
		{DeploymentID: "d1", Subdomain: "abc-p", Upstream: "h:1"},
		{DeploymentID: "d2", Subdomain: "abc-p-2", Host: "abc-p-2.qa.example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := r.LookupHost("abc-p.qa.example.com")
	if !ok || got.DeploymentID != "d1" || got.Upstream != "h:1" {
		t.Errorf("lookup = %+v, %v", got, ok)
	}
	a, _ := r.Allocate("d3", "p", "abc")
	if a.Host != "abc-p-3.qa.example.com" {
		t.Errorf("host = %q, want -3 suffix", a.Host)
	}

	bad := [][]Allocation{
		{{DeploymentID: "", Subdomain: "a"}},
		{{DeploymentID: "x", Subdomain: "Bad_Label"}},
		{{DeploymentID: "x", Subdomain: "a"}, {DeploymentID: "x", Subdomain: "b"}},
		{{DeploymentID: "x", Subdomain: "a"}, {DeploymentID: "y", Subdomain: "a"}},
		{{DeploymentID: "x", Subdomain: "a", Host: "a.other.com"}},
	}
	for i, b := range bad {
		if err := r.Restore(b); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
	if _, ok := r.Get("d1"); !ok {
		t.Error("failed Restore must leave registry unchanged")
	}
}

func TestConcurrentAllocate(t *testing.T) {
	r := newTestRegistry(t)
	const n = 100
	hosts := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a, err := r.Allocate(fmt.Sprintf("d%d", i), "proj", "abc123def456")
			if err != nil {
				t.Error(err)
				return
			}
			hosts[i] = a.Host
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, h := range hosts {
		if seen[h] {
			t.Errorf("duplicate host %q", h)
		}
		seen[h] = true
	}
	if len(seen) != n {
		t.Errorf("unique hosts = %d, want %d", len(seen), n)
	}
}
