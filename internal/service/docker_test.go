package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/qa-runner/internal/config"
	"github.com/wigy/qa-runner/internal/runner"
)

const (
	apiToken  = "0123456789abcdef"
	repoToken = "repository-token"
)

// The sample project uses everything a manifest offers.
var sample = map[string]string{
	"Dockerfile": `FROM busybox:1.36
ARG GREETING
RUN mkdir /www && echo "$GREETING" > /www/index.html
CMD ["sh", "-c", "env > /www/env.txt; exec httpd -f -p 8080 -h /www"]
`,
	"qa-runner.yml": `version: 1
service:
  build:
    args: {GREETING: "hello from the build"}
  port: 8080
  env: {COLOUR: green}
  ready: {path: /index.html}
  processes:
    - name: worker
      command: ["sh", "-c", "echo it works > /www/worker.txt; exec sleep 3600"]
  dependencies:
    sidecars: [{name: db, type: postgres, version: "16"}]
  seed:
    command: 'nc -z "$QA_SIDECAR_DB_HOST" "$QA_SIDECAR_DB_PORT" && echo "seeded $QA_PROJECT" > /www/seed.txt'
`,
}

// gitServer serves a repository with one commit per set of files over
// https, to those who have the token.
func gitServer(t *testing.T, commits ...map[string]string) (url string, hashes []string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "Sample App.git")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "--quiet")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	for _, files := range commits {
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "-A")
		git("commit", "--quiet", "-m", "c")
		hashes = append(hashes, git("rev-parse", "HEAD"))
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"}}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pw, _ := r.BasicAuth(); pw != repoToken {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("GIT_SSL_NO_VERIFY", "true")
	return ts.URL + "/Sample%20App.git", hashes
}

type client struct {
	t *testing.T
	s *Service
}

type reply struct {
	ID, Status, URL string
	Reason          string `json:"failure_reason"`
}

func (c client) call(method, path, body string, want int) reply {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+apiToken)
	rec := httptest.NewRecorder()
	c.s.API.ServeHTTP(rec, req)
	if rec.Code != want {
		c.t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	var r reply
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		c.t.Fatal(err)
	}
	return r
}

func (c client) launch(url, hash, token, ttl string) reply {
	c.t.Helper()
	return c.call("POST", "/v1/deployments", fmt.Sprintf(`{"repo":%q,"hash":%q,"credentials":%q,"ttl":%q}`, url, hash, token, ttl), http.StatusAccepted)
}

// wait polls as Shipwerk does until the deployment has a status.
func (c client) wait(id, status string) reply {
	c.t.Helper()
	deadline := time.Now().Add(4 * time.Minute)
	for {
		r := c.call("GET", "/v1/deployments/"+id, "", http.StatusOK)
		if r.Status == status {
			return r
		}
		if r.Status == "failed" || r.Status == "stopped" || time.Now().After(deadline) {
			c.t.Fatalf("waiting for %s: %+v", status, r)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// page requests a path of a deployment through the proxy.
func (c client) page(url, path string) (int, string) {
	req := httptest.NewRequest("GET", url+path, nil)
	rec := httptest.NewRecorder()
	c.s.Proxy.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(b)
}

func resources(t *testing.T, id string) string {
	t.Helper()
	var all string
	for _, args := range [][]string{{"ps", "-aq"}, {"network", "ls", "-q"}, {"volume", "ls", "-q"}, {"images", "-q"}} {
		out, err := exec.Command("docker", append(args, "--filter", "label="+runner.LabelDeployment+"="+id)...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %s", args, out)
		}
		all += string(out)
	}
	return strings.TrimSpace(all)
}

// TestDeployments drives the whole service with the real git and docker:
// only the Control API and the proxy, as Shipwerk and testers use it.
func TestDeployments(t *testing.T) {
	if os.Getenv("QA_RUNNER_DOCKER_TESTS") == "" {
		t.Skip("set QA_RUNNER_DOCKER_TESTS=1 to run deployments with docker")
	}
	ctx := context.Background()
	url, hashes := gitServer(t, sample,
		map[string]string{"qa-runner.yml": "version: 1\nservice:\n  port: 8080\n  seed: {command: 'echo no such table; exit 3'}\n"},
		map[string]string{"qa-runner.yml": "version: 1\nservice: {}\n"})
	cfg := config.Default()
	cfg.Workdir, cfg.StateDir = filepath.Join(t.TempDir(), "ws"), t.TempDir()
	cfg.Domain, cfg.ProxyListen = "qa.example.com", ":8081"
	cfg.Credentials = []config.Credential{{Name: "shipwerk", Token: apiToken}}
	cfg.Limits = config.Limits{MaxDeployments: 2, MemoryMBPerDeployment: 256, CPUsPerDeployment: 1}
	open := func() client {
		t.Helper()
		s, err := New(&cfg, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		return client{t, s}
	}
	c := open()
	var ids []string
	t.Cleanup(func() {
		for _, id := range ids {
			_ = c.s.manager.Stop(ctx, id)
		}
	})
	launch := func(hash, token, ttl string) reply {
		t.Helper()
		r := c.launch(url, hash, token, ttl)
		ids = append(ids, r.ID)
		return r
	}

	d := launch(hashes[0], repoToken, "1h")
	if d.Status != "queued" {
		t.Errorf("launched as %s", d.Status)
	}
	d = c.wait(d.ID, "running")
	if want := "http://" + hashes[0][:12] + "-sample-app.qa.example.com:8081"; d.URL != want {
		t.Errorf("url %s, want %s", d.URL, want)
	}
	for path, want := range map[string]string{"/": "hello from the build", "/worker.txt": "it works", "/seed.txt": "seeded Sample App"} {
		if code, body := c.page(d.URL, path); code != 200 || strings.TrimSpace(body) != want {
			t.Errorf("%s: %d %q, want %q", path, code, body, want)
		}
	}
	_, env := c.page(d.URL, "/env.txt")
	for _, want := range []string{"COLOUR=green", "QA_PUBLIC_URL=" + d.URL, "QA_DEPLOYMENT_ID=" + d.ID, "QA_GIT_HASH=" + hashes[0],
		"QA_PROJECT=Sample App", "DATABASE_URL=postgres://", "QA_SIDECAR_DB_URL=postgres://"} {
		if !strings.Contains(env, want) {
			t.Errorf("environment without %s:\n%s", want, env)
		}
	}
	// Credentials leave nothing behind.
	if out, _ := exec.Command("grep", "-rl", repoToken, cfg.Workdir, cfg.StateDir).Output(); len(out) > 0 {
		t.Errorf("the token is stored in %s", out)
	}

	// After a restart of QA Runner the deployment is still served.
	c.s.Shutdown(ctx)
	c = open()
	if code, _ := c.page(d.URL, "/"); code != 200 {
		t.Errorf("after a restart: %d", code)
	}

	// Why a launch failed is told, and nothing is left of it.
	for _, f := range []struct{ hash, token, want string }{
		{hashes[0], "wrong", "authentication failed"},
		{hashes[1], repoToken, "no such table"},
		{hashes[2], repoToken, "service.port"},
	} {
		r := launch(f.hash, f.token, "1h")
		if r = c.wait(r.ID, "failed"); !strings.Contains(r.Reason, f.want) || strings.Contains(r.Reason, repoToken) {
			t.Errorf("failure %q, want %q", r.Reason, f.want)
		}
		if left := resources(t, r.ID); left != "" {
			t.Errorf("a failed launch left %s", left)
		}
	}

	// Stopping removes everything; the same commit can be launched again.
	if r := c.call("DELETE", "/v1/deployments/"+d.ID, "", http.StatusOK); r.Status != "stopped" || r.URL != "" {
		t.Errorf("stopped: %+v", r)
	}
	if left := resources(t, d.ID); left != "" {
		t.Errorf("stopping left %s", left)
	}
	if code, _ := c.page(d.URL, "/"); code != http.StatusNotFound {
		t.Errorf("a stopped deployment answers %d", code)
	}
	again := c.call("POST", "/v1/deployments/"+d.ID+"/restart", `{"credentials":"`+repoToken+`","ttl":"1h"}`, http.StatusAccepted)
	ids = append(ids, again.ID)
	c.wait(again.ID, "running")

	// A service that ends is reported as failed.
	if out, err := exec.Command("docker", "kill", runner.ContainerName(again.ID)).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	if r := c.wait(again.ID, "failed"); !strings.Contains(r.Reason, "exit code 137") {
		t.Errorf("killed service: %+v", r)
	}

	// The cleanup expires what nobody stopped.
	old := launch(hashes[0], repoToken, "1h")
	c.wait(old.ID, "running")
	rec, err := c.s.store.Get(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.ExpiresAt = time.Now().Add(-time.Minute)
	if err := c.s.store.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := c.s.sweeper.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if r := c.wait(old.ID, "expired"); r.URL != "" {
		t.Errorf("expired: %+v", r)
	}
	if left := resources(t, old.ID); left != "" {
		t.Errorf("expiry left %s", left)
	}
}
