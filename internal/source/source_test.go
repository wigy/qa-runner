package source

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/qa-runner/internal/workspace"
)

const hash = "0123456789abcdef0123456789abcdef01234567"

type gitCall struct {
	dir  string
	env  []string
	args []string
}

type fakeGit struct {
	calls   []gitCall
	handler func(f *fakeGit, ctx context.Context, c gitCall) ([]byte, error)
	blockOn bool
}

func (f *fakeGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	c := gitCall{dir, env, args}
	f.calls = append(f.calls, c)
	if f.blockOn {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.handler != nil {
		if out, err := f.handler(f, ctx, c); out != nil || err != nil {
			return out, err
		}
	}
	if args[0] == "rev-parse" {
		return []byte(hash + "\n"), nil
	}
	return nil, nil
}

func newWS(t *testing.T) *workspace.Workspace {
	t.Helper()
	m, err := workspace.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := m.Create("d1")
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func envValue(env []string, key string) string {
	for _, e := range env {
		if strings.HasPrefix(e, key+"=") {
			return strings.TrimPrefix(e, key+"=")
		}
	}
	return ""
}

func TestValidateRequest(t *testing.T) {
	tok := Credentials{Kind: KindToken, Token: "t"}
	key := Credentials{Kind: KindSSHKey, SSHKey: "k"}
	none := Credentials{}
	h64 := strings.Repeat("a", 64)
	tests := []struct {
		name string
		req  Request
		ok   bool
	}{
		{"https none", Request{"https://github.com/o/r.git", hash, none}, true},
		{"https none explicit", Request{"https://github.com/o/r.git", hash, Credentials{Kind: KindNone}}, true},
		{"https token", Request{"https://github.com/o/r.git", hash, tok}, true},
		{"sha256", Request{"https://github.com/o/r.git", h64, none}, true},
		{"ssh scheme", Request{"ssh://git@github.com/o/r.git", hash, key}, true},
		{"scp style", Request{"git@github.com:o/r.git", hash, key}, true},
		{"short hash", Request{"https://github.com/o/r", "abc123", none}, false},
		{"ref", Request{"https://github.com/o/r", "main", none}, false},
		{"upper hash", Request{"https://github.com/o/r", strings.ToUpper(hash), none}, false},
		{"file url", Request{"file:///etc", hash, none}, false},
		{"local path", Request{"/srv/repo", hash, none}, false},
		{"ext", Request{"ext::sh -c id", hash, none}, false},
		{"dash url", Request{"--upload-pack=x", hash, none}, false},
		{"password userinfo", Request{"https://u:p@github.com/o/r", hash, none}, false},
		{"http", Request{"http://github.com/o/r", hash, none}, false},
		{"ssh with https url", Request{"https://github.com/o/r", hash, key}, false},
		{"token with ssh url", Request{"git@github.com:o/r", hash, tok}, false},
		{"none with ssh url", Request{"git@github.com:o/r", hash, none}, false},
		{"empty token", Request{"https://github.com/o/r", hash, Credentials{Kind: KindToken}}, false},
		{"empty key", Request{"git@github.com:o/r", hash, Credentials{Kind: KindSSHKey}}, false},
		{"unknown kind", Request{"https://github.com/o/r", hash, Credentials{Kind: "x"}}, false},
		{"scp dash path", Request{"git@host:-oProxy", hash, key}, false},
		{"ssh dash host", Request{"ssh://-oProxy/x", hash, key}, false},
		{"empty url", Request{"", hash, none}, false},
	}
	for _, tc := range tests {
		err := validate(tc.req)
		if tc.ok && err != nil {
			t.Errorf("%s: unexpected %v", tc.name, err)
		}
		if !tc.ok && !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v, want ErrInvalidRequest", tc.name, err)
		}
	}
	g := &fakeGit{}
	_, err := New(g).Fetch(context.Background(), newWS(t), Request{"file:///etc", hash, none})
	if !errors.Is(err, ErrInvalidRequest) || len(g.calls) != 0 {
		t.Errorf("git started on invalid request: %v, %d calls", err, len(g.calls))
	}
}

func TestFetchCommandSequence(t *testing.T) {
	g := &fakeGit{}
	ws := newWS(t)
	res, err := New(g).Fetch(context.Background(), ws, Request{"https://github.com/o/r.git", hash, Credentials{}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dir != ws.SourceDir || res.Hash != hash {
		t.Errorf("res = %+v", res)
	}
	want := []string{"init", "remote", "fetch", "checkout", "rev-parse"}
	if len(g.calls) != len(want) {
		t.Fatalf("calls = %v", g.calls)
	}
	for i, c := range g.calls {
		if c.args[0] != want[i] || c.dir != ws.SourceDir {
			t.Errorf("call %d = %+v", i, c)
		}
	}
	if got := strings.Join(g.calls[1].args, " "); got != "remote add origin https://github.com/o/r.git" {
		t.Errorf("remote add = %q", got)
	}
	if got := strings.Join(g.calls[2].args, " "); got != "fetch --depth 1 --no-tags origin "+hash {
		t.Errorf("fetch = %q", got)
	}
	if got := strings.Join(g.calls[3].args, " "); got != "checkout --detach --force FETCH_HEAD" {
		t.Errorf("checkout = %q", got)
	}
}

func TestFetchTokenInEnvOnly(t *testing.T) {
	const token = "s3cr3t-token"
	g := &fakeGit{}
	_, err := New(g).Fetch(context.Background(), newWS(t),
		Request{"https://github.com/o/r.git", hash, Credentials{Kind: KindToken, Token: token}})
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	for _, c := range g.calls {
		if strings.Contains(strings.Join(c.args, " "), token) || strings.Contains(strings.Join(c.args, " "), b64) {
			t.Errorf("secret in argv: %v", c.args)
		}
		if envValue(c.env, "GIT_CONFIG_COUNT") != "1" ||
			envValue(c.env, "GIT_CONFIG_KEY_0") != "http.extraHeader" ||
			envValue(c.env, "GIT_CONFIG_VALUE_0") != "Authorization: Basic "+b64 {
			t.Errorf("env = %v", c.env)
		}
		for _, e := range c.env {
			if strings.Contains(e, token) {
				t.Errorf("raw token in env: %q", e)
			}
		}
	}
	// custom username
	g = &fakeGit{}
	New(g).Fetch(context.Background(), newWS(t),
		Request{"https://gitlab.com/o/r.git", hash, Credentials{Kind: KindToken, Token: token, Username: "oauth2"}})
	b64 = base64.StdEncoding.EncodeToString([]byte("oauth2:" + token))
	if envValue(g.calls[0].env, "GIT_CONFIG_VALUE_0") != "Authorization: Basic "+b64 {
		t.Errorf("custom username env = %v", g.calls[0].env)
	}
}

func TestFetchSSHKeyFileLifecycle(t *testing.T) {
	const key = "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAAB3NzaC1yc2EAAAADAQABAAABAQC\n-----END OPENSSH PRIVATE KEY-----"
	for _, fail := range []bool{false, true} {
		ws := newWS(t)
		keyPath := filepath.Join(ws.SecretsDir, "id")
		checked := 0
		g := &fakeGit{handler: func(f *fakeGit, ctx context.Context, c gitCall) ([]byte, error) {
			fi, err := os.Stat(keyPath)
			if err != nil {
				t.Errorf("key missing during %v: %v", c.args, err)
				return nil, nil
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("mode = %v", fi.Mode().Perm())
			}
			data, _ := os.ReadFile(keyPath)
			if !strings.HasSuffix(string(data), "\n") {
				t.Errorf("no trailing newline")
			}
			cmd := envValue(c.env, "GIT_SSH_COMMAND")
			if !strings.Contains(cmd, "-i "+keyPath) || !strings.Contains(cmd, "IdentitiesOnly=yes") ||
				!strings.Contains(cmd, "UserKnownHostsFile="+filepath.Join(ws.SecretsDir, "known_hosts")) {
				t.Errorf("GIT_SSH_COMMAND = %q", cmd)
			}
			checked++
			if fail && c.args[0] == "fetch" {
				return []byte("boom"), errors.New("exit status 128")
			}
			return nil, nil
		}}
		_, err := New(g).Fetch(context.Background(), ws,
			Request{"git@github.com:o/r.git", hash, Credentials{Kind: KindSSHKey, SSHKey: key}})
		if fail != (err != nil) {
			t.Errorf("fail=%v err=%v", fail, err)
		}
		if checked == 0 {
			t.Error("fake never checked key")
		}
		if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
			t.Errorf("fail=%v: key still exists: %v", fail, err)
		}
		if ents, _ := os.ReadDir(ws.SecretsDir); len(ents) != 0 {
			t.Errorf("secrets dir not empty: %v", ents)
		}
	}
}

func TestFetchSSHKeyWipedOnPanic(t *testing.T) {
	ws := newWS(t)
	g := &fakeGit{handler: func(f *fakeGit, ctx context.Context, c gitCall) ([]byte, error) { panic("x") }}
	func() {
		defer func() { recover() }()
		New(g).Fetch(context.Background(), ws,
			Request{"git@github.com:o/r.git", hash, Credentials{Kind: KindSSHKey, SSHKey: "k"}})
	}()
	if _, err := os.Stat(filepath.Join(ws.SecretsDir, "id")); !os.IsNotExist(err) {
		t.Errorf("key survived panic: %v", err)
	}
}

func TestFetchFallbackFullFetch(t *testing.T) {
	g := &fakeGit{handler: func(f *fakeGit, ctx context.Context, c gitCall) ([]byte, error) {
		if c.args[0] == "fetch" && len(c.args) > 2 && c.args[1] == "--depth" {
			return []byte("fatal: remote error: upload-pack: not our ref " + hash), errors.New("exit status 128")
		}
		return nil, nil
	}}
	_, err := New(g).Fetch(context.Background(), newWS(t), Request{"https://github.com/o/r.git", hash, Credentials{}})
	if err != nil {
		t.Fatal(err)
	}
	var fetches []string
	for _, c := range g.calls {
		if c.args[0] == "fetch" {
			fetches = append(fetches, strings.Join(c.args, " "))
		}
	}
	if len(fetches) != 2 || strings.Contains(fetches[1], "--depth") || fetches[1] != "fetch --no-tags origin" {
		t.Errorf("fetches = %v", fetches)
	}
	if got := strings.Join(g.calls[len(g.calls)-2].args, " "); got != "checkout --detach --force "+hash {
		t.Errorf("checkout = %q", got)
	}
}

func TestFetchHashMismatch(t *testing.T) {
	g := &fakeGit{handler: func(f *fakeGit, ctx context.Context, c gitCall) ([]byte, error) {
		if c.args[0] == "rev-parse" {
			return []byte(strings.Repeat("f", 40) + "\n"), nil
		}
		return nil, nil
	}}
	_, err := New(g).Fetch(context.Background(), newWS(t), Request{"https://github.com/o/r.git", hash, Credentials{}})
	if !errors.Is(err, ErrCommitNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestFetchErrorClassification(t *testing.T) {
	const token = "tok-123456"
	b64 := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	tests := []struct {
		out  string
		want error
	}{
		{"remote: Authentication failed for 'https://x'", ErrAuthFailed},
		{"git@github.com: Permission denied (publickey).", ErrAuthFailed},
		{"fatal: unable to access: The requested URL returned error: 403", ErrAuthFailed},
		{"fatal: could not read Username for 'https://x'", ErrAuthFailed},
		{"fatal: unable to read tree (1111)", ErrCommitNotFound},
		{"fatal: reference is not a tree: 1111", ErrCommitNotFound},
		{"fatal: something else", ErrFetchFailed},
	}
	for _, tc := range tests {
		g := &fakeGit{handler: func(f *fakeGit, ctx context.Context, c gitCall) ([]byte, error) {
			if c.args[0] == "fetch" {
				return []byte(tc.out + " token=" + token + " hdr=" + b64), errors.New("exit status 128")
			}
			return nil, nil
		}}
		_, err := New(g).Fetch(context.Background(), newWS(t),
			Request{"https://github.com/o/r.git", hash, Credentials{Kind: KindToken, Token: token}})
		if !errors.Is(err, tc.want) {
			t.Errorf("%q: err = %v, want %v", tc.out, err, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), token) || strings.Contains(err.Error(), b64)) {
			t.Errorf("secret in error: %v", err)
		}
	}
}

func TestFetchTimeout(t *testing.T) {
	f := New(&fakeGit{blockOn: true})
	f.timeout = 20 * time.Millisecond
	_, err := f.Fetch(context.Background(), newWS(t), Request{"https://github.com/o/r.git", hash, Credentials{}})
	if !errors.Is(err, ErrFetchTimeout) {
		t.Errorf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = New(&fakeGit{blockOn: true}).Fetch(ctx, newWS(t), Request{"https://github.com/o/r.git", hash, Credentials{}})
	if !errors.Is(err, ErrFetchTimeout) {
		t.Errorf("cancelled: err = %v", err)
	}
}

func TestNewTimeoutFromEnv(t *testing.T) {
	t.Setenv("QA_RUNNER_FETCH_TIMEOUT", "90s")
	if got := New(&fakeGit{}).timeout; got != 90*time.Second {
		t.Errorf("timeout = %v", got)
	}
	t.Setenv("QA_RUNNER_FETCH_TIMEOUT", "junk")
	if got := New(&fakeGit{}).timeout; got != DefaultTimeout {
		t.Errorf("timeout = %v", got)
	}
}

func TestRedact(t *testing.T) {
	key := "-----BEGIN KEY-----\nABCDEFGHIJKLMNOP\nQRSTUVWXYZ012345\n-----END KEY-----"
	tests := []struct {
		name, in string
		secrets  []string
		want     string
	}{
		{"token", "bad tok123 here tok123", []string{"tok123"}, "bad *** here ***"},
		{"base64", "Authorization: Basic eC1hY2Nlc3M6dA==", []string{"eC1hY2Nlc3M6dA=="}, "Authorization: Basic ***"},
		{"key whole", "k=" + key, []string{key}, "k=***"},
		{"key line", "leaked ABCDEFGHIJKLMNOP only", []string{key}, "leaked *** only"},
		{"empty", "nothing changes", []string{"", "  "}, "nothing changes"},
		{"none", "same", nil, "same"},
	}
	for _, tc := range tests {
		if got := redact(tc.in, tc.secrets...); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestRequestStringHidesSecrets(t *testing.T) {
	r := Request{"https://github.com/o/r", hash, Credentials{Kind: KindToken, Token: "TOPSECRET", SSHKey: "KEYBODY"}}
	outs := []string{r.String(), fmt.Sprintf("%v %+v %#v %s", r, r, r, r), fmt.Sprint(r.Creds), fmt.Sprintf("%#v", r.Creds)}
	outs = append(outs, r.LogValue().String(), slog.AnyValue(r).Resolve().String())
	for _, o := range outs {
		if strings.Contains(o, "TOPSECRET") || strings.Contains(o, "KEYBODY") {
			t.Errorf("secret leaked: %q", o)
		}
	}
}

func TestExecGitIntegration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not in PATH")
	}
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "bare.git")
	work := filepath.Join(tmp, "work")
	gitEnv := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = gitEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(tmp, "init", "--bare", bare)
	git(tmp, "init", work)
	os.WriteFile(filepath.Join(work, "f.txt"), []byte("one"), 0o644)
	git(work, "add", ".")
	git(work, "commit", "-m", "one")
	old := git(work, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(work, "f.txt"), []byte("two"), 0o644)
	git(work, "commit", "-am", "two")
	git(work, "push", bare, "HEAD:refs/heads/master")

	ws := newWS(t)
	f := New(NewExecGit())
	f.allowAnyURL = true
	res, err := f.Fetch(context.Background(), ws, Request{"file://" + bare, old, Credentials{}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Hash != old {
		t.Errorf("res = %+v", res)
	}
	data, _ := os.ReadFile(filepath.Join(ws.SourceDir, "f.txt"))
	if string(data) != "one" {
		t.Errorf("f.txt = %q, want old content", data)
	}
	if got := git(ws.SourceDir, "rev-parse", "HEAD"); got != old {
		t.Errorf("HEAD = %s", got)
	}
	// wrong hash
	ws2 := newWS2(t)
	_, err = f.Fetch(context.Background(), ws2, Request{"file://" + bare, strings.Repeat("1", 40), Credentials{}})
	if !errors.Is(err, ErrCommitNotFound) {
		t.Errorf("wrong hash err = %v", err)
	}
}

func newWS2(t *testing.T) *workspace.Workspace { return newWS(t) }
