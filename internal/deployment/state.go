// Package deployment holds the Deployment record, its state machine and storage.
package deployment

import (
	"errors"
	"time"
)

// State is the lifecycle state of a deployment.
type State string

const (
	Queued           State = "queued"
	Building         State = "building"
	Starting         State = "starting"
	InitializingData State = "initializing_data"
	Running          State = "running"
	Stopping         State = "stopping"
	Stopped          State = "stopped"
	Expired          State = "expired"
	Failed           State = "failed"
)

// ErrInvalidTransition is returned when a state change is not allowed.
var ErrInvalidTransition = errors.New("invalid state transition")

// AllStates lists every state.
var AllStates = []State{Queued, Building, Starting, InitializingData, Running, Stopping, Stopped, Expired, Failed}

var transitions = map[State][]State{
	Queued:           {Building, Stopping, Failed, Expired},
	Building:         {Starting, Stopping, Failed, Expired},
	Starting:         {InitializingData, Running, Stopping, Failed, Expired},
	InitializingData: {Running, Stopping, Failed, Expired},
	Running:          {Stopping, Failed, Expired},
	Stopping:         {Stopped, Expired, Failed},
}

// CanTransition reports whether from -> to is allowed.
func CanTransition(from, to State) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// IsTerminal reports whether the state accepts no further transitions.
func (s State) IsTerminal() bool {
	return s == Stopped || s == Expired || s == Failed
}

// IsTerminal reports whether the deployment is in a terminal state.
func (d *Deployment) IsTerminal() bool { return d.State.IsTerminal() }

// IsActive reports whether the deployment is not terminal.
func (d *Deployment) IsActive() bool { return !d.IsTerminal() }

// Transition moves the deployment to the given state if allowed.
func (d *Deployment) Transition(to State, now time.Time) error {
	if !CanTransition(d.State, to) {
		return ErrInvalidTransition
	}
	d.State = to
	d.UpdatedAt = now
	if to.IsTerminal() {
		t := now
		d.FinishedAt = &t
	}
	return nil
}
