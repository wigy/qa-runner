package routing

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
)

// NewProxy returns a handler that forwards each request to the upstream of
// the deployment registered for its Host header. The lookup is done per
// request, so allocation and release take effect immediately.
func NewProxy(r *Registry) http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) {
			// ServeHTTP has already checked that the host resolves.
			a, _ := r.LookupHost(req.In.Host)
			req.SetURL(&url.URL{Scheme: "http", Host: a.Upstream})
			req.Out.Host = req.In.Host
			req.SetXForwarded()
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			log.Printf("proxy: %s %s: %v", req.Host, req.URL.Path, err)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		a, ok := r.LookupHost(req.Host)
		if !ok {
			http.Error(w, "no such deployment", http.StatusNotFound)
			return
		}
		if a.Upstream == "" {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "deployment is not ready yet", http.StatusServiceUnavailable)
			return
		}
		rp.ServeHTTP(w, req)
	})
}
