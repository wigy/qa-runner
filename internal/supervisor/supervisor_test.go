package supervisor

import (
	"strings"
	"sync"
	"testing"
	"time"
)

type safeBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func cfg(out, errb *safeBuf, es ...Entry) Config {
	return Config{Entries: es, Stdout: out, Stderr: errb, MaxRestarts: 3,
		RestartDelay: 10 * time.Millisecond, Grace: 2 * time.Second}
}

func TestParseEntries(t *testing.T) {
	es, err := ParseEntries(`[{"name":"main","command":"a"},{"name":"w","command":"b"}]`)
	if err != nil || len(es) != 2 || es[1].Name != "w" {
		t.Fatalf("es=%v err=%v", es, err)
	}
	for _, bad := range []string{`x`, `[]`, `[{"name":"a"}]`} {
		if _, err := ParseEntries(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestOutputPrefixedAndMainCodePropagates(t *testing.T) {
	var out, errb safeBuf
	c := cfg(&out, &errb,
		Entry{"main", "echo hello; echo oops >&2; sleep 0.3; exit 7"},
		Entry{"worker", "echo working; sleep 30"},
		Entry{"other", "echo other; sleep 30"})
	start := time.Now()
	code := Run(c, make(chan struct{}))
	if code != 7 {
		t.Fatalf("code = %d", code)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("others were not terminated")
	}
	for _, want := range []string{"[main] hello\n", "[worker] working\n", "[other] other\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout %q lacks %q", out.String(), want)
		}
	}
	if !strings.Contains(errb.String(), "[main] oops\n") {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestCrashingExtraRestartedThenFails(t *testing.T) {
	var out, errb safeBuf
	c := cfg(&out, &errb,
		Entry{"main", "sleep 30"},
		Entry{"bad", "echo run; exit 2"})
	code := Run(c, make(chan struct{}))
	if code != 1 {
		t.Fatalf("code = %d", code)
	}
	if n := strings.Count(out.String(), "[bad] run\n"); n != 4 {
		t.Fatalf("ran %d times, want 1 + 3 restarts", n)
	}
}

func TestExtraCleanExitNotRestarted(t *testing.T) {
	var out, errb safeBuf
	c := cfg(&out, &errb,
		Entry{"main", "sleep 0.5; exit 0"},
		Entry{"once", "echo once"})
	if code := Run(c, make(chan struct{})); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if n := strings.Count(out.String(), "[once] once\n"); n != 1 {
		t.Fatalf("ran %d times", n)
	}
}

func TestStopTerminatesChildren(t *testing.T) {
	var out, errb safeBuf
	c := cfg(&out, &errb,
		Entry{"main", "trap 'echo main-term; exit 0' TERM; echo ready; while true; do sleep 0.1; done"},
		Entry{"w", "sleep 30"})
	stop := make(chan struct{})
	done := make(chan int)
	go func() { done <- Run(c, stop) }()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(out.String(), "ready") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("code = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop within grace")
	}
	if !strings.Contains(out.String(), "[main] main-term") {
		t.Errorf("main did not get SIGTERM: %q", out.String())
	}
}

func TestStopKillsAfterGrace(t *testing.T) {
	var out, errb safeBuf
	c := cfg(&out, &errb, Entry{"main", "trap '' TERM; echo ready; while true; do sleep 0.1; done"})
	c.Grace = 300 * time.Millisecond
	stop := make(chan struct{})
	done := make(chan int)
	go func() { done <- Run(c, stop) }()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(out.String(), "ready") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("process was not killed after grace")
	}
}
