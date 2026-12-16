// Package supervisor runs several shell commands inside one container: the
// main process plus extra processes. It is the logic of cmd/qa-supervisor,
// which the runner copies into the service container as its entrypoint.
//
// Every process runs with "sh -c" in its own process group, and its output is
// prefixed "[name] " line by line. When the main process exits the supervisor
// stops the others and exits with the main's exit code. An extra process that
// exits non-zero is restarted up to MaxRestarts times; after that the
// supervisor stops everything and exits 1.
package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// EnvProcesses is the environment variable holding the JSON list of Entry.
const EnvProcesses = "QA_PROCESSES"

// Entry is one process to run.
type Entry struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

// ParseEntries decodes the QA_PROCESSES value. The first entry is the main
// process.
func ParseEntries(s string) ([]Entry, error) {
	var es []Entry
	if err := json.Unmarshal([]byte(s), &es); err != nil {
		return nil, fmt.Errorf("parse %s: %w", EnvProcesses, err)
	}
	if len(es) == 0 {
		return nil, fmt.Errorf("%s has no processes", EnvProcesses)
	}
	for _, e := range es {
		if e.Name == "" || e.Command == "" {
			return nil, fmt.Errorf("%s: entries need a name and a command", EnvProcesses)
		}
	}
	return es, nil
}

// Config configures Run. Zero values for the durations and MaxRestarts use
// the defaults (10 s grace, 1 s restart delay); set MaxRestarts to 3 to
// restart at most 3 times.
type Config struct {
	Entries      []Entry // Entries[0] is the main process
	Stdout       io.Writer
	Stderr       io.Writer
	MaxRestarts  int
	RestartDelay time.Duration
	Grace        time.Duration
}

type event struct {
	idx  int
	code int
	main bool
	fail bool // an extra gave up
}

type sup struct {
	cfg  Config
	outM sync.Mutex
	errM sync.Mutex

	mu   sync.Mutex
	down bool
	pids map[int]int
	done chan struct{}
}

// Run starts all processes and blocks until the supervisor is finished. It
// returns the exit code. A receive from stop (or its closing) is a
// termination request: SIGTERM goes to all processes, and after Grace they
// are killed.
func Run(cfg Config, stop <-chan struct{}) int {
	if cfg.Grace <= 0 {
		cfg.Grace = 10 * time.Second
	}
	if cfg.RestartDelay <= 0 {
		cfg.RestartDelay = time.Second
	}
	s := &sup{cfg: cfg, pids: map[int]int{}, done: make(chan struct{})}
	events := make(chan event, len(cfg.Entries)*2)
	var wg sync.WaitGroup
	for i := range cfg.Entries {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s.supervise(i, events)
		}(i)
	}

	// A stop request ends with exit code 0: the children were asked to stop
	// and that is not a failure of the container.
	code := 0
	pending := len(cfg.Entries)
loop:
	for pending > 0 {
		select {
		case <-stop:
			break loop
		case ev := <-events:
			pending--
			switch {
			case ev.main:
				code = ev.code
				break loop
			case ev.fail:
				s.logf("[supervisor] %s keeps failing, giving up\n", cfg.Entries[ev.idx].Name)
				code = 1
				break loop
			}
		}
	}
	s.shutdown(&wg)
	return code
}

func (s *sup) logf(format string, a ...any) {
	s.errM.Lock()
	defer s.errM.Unlock()
	fmt.Fprintf(s.cfg.Stderr, format, a...)
}

// shutdown sends SIGTERM to all process groups, waits for the supervising
// goroutines up to Grace and then kills what is left.
func (s *sup) shutdown(wg *sync.WaitGroup) {
	s.mu.Lock()
	s.down = true
	close(s.done)
	s.signalLocked(syscall.SIGTERM)
	s.mu.Unlock()

	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(s.cfg.Grace):
		s.mu.Lock()
		s.signalLocked(syscall.SIGKILL)
		s.mu.Unlock()
		<-waited
	}
}

func (s *sup) signalLocked(sig syscall.Signal) {
	for _, pid := range s.pids {
		_ = syscall.Kill(-pid, sig)
	}
}

func (s *sup) supervise(idx int, events chan<- event) {
	e := s.cfg.Entries[idx]
	isMain := idx == 0
	restarts := 0
	for {
		code := s.runOnce(idx)
		if isMain {
			events <- event{idx: idx, code: code, main: true}
			return
		}
		if code == 0 {
			s.logf("[supervisor] %s exited\n", e.Name)
			events <- event{idx: idx}
			return
		}
		select {
		case <-s.done:
			events <- event{idx: idx}
			return
		default:
		}
		if restarts >= s.cfg.MaxRestarts {
			events <- event{idx: idx, code: code, fail: true}
			return
		}
		restarts++
		s.logf("[supervisor] %s exited with code %d, restart %d/%d in %s\n", e.Name, code, restarts, s.cfg.MaxRestarts, s.cfg.RestartDelay)
		select {
		case <-time.After(s.cfg.RestartDelay):
		case <-s.done:
			events <- event{idx: idx}
			return
		}
	}
}

// runOnce runs the process to its end and returns its exit code (128+signal
// when killed by a signal).
func (s *sup) runOnce(idx int) int {
	e := s.cfg.Entries[idx]
	cmd := exec.Command("sh", "-c", e.Command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		s.logf("[supervisor] %s: %v\n", e.Name, err)
		return 127
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		s.logf("[supervisor] %s: %v\n", e.Name, err)
		return 127
	}
	s.mu.Lock()
	if s.down {
		s.mu.Unlock()
		return 0
	}
	if err := cmd.Start(); err != nil {
		s.mu.Unlock()
		s.logf("[supervisor] %s: %v\n", e.Name, err)
		return 127
	}
	s.pids[idx] = cmd.Process.Pid
	s.mu.Unlock()

	var rw sync.WaitGroup
	rw.Add(2)
	go func() { defer rw.Done(); s.copyPrefixed(stdout, s.cfg.Stdout, &s.outM, e.Name) }()
	go func() { defer rw.Done(); s.copyPrefixed(stderr, s.cfg.Stderr, &s.errM, e.Name) }()
	rw.Wait()
	err = cmd.Wait()

	s.mu.Lock()
	delete(s.pids, idx)
	s.mu.Unlock()

	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	return 1
}

func (s *sup) copyPrefixed(r io.Reader, w io.Writer, mu *sync.Mutex, name string) {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if line[len(line)-1] != '\n' {
				line += "\n"
			}
			mu.Lock()
			fmt.Fprintf(w, "[%s] %s", name, line)
			mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}
