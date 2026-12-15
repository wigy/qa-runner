package expiry

import (
	"context"
	"log/slog"
	"time"
)

// Run calls job immediately and then every interval, sequentially in the
// calling goroutine (so sweeps never overlap), until ctx is cancelled.
// Panics in job are recovered and logged. interval must be > 0.
func Run(ctx context.Context, interval time.Duration, job func(context.Context)) {
	if interval <= 0 {
		panic("expiry: interval must be positive")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		safeRun(ctx, job)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func safeRun(ctx context.Context, job func(context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("expiry job panicked", "panic", r)
		}
	}()
	job(ctx)
}
