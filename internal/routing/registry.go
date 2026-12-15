package routing

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Allocation is the routing data of one deployment.
type Allocation struct {
	DeploymentID string
	Subdomain    string // label only, e.g. "abc123def456-myproj"
	Host         string // Subdomain + "." + domain
	Upstream     string // "host:port", internal address of the service
}

// Registry maps deployments to subdomains and upstream addresses.
type Registry struct {
	mu     sync.RWMutex
	domain string
	byID   map[string]Allocation
	byHost map[string]string // host -> deployment ID
}

// NewRegistry creates a registry for the wildcard domain. The domain is
// lowercased and a leading "*." or "." and a trailing "." are stripped.
func NewRegistry(domain string) (*Registry, error) {
	d := strings.ToLower(strings.TrimSpace(domain))
	d = strings.TrimPrefix(d, "*.")
	d = strings.TrimPrefix(d, ".")
	d = strings.TrimSuffix(d, ".")
	if d == "" {
		return nil, errors.New("routing: empty domain")
	}
	if !validHostname(d) {
		return nil, fmt.Errorf("routing: invalid domain %q", domain)
	}
	return &Registry{
		domain: d,
		byID:   map[string]Allocation{},
		byHost: map[string]string{},
	}, nil
}

func validHostname(h string) bool {
	if len(h) > 253 {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if !validLabel(l) {
			return false
		}
	}
	return true
}

func validLabel(l string) bool {
	if l == "" || len(l) > maxLabelLen || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// Allocate reserves a subdomain for the deployment. Allocating an ID that
// already has an allocation returns the existing one.
func (r *Registry) Allocate(deploymentID, project, gitHash string) (Allocation, error) {
	if deploymentID == "" {
		return Allocation{}, errors.New("routing: empty deployment ID")
	}
	if gitHash == "" {
		return Allocation{}, errors.New("routing: empty git hash")
	}
	for i := 0; i < len(gitHash); i++ {
		c := gitHash[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return Allocation{}, fmt.Errorf("routing: invalid git hash %q", gitHash)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.byID[deploymentID]; ok {
		return a, nil
	}
	for n := 1; ; n++ {
		label := Label(project, gitHash, n)
		host := label + "." + r.domain
		if _, taken := r.byHost[host]; taken {
			continue
		}
		a := Allocation{DeploymentID: deploymentID, Subdomain: label, Host: host}
		r.byID[deploymentID] = a
		r.byHost[host] = deploymentID
		return a, nil
	}
}

// SetUpstream records the internal address of an allocated deployment.
func (r *Registry) SetUpstream(deploymentID, upstream string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.byID[deploymentID]
	if !ok {
		return fmt.Errorf("routing: unknown deployment %q", deploymentID)
	}
	a.Upstream = upstream
	r.byID[deploymentID] = a
	return nil
}

// Release removes the deployment's allocation. Unknown IDs are ignored.
func (r *Registry) Release(deploymentID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.byID[deploymentID]; ok {
		delete(r.byHost, a.Host)
		delete(r.byID, deploymentID)
	}
}

// LookupHost finds the allocation for a Host header value. A port is
// stripped, case is ignored and a trailing dot is trimmed.
func (r *Registry) LookupHost(host string) (Allocation, bool) {
	host = strings.ToLower(host)
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
		host = host[:i]
	}
	host = strings.TrimSuffix(host, ".")
	if !strings.HasSuffix(host, "."+r.domain) {
		return Allocation{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	id, ok := r.byHost[host]
	if !ok {
		return Allocation{}, false
	}
	return r.byID[id], true
}

// Get returns the allocation of a deployment.
func (r *Registry) Get(deploymentID string) (Allocation, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.byID[deploymentID]
	return a, ok
}

// Restore replaces the registry contents with allocs (rebuild after a
// restart). On error the registry is left unchanged.
func (r *Registry) Restore(allocs []Allocation) error {
	byID := make(map[string]Allocation, len(allocs))
	byHost := make(map[string]string, len(allocs))
	for _, a := range allocs {
		if a.DeploymentID == "" {
			return errors.New("routing: restore: empty deployment ID")
		}
		if !validLabel(a.Subdomain) {
			return fmt.Errorf("routing: restore: invalid subdomain %q", a.Subdomain)
		}
		host := a.Subdomain + "." + r.domain
		if a.Host != "" && a.Host != host {
			return fmt.Errorf("routing: restore: host %q does not match subdomain %q", a.Host, a.Subdomain)
		}
		a.Host = host
		if _, dup := byID[a.DeploymentID]; dup {
			return fmt.Errorf("routing: restore: duplicate deployment %q", a.DeploymentID)
		}
		if _, dup := byHost[host]; dup {
			return fmt.Errorf("routing: restore: duplicate host %q", host)
		}
		byID[a.DeploymentID] = a
		byHost[host] = a.DeploymentID
	}
	r.mu.Lock()
	r.byID, r.byHost = byID, byHost
	r.mu.Unlock()
	return nil
}

// List returns all allocations sorted by host.
func (r *Registry) List() []Allocation {
	r.mu.RLock()
	out := make([]Allocation, 0, len(r.byID))
	for _, a := range r.byID {
		out = append(out, a)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}
