package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

const goodHash = "abcdef1234567890abcdef1234567890abcdef12"

func newTestAPI() (http.Handler, *MemManager) {
	s := stdSettings()
	m := NewMemManager(s, func() time.Time { return testNow })
	return NewServer(Deps{Settings: s, Manager: m}), m
}

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func createBody(extra string) string {
	return `{"repo":"https://example.com/a.git","credentials":"s3cret","hash":"` + goodHash + `"` + extra + `}`
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("bad json %q: %v", rec.Body.String(), err)
	}
	return m
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	e, _ := decode(t, rec)["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestCreateAccepted(t *testing.T) {
	h, _ := newTestAPI()
	rec := do(h, "POST", "/v1/deployments", createBody(""))
	if rec.Code != 202 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	b := decode(t, rec)
	id, _ := b["id"].(string)
	if id == "" || rec.Header().Get("Location") != "/v1/deployments/"+id {
		t.Errorf("id/location: %q %q", id, rec.Header().Get("Location"))
	}
	if b["status"] != "queued" {
		t.Errorf("status = %v", b["status"])
	}
	if want := testNow.Add(24 * time.Hour).Format(time.RFC3339); b["expires_at"] != want {
		t.Errorf("expires_at = %v, want %s", b["expires_at"], want)
	}
}

func TestCreateCustomTTL(t *testing.T) {
	h, _ := newTestAPI()
	rec := do(h, "POST", "/v1/deployments", createBody(`,"ttl":"48h"`))
	if rec.Code != 202 {
		t.Fatalf("status = %d", rec.Code)
	}
	if want := testNow.Add(48 * time.Hour).Format(time.RFC3339); decode(t, rec)["expires_at"] != want {
		t.Errorf("expires_at = %v, want %s", decode(t, rec)["expires_at"], want)
	}
}

func TestCreateTTLTooLarge(t *testing.T) {
	h, _ := newTestAPI()
	rec := do(h, "POST", "/v1/deployments", createBody(`,"ttl":"73h"`))
	if rec.Code != 400 || errCode(t, rec) != "ttl_too_large" {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

func TestCreateValidation(t *testing.T) {
	h, _ := newTestAPI()
	tests := map[string]string{
		"bad json":     `{`,
		"unknown":      `{"repo":"https://x.com/a","hash":"` + goodHash + `","bogus":1}`,
		"missing repo": `{"hash":"` + goodHash + `"}`,
		"missing hash": `{"repo":"https://x.com/a"}`,
		"bad hash":     `{"repo":"https://x.com/a","hash":"XYZ"}`,
		"short hash":   `{"repo":"https://x.com/a","hash":"abcdef1"}`,
		"plain http":   `{"repo":"http://x.com/a","hash":"` + goodHash + `"}`,
		"non-http":     `{"repo":"git@github.com:a/b.git","hash":"` + goodHash + `"}`,
		"ftp":          `{"repo":"ftp://x.com/a","hash":"` + goodHash + `"}`,
		"oversize":     `{"repo":"https://x.com/a","hash":"` + goodHash + `","credentials":"` + strings.Repeat("a", 70000) + `"}`,
		"trailing":     createBody("") + `{}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			rec := do(h, "POST", "/v1/deployments", body)
			if rec.Code != 400 || errCode(t, rec) != "invalid_request" {
				t.Errorf("got %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestCreateDoesNotEchoCredentials(t *testing.T) {
	h, _ := newTestAPI()
	rec := do(h, "POST", "/v1/deployments", createBody(""))
	if strings.Contains(rec.Body.String(), "s3cret") || strings.Contains(rec.Body.String(), "credentials") {
		t.Errorf("body leaks credentials: %s", rec.Body)
	}
}

func TestSameRepoHashCreatesNewDeployment(t *testing.T) {
	h, _ := newTestAPI()
	a := decode(t, do(h, "POST", "/v1/deployments", createBody("")))["id"]
	b := decode(t, do(h, "POST", "/v1/deployments", createBody("")))["id"]
	if a == b {
		t.Errorf("same id %v", a)
	}
}

func TestGetStatus(t *testing.T) {
	h, m := newTestAPI()
	id := decode(t, do(h, "POST", "/v1/deployments", createBody("")))["id"].(string)
	_ = m.SetStatus(id, StatusRunning)
	rec := do(h, "GET", "/v1/deployments/"+id, "")
	if rec.Code != 200 || decode(t, rec)["status"] != "running" {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
	rec = do(h, "GET", "/v1/deployments/nope", "")
	if rec.Code != 404 || errCode(t, rec) != "not_found" {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

func TestDeleteIdempotent(t *testing.T) {
	h, _ := newTestAPI()
	id := decode(t, do(h, "POST", "/v1/deployments", createBody("")))["id"].(string)
	for i := 0; i < 2; i++ {
		rec := do(h, "DELETE", "/v1/deployments/"+id, "")
		if rec.Code != 200 || decode(t, rec)["status"] != "stopped" {
			t.Errorf("delete %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := do(h, "DELETE", "/v1/deployments/nope", ""); rec.Code != 404 {
		t.Errorf("unknown: %d", rec.Code)
	}
}

func TestRestartAfterExpired(t *testing.T) {
	h, m := newTestAPI()
	id := decode(t, do(h, "POST", "/v1/deployments", createBody("")))["id"].(string)
	_ = m.SetStatus(id, StatusExpired)
	rec := do(h, "POST", "/v1/deployments/"+id+"/restart", `{"credentials":"c","ttl":"2h"}`)
	if rec.Code != 202 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	b := decode(t, rec)
	if b["id"] == id || b["hash"] != goodHash || b["status"] != "queued" {
		t.Errorf("body = %s", rec.Body)
	}
	if rec.Header().Get("Location") != "/v1/deployments/"+b["id"].(string) {
		t.Errorf("location = %q", rec.Header().Get("Location"))
	}
}

func TestRestartWhileRunning(t *testing.T) {
	h, m := newTestAPI()
	id := decode(t, do(h, "POST", "/v1/deployments", createBody("")))["id"].(string)
	for _, s := range []Status{StatusQueued, StatusBuilding, StatusStarting, StatusInitializingData, StatusRunning} {
		_ = m.SetStatus(id, s)
		rec := do(h, "POST", "/v1/deployments/"+id+"/restart", `{"credentials":"c"}`)
		if rec.Code != 409 || errCode(t, rec) != "conflict" {
			t.Errorf("%s: %d %s", s, rec.Code, rec.Body)
		}
	}
}

func TestRestartValidation(t *testing.T) {
	h, m := newTestAPI()
	id := decode(t, do(h, "POST", "/v1/deployments", createBody("")))["id"].(string)
	_ = m.SetStatus(id, StatusStopped)
	if rec := do(h, "POST", "/v1/deployments/"+id+"/restart", `{}`); rec.Code != 400 {
		t.Errorf("no credentials: %d", rec.Code)
	}
	if rec := do(h, "POST", "/v1/deployments/"+id+"/restart", `{"credentials":"c","ttl":"73h"}`); rec.Code != 400 {
		t.Errorf("big ttl: %d", rec.Code)
	}
	if rec := do(h, "POST", "/v1/deployments/nope/restart", `{"credentials":"c"}`); rec.Code != 404 {
		t.Errorf("unknown: %d", rec.Code)
	}
}

func TestRoutesRequireAuth(t *testing.T) {
	h, _ := newTestAPI()
	for _, rt := range [][2]string{
		{"POST", "/v1/deployments"}, {"GET", "/v1/deployments/x"},
		{"DELETE", "/v1/deployments/x"}, {"POST", "/v1/deployments/x/restart"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(rt[0], rt[1], strings.NewReader("{}")))
		if rec.Code != 401 {
			t.Errorf("%s %s = %d", rt[0], rt[1], rec.Code)
		}
	}
}
