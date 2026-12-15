package seed

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeExec struct {
	calls   int
	req     ExecRequest
	ctx     context.Context
	output  string
	code    int
	err     error
	blockOn bool
}

func (f *fakeExec) Exec(ctx context.Context, req ExecRequest, out io.Writer) (int, error) {
	f.calls++
	f.req = req
	f.ctx = ctx
	io.WriteString(out, f.output)
	if f.blockOn {
		<-ctx.Done()
		return -1, ctx.Err()
	}
	return f.code, f.err
}

var dep = Deployment{ID: "d1", Hash: "abc123", Project: "proj", URL: "http://x", ContainerID: "c1"}

func TestRunSkipsWhenNoCommand(t *testing.T) {
	for _, cmd := range []string{"", "   \n\t"} {
		f := &fakeExec{}
		res := New(f).Run(context.Background(), dep, Config{Command: cmd})
		if res.Status != StatusSkipped || res.Err != nil {
			t.Errorf("cmd %q: status=%q err=%v", cmd, res.Status, res.Err)
		}
		if f.calls != 0 {
			t.Errorf("cmd %q: executor called", cmd)
		}
	}
}

func TestRunSuccess(t *testing.T) {
	f := &fakeExec{output: "seeded\n"}
	res := New(f).Run(context.Background(), dep, Config{Command: "make seed"})
	if res.Status != StatusSucceeded || res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("res = %+v", res)
	}
	if res.Output != "seeded\n" || res.Truncated {
		t.Errorf("output = %q truncated=%v", res.Output, res.Truncated)
	}
}

func TestRunNonZeroExit(t *testing.T) {
	f := &fakeExec{output: "boom", code: 3}
	res := New(f).Run(context.Background(), dep, Config{Command: "x"})
	if res.Status != StatusFailed || !errors.Is(res.Err, ErrSeedFailed) {
		t.Fatalf("res = %+v", res)
	}
	if res.ExitCode != 3 || res.Output != "boom" {
		t.Errorf("exit=%d output=%q", res.ExitCode, res.Output)
	}
}

func TestRunTimeout(t *testing.T) {
	f := &fakeExec{blockOn: true, output: "partial"}
	res := New(f).Run(context.Background(), dep, Config{Command: "sleep 99", Timeout: 20 * time.Millisecond})
	if res.Status != StatusTimeout || !errors.Is(res.Err, ErrSeedTimeout) {
		t.Fatalf("res = %+v", res)
	}
	if f.ctx.Err() == nil {
		t.Error("executor context not cancelled")
	}
	if res.Output != "partial" {
		t.Errorf("output = %q", res.Output)
	}
}

func TestRunParentCancelled(t *testing.T) {
	f := &fakeExec{blockOn: true}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	res := New(f).Run(ctx, dep, Config{Command: "x", Timeout: time.Minute})
	if res.Status != StatusFailed || !errors.Is(res.Err, context.Canceled) {
		t.Fatalf("res = %+v", res)
	}
	if errors.Is(res.Err, ErrSeedTimeout) {
		t.Error("cancel reported as timeout")
	}
}

func TestRunExecutorError(t *testing.T) {
	boom := errors.New("container gone")
	f := &fakeExec{err: boom, code: -1}
	res := New(f).Run(context.Background(), dep, Config{Command: "x"})
	if res.Status != StatusFailed || !errors.Is(res.Err, boom) {
		t.Fatalf("res = %+v", res)
	}
	if errors.Is(res.Err, ErrSeedFailed) || errors.Is(res.Err, ErrSeedTimeout) {
		t.Error("unexpected sentinel")
	}
}

func TestRunPassesEnvAndArgv(t *testing.T) {
	f := &fakeExec{}
	New(f).Run(context.Background(), dep, Config{Command: " ./seed.sh --fast "})
	if f.req.ContainerID != "c1" {
		t.Errorf("container = %q", f.req.ContainerID)
	}
	if want := []string{"sh", "-c", "./seed.sh --fast"}; !reflect.DeepEqual(f.req.Command, want) {
		t.Errorf("argv = %v, want %v", f.req.Command, want)
	}
	wantEnv := map[string]string{
		"QA_DEPLOYMENT_ID": "d1", "QA_GIT_HASH": "abc123",
		"QA_PROJECT": "proj", "QA_PUBLIC_URL": "http://x",
	}
	if !reflect.DeepEqual(f.req.Env, wantEnv) {
		t.Errorf("env = %v", f.req.Env)
	}
}

func TestRunTruncatesOutput(t *testing.T) {
	f := &fakeExec{output: strings.Repeat("a", 10) + "tail"}
	res := New(f).Run(context.Background(), dep, Config{Command: "x", MaxOutputBytes: 4})
	if res.Output != "tail" || !res.Truncated {
		t.Errorf("output=%q truncated=%v", res.Output, res.Truncated)
	}
}

func TestTailBuffer(t *testing.T) {
	tests := []struct {
		name      string
		max       int
		writes    []string
		want      string
		truncated bool
	}{
		{"below cap", 10, []string{"abc"}, "abc", false},
		{"exactly cap", 3, []string{"abc"}, "abc", false},
		{"over cap", 3, []string{"abcdef"}, "def", true},
		{"multiple writes within cap", 6, []string{"ab", "cd", "ef"}, "abcdef", false},
		{"multiple writes over cap", 4, []string{"ab", "cd", "ef"}, "cdef", true},
		{"small write after big", 4, []string{"abcdefgh", "ij"}, "ghij", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newTailBuffer(tt.max)
			for _, w := range tt.writes {
				n, err := b.Write([]byte(w))
				if n != len(w) || err != nil {
					t.Fatalf("Write = %d, %v", n, err)
				}
			}
			if got := string(b.Bytes()); got != tt.want {
				t.Errorf("bytes = %q, want %q", got, tt.want)
			}
			if b.Truncated() != tt.truncated {
				t.Errorf("truncated = %v, want %v", b.Truncated(), tt.truncated)
			}
		})
	}
}
