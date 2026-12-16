package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

const maxBodyBytes = 64 << 10

var hashRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

type createRequest struct {
	Repo        string  `json:"repo"`
	Credentials string  `json:"credentials"`
	Hash        string  `json:"hash"`
	TTL         *string `json:"ttl"`
}

type restartRequest struct {
	Credentials string  `json:"credentials"`
	TTL         *string `json:"ttl"`
}

type deploymentJSON struct {
	ID            string `json:"id"`
	Repo          string `json:"repo"`
	Hash          string `json:"hash"`
	Status        Status `json:"status"`
	URL           string `json:"url"`
	CreatedAt     string `json:"created_at"`
	ExpiresAt     string `json:"expires_at"`
	FailureReason string `json:"failure_reason"`
}

func toJSON(d Deployment) deploymentJSON {
	j := deploymentJSON{
		ID: d.ID, Repo: d.Repo, Hash: d.Hash, Status: d.Status, URL: d.URL,
		CreatedAt: d.CreatedAt.UTC().Format(time.RFC3339),
	}
	if d.ExpiresAt != nil {
		j.ExpiresAt = d.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if d.Status == StatusFailed {
		j.FailureReason = d.FailureReason
	}
	return j
}

func writeDeployment(w http.ResponseWriter, status int, d Deployment) {
	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusAccepted {
		w.Header().Set("Location", "/v1/deployments/"+d.ID)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(toJSON(d))
}

// decodeBody reads a size-capped JSON body, rejecting unknown fields.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		msg := "request body is not valid JSON or has unknown fields"
		if errors.As(err, &tooBig) {
			msg = "request body exceeds 64 KiB"
		}
		writeError(w, http.StatusBadRequest, CodeInvalidReq, msg)
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		writeError(w, http.StatusBadRequest, CodeInvalidReq, "request body must contain a single JSON object")
		return false
	}
	return true
}

func registerDeploymentRoutes(mux *http.ServeMux, s Settings, m Manager) {
	auth := func(h http.HandlerFunc) http.Handler { return requireAuth(s, h) }

	mux.Handle("POST /v1/deployments", auth(func(w http.ResponseWriter, r *http.Request) {
		var req createRequest
		if !decodeBody(w, r, &req) {
			return
		}
		if u, err := url.Parse(req.Repo); err != nil || u.Scheme != "https" || u.Host == "" {
			writeError(w, http.StatusBadRequest, CodeInvalidReq, "repo must be an https URL")
			return
		}
		if !hashRe.MatchString(req.Hash) {
			writeError(w, http.StatusBadRequest, CodeInvalidReq, "hash must be a full commit hash: 40 or 64 lowercase hex characters")
			return
		}
		ttl, terr := resolveTTL(s, req.TTL)
		if terr != nil {
			writeError(w, terr.Status, terr.Code, terr.Message)
			return
		}
		d, err := m.Launch(r.Context(), LaunchRequest{Repo: req.Repo, Credentials: req.Credentials, Hash: req.Hash, TTL: ttl})
		if err != nil {
			writeManagerError(w, err)
			return
		}
		writeDeployment(w, http.StatusAccepted, d)
	}))

	mux.Handle("GET /v1/deployments/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		d, err := m.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			writeManagerError(w, err)
			return
		}
		writeDeployment(w, http.StatusOK, d)
	}))

	mux.Handle("DELETE /v1/deployments/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		d, err := m.Stop(r.Context(), r.PathValue("id"))
		if err != nil {
			writeManagerError(w, err)
			return
		}
		writeDeployment(w, http.StatusOK, d)
	}))

	mux.Handle("POST /v1/deployments/{id}/restart", auth(func(w http.ResponseWriter, r *http.Request) {
		var req restartRequest
		if !decodeBody(w, r, &req) {
			return
		}
		if req.Credentials == "" {
			writeError(w, http.StatusBadRequest, CodeInvalidReq, "credentials are required")
			return
		}
		ttl, terr := resolveTTL(s, req.TTL)
		if terr != nil {
			writeError(w, terr.Status, terr.Code, terr.Message)
			return
		}
		d, err := m.Restart(r.Context(), r.PathValue("id"), req.Credentials, ttl)
		if err != nil {
			writeManagerError(w, err)
			return
		}
		writeDeployment(w, http.StatusAccepted, d)
	}))
}

func writeManagerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, CodeNotFound, "deployment not found")
	case errors.Is(err, ErrConflict):
		writeError(w, http.StatusConflict, CodeConflict, "deployment is still active; poll it instead")
	case errors.Is(err, ErrBusy):
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, CodeBusy, "the server runs as many deployments as it may; try again later")
	default:
		writeError(w, http.StatusInternalServerError, CodeInternal, "internal error")
	}
}
