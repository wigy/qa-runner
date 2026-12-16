// Command qa-supervisor is the container entrypoint the runner injects when a
// deployment has extra processes. See package supervisor.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wigy/qa-runner/internal/supervisor"
)

func main() {
	entries, err := supervisor.ParseEntries(os.Getenv(supervisor.EnvProcesses))
	if err != nil {
		fmt.Fprintln(os.Stderr, "qa-supervisor:", err)
		os.Exit(1)
	}
	stop := make(chan struct{})
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() { <-sigs; close(stop) }()
	os.Exit(supervisor.Run(supervisor.Config{
		Entries:      entries,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
		MaxRestarts:  3,
		RestartDelay: time.Second,
		Grace:        10 * time.Second,
	}, stop))
}
