// Package source fetches a repository at an exact commit into a workspace.
package source

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wigy/qa-runner/internal/workspace"
)

// DefaultTimeout is used when QA_RUNNER_FETCH_TIMEOUT is unset or invalid.
const DefaultTimeout = 5 * time.Minute

var (
	ErrInvalidRequest = errors.New("source: invalid request")
	ErrAuthFailed     = errors.New("source: authentication failed")
	ErrCommitNotFound = errors.New("source: commit not found")
	ErrFetchTimeout   = errors.New("source: fetch timed out")
	ErrFetchFailed    = errors.New("source: fetch failed")
)

// CredentialKind selects how the repository is authenticated.
type CredentialKind string

const (
	KindNone   CredentialKind = "none"
	KindToken  CredentialKind = "token"
	KindSSHKey CredentialKind = "ssh_key"
)

const defaultUsername = "x-access-token"

// Credentials are the repository access credentials.
type Credentials struct {
	Kind     CredentialKind
	Token    string // sent as HTTP basic auth password
	Username string // optional, defaults to "x-access-token"
	SSHKey   string // PEM/OpenSSH private key
}

// String never reveals secrets.
func (c Credentials) String() string {
	kind := c.Kind
	if kind == "" {
		kind = KindNone
	}
	return "Credentials{kind=" + string(kind) + ",secret=***}"
}

// GoString keeps %#v from printing secrets.
func (c Credentials) GoString() string { return c.String() }

// LogValue implements slog.LogValuer.
func (c Credentials) LogValue() slog.Value { return slog.StringValue(c.String()) }

// Request describes what to fetch.
type Request struct {
	RepoURL, Hash string
	Creds         Credentials
}

// String never reveals secrets.
func (r Request) String() string {
	return fmt.Sprintf("Request{url=%s,hash=%s,creds=%s}", r.RepoURL, r.Hash, r.Creds)
}

// GoString keeps %#v from printing secrets.
func (r Request) GoString() string { return r.String() }

// LogValue implements slog.LogValuer.
func (r Request) LogValue() slog.Value { return slog.StringValue(r.String()) }

// Result is the outcome of a successful Fetch.
type Result struct{ Dir, Hash string }

// Fetcher fetches repositories. It holds no credentials.
type Fetcher struct {
	git     GitRunner
	timeout time.Duration
	// allowAnyURL bypasses URL validation; only set by tests.
	allowAnyURL bool
}

// New returns a Fetcher. The timeout comes from QA_RUNNER_FETCH_TIMEOUT
// (a Go duration) and defaults to 5 minutes.
func New(git GitRunner) *Fetcher {
	t := DefaultTimeout
	if v := os.Getenv("QA_RUNNER_FETCH_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			t = d
		}
	}
	return &Fetcher{git: git, timeout: t}
}

var (
	hashRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	scpRe  = regexp.MustCompile(`^git@[A-Za-z0-9][A-Za-z0-9.-]*:[^\s-][^\s]*$`)
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRequest, fmt.Sprintf(format, a...))
}

func hasControl(s string) bool {
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return true
		}
	}
	return false
}

func validate(req Request) error {
	if !hashRe.MatchString(req.Hash) {
		return invalid("hash must be a full lowercase hex commit hash")
	}
	u := req.RepoURL
	if u == "" || strings.HasPrefix(u, "-") || hasControl(u) {
		return invalid("bad repository url")
	}
	kind := req.Creds.Kind
	if kind == "" {
		kind = KindNone
	}
	switch kind {
	case KindNone, KindToken:
		pu, err := url.Parse(u)
		if err != nil || pu.Scheme != "https" || pu.Host == "" || strings.HasPrefix(pu.Hostname(), "-") {
			return invalid("url must be https:// for %s credentials", kind)
		}
		if pu.User != nil {
			return invalid("url must not contain userinfo")
		}
		if kind == KindToken {
			if req.Creds.Token == "" {
				return invalid("token is required")
			}
			if req.Creds.SSHKey != "" {
				return invalid("ssh key not allowed with token credentials")
			}
			if strings.ContainsAny(req.Creds.Username, ":\r\n") || strings.ContainsAny(req.Creds.Token, "\r\n") {
				return invalid("bad token or username")
			}
		} else if req.Creds.Token != "" || req.Creds.SSHKey != "" || req.Creds.Username != "" {
			return invalid("credential fields set without a credential kind")
		}
	case KindSSHKey:
		if req.Creds.SSHKey == "" {
			return invalid("ssh key is required")
		}
		if req.Creds.Token != "" {
			return invalid("token not allowed with ssh_key credentials")
		}
		if strings.HasPrefix(u, "ssh://") {
			pu, err := url.Parse(u)
			if err != nil || pu.Host == "" || strings.HasPrefix(pu.Hostname(), "-") {
				return invalid("bad ssh url")
			}
			if _, hasPw := pu.User.Password(); hasPw {
				return invalid("url must not contain a password")
			}
		} else if !scpRe.MatchString(u) {
			return invalid("url must be ssh:// or git@host:path for ssh_key credentials")
		}
	default:
		return invalid("unknown credential kind %q", kind)
	}
	return nil
}

// Fetch checks out req.Hash of req.RepoURL into ws.SourceDir.
func (f *Fetcher) Fetch(ctx context.Context, ws *workspace.Workspace, req Request) (res Result, err error) {
	if f.allowAnyURL {
		// test-only: skip URL scheme checks but keep hash validation
		if !hashRe.MatchString(req.Hash) {
			return Result{}, invalid("hash must be a full lowercase hex commit hash")
		}
	} else if err := validate(req); err != nil {
		return Result{}, err
	}
	timeout := f.timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var env []string
	var secrets []string
	switch req.Creds.Kind {
	case KindToken:
		user := req.Creds.Username
		if user == "" {
			user = defaultUsername
		}
		b64 := base64.StdEncoding.EncodeToString([]byte(user + ":" + req.Creds.Token))
		secrets = []string{req.Creds.Token, b64}
		env = []string{
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic " + b64,
		}
	case KindSSHKey:
		defer wipeDir(ws.SecretsDir)
		key := req.Creds.SSHKey
		if !strings.HasSuffix(key, "\n") {
			key += "\n"
		}
		secrets = []string{req.Creds.SSHKey}
		keyPath := filepath.Join(ws.SecretsDir, "id")
		if werr := os.WriteFile(keyPath, []byte(key), 0o600); werr != nil {
			return Result{}, fmt.Errorf("%w: write key: %v", ErrFetchFailed, werr)
		}
		if werr := os.Chmod(keyPath, 0o600); werr != nil {
			return Result{}, fmt.Errorf("%w: chmod key: %v", ErrFetchFailed, werr)
		}
		env = []string{"GIT_SSH_COMMAND=ssh -i " + keyPath +
			" -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new" +
			" -o UserKnownHostsFile=" + filepath.Join(ws.SecretsDir, "known_hosts") +
			" -o IdentityAgent=none"}
	}

	run := func(args ...string) (string, error) {
		out, rerr := f.git.Run(ctx, ws.SourceDir, env, args...)
		if rerr == nil {
			return string(out), nil
		}
		text := redact(string(out), secrets...)
		if ctx.Err() != nil {
			return text, fmt.Errorf("%w: git %s: %v", ErrFetchTimeout, args[0], ctx.Err())
		}
		return text, fmt.Errorf("%w: git %s: %s: %s", classify(text), args[0],
			redact(rerr.Error(), secrets...), strings.TrimSpace(text))
	}

	if _, err := run("init"); err != nil {
		return Result{}, err
	}
	if _, err := run("remote", "add", "origin", req.RepoURL); err != nil {
		return Result{}, err
	}
	target := "FETCH_HEAD"
	out, err := run("fetch", "--depth", "1", "--no-tags", "origin", req.Hash)
	if err != nil {
		if errors.Is(err, ErrFetchTimeout) || !(strings.Contains(out, "not our ref") || strings.Contains(out, "unadvertised object")) {
			return Result{}, err
		}
		if _, err := run("fetch", "--no-tags", "origin"); err != nil {
			return Result{}, err
		}
		// A full fetch leaves FETCH_HEAD at a branch tip, not at the commit.
		target = req.Hash
	}
	if _, err := run("checkout", "--detach", "--force", target); err != nil {
		return Result{}, err
	}
	head, err := run("rev-parse", "HEAD")
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(head) != req.Hash {
		return Result{}, fmt.Errorf("%w: checked out %s, want %s", ErrCommitNotFound, strings.TrimSpace(head), req.Hash)
	}
	return Result{Dir: ws.SourceDir, Hash: req.Hash}, nil
}

// classify maps redacted git output to a sentinel error.
func classify(out string) error {
	l := strings.ToLower(out)
	switch {
	case strings.Contains(l, "authentication failed"),
		strings.Contains(l, "permission denied (publickey)"),
		strings.Contains(l, "could not read username"),
		strings.Contains(l, "error: 401"), strings.Contains(l, "error: 403"),
		strings.Contains(l, "returned error: 401"), strings.Contains(l, "returned error: 403"):
		return ErrAuthFailed
	case strings.Contains(l, "not our ref"), strings.Contains(l, "unadvertised object"),
		strings.Contains(l, "couldn't find remote ref"), strings.Contains(l, "reference is not a tree"),
		strings.Contains(l, "unable to read tree"):
		return ErrCommitNotFound
	}
	return ErrFetchFailed
}

// wipeDir removes everything inside dir but keeps dir itself.
func wipeDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}
