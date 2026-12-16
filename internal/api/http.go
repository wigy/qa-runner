package api

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Error codes used in the error format.
const (
	CodeUnauthorized = "unauthorized"
	CodeInvalidReq   = "invalid_request"
	CodeTTLTooLarge  = "ttl_too_large"
	CodeNotFound     = "not_found"
	CodeConflict     = "conflict"
	CodeBusy         = "busy"
	CodeInternal     = "internal"
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeError writes the standard JSON error response.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{Error: errorDetail{Code: code, Message: msg}})
}

// requireAuth rejects requests lacking a valid Shipwerk bearer token.
func requireAuth(settings Settings, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		h := r.Header.Get("Authorization")
		if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
			got := []byte(strings.TrimSpace(h[len(prefix):]))
			ok := false
			for _, t := range settings.APITokens() {
				// Compare against every token, without early exit.
				if subtle.ConstantTimeCompare(got, []byte(t)) == 1 {
					ok = true
				}
			}
			if ok {
				next.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "missing or invalid bearer token")
	})
}

// ttlError is a validation failure of the ttl field.
type ttlError struct {
	Status  int
	Code    string
	Message string
}

func (e *ttlError) Error() string { return e.Message }

// resolveTTL turns the optional ttl request field into a duration.
func resolveTTL(settings Settings, raw *string) (time.Duration, *ttlError) {
	if raw == nil {
		return settings.DefaultTTL(), nil
	}
	d, err := time.ParseDuration(*raw)
	if err != nil {
		return 0, &ttlError{http.StatusBadRequest, CodeInvalidReq, fmt.Sprintf("invalid ttl %q: use a duration such as \"48h\"", *raw)}
	}
	if d <= 0 {
		return 0, &ttlError{http.StatusBadRequest, CodeInvalidReq, "ttl must be positive"}
	}
	if max := settings.MaxTTL(); d > max {
		return 0, &ttlError{http.StatusBadRequest, CodeTTLTooLarge, fmt.Sprintf("ttl %s exceeds maximum of %s", d, max)}
	}
	return d, nil
}
