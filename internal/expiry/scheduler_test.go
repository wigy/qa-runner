package expiry

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(time.Millisecond)
	}
}

func startRun(ctx context.Context, interval time.Duration, job func(context.Context)) <-chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); Run(ctx, interval, job) }()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestRunTicks(t *testing.T) {
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(ctx, 10*time.Millisecond, func(context.Context) { n.Add(1) })
	waitFor(t, func() bool { return n.Load() >= 3 })
	cancel()
	waitDone(t, done)
}

func TestRunImmediateFirstRun(t *testing.T) {
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(ctx, time.Hour, func(context.Context) { n.Add(1) })
	waitFor(t, func() bool { return n.Load() == 1 })
	cancel()
	waitDone(t, done)
}

func TestRunStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(ctx, time.Hour, func(context.Context) {})
	cancel()
	waitDone(t, done)
}

func TestRunRecoversFromPanic(t *testing.T) {
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(ctx, 5*time.Millisecond, func(context.Context) {
		if n.Add(1) == 1 {
			panic("boom")
		}
	})
	waitFor(t, func() bool { return n.Load() >= 3 })
	cancel()
	waitDone(t, done)
}

func TestRunNoOverlap(t *testing.T) {
	var running, max, n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(ctx, time.Millisecond, func(context.Context) {
		c := running.Add(1)
		if c > max.Load() {
			max.Store(c)
		}
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		n.Add(1)
	})
	waitFor(t, func() bool { return n.Load() >= 3 })
	cancel()
	waitDone(t, done)
	if max.Load() != 1 {
		t.Fatalf("max concurrent = %d", max.Load())
	}
}
