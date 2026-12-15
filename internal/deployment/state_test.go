package deployment

import (
	"errors"
	"testing"
	"time"
)

var allowed = map[State][]State{
	Queued:           {Building, Stopping, Failed, Expired},
	Building:         {Starting, Stopping, Failed, Expired},
	Starting:         {InitializingData, Running, Stopping, Failed, Expired},
	InitializingData: {Running, Stopping, Failed, Expired},
	Running:          {Stopping, Failed, Expired},
	Stopping:         {Stopped, Failed, Expired},
}

func isAllowed(from, to State) bool {
	for _, s := range allowed[from] {
		if s == to {
			return true
		}
	}
	return false
}

func TestTransitionAllowed(t *testing.T) {
	now := time.Now()
	for from, tos := range allowed {
		for _, to := range tos {
			d := &Deployment{State: from}
			if err := d.Transition(to, now); err != nil {
				t.Errorf("%s -> %s: unexpected error %v", from, to, err)
			}
			if d.State != to {
				t.Errorf("%s -> %s: state is %s", from, to, d.State)
			}
		}
	}
}

func TestTransitionRejected(t *testing.T) {
	for _, from := range AllStates {
		for _, to := range AllStates {
			if isAllowed(from, to) {
				continue
			}
			d := &Deployment{State: from}
			err := d.Transition(to, time.Now())
			if !errors.Is(err, ErrInvalidTransition) {
				t.Errorf("%s -> %s: got %v, want ErrInvalidTransition", from, to, err)
			}
			if d.State != from {
				t.Errorf("%s -> %s: state changed to %s", from, to, d.State)
			}
		}
	}
}

func TestTerminalStates(t *testing.T) {
	for _, s := range AllStates {
		d := &Deployment{State: s}
		terminal := s == Stopped || s == Expired || s == Failed
		if d.IsTerminal() != terminal || d.IsActive() == terminal {
			t.Errorf("%s: terminal=%v active=%v", s, d.IsTerminal(), d.IsActive())
		}
		if terminal {
			for _, to := range AllStates {
				if err := d.Transition(to, time.Now()); !errors.Is(err, ErrInvalidTransition) {
					t.Errorf("%s -> %s: got %v", s, to, err)
				}
			}
		}
	}
}

func TestTransitionSetsTimestamps(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t1.Add(time.Minute)
	d := &Deployment{State: Queued}
	if err := d.Transition(Building, t1); err != nil {
		t.Fatal(err)
	}
	if !d.UpdatedAt.Equal(t1) || d.FinishedAt != nil {
		t.Errorf("non-terminal: UpdatedAt=%v FinishedAt=%v", d.UpdatedAt, d.FinishedAt)
	}
	if err := d.Transition(Failed, t2); err != nil {
		t.Fatal(err)
	}
	if !d.UpdatedAt.Equal(t2) || d.FinishedAt == nil || !d.FinishedAt.Equal(t2) {
		t.Errorf("terminal: UpdatedAt=%v FinishedAt=%v", d.UpdatedAt, d.FinishedAt)
	}
}
