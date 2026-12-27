// Package engine runs workflows durably and resumes them after a pause,
// either by replaying recorded history or by restoring a snapshot.
package engine

import (
	"fmt"

	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/world"
)

// Strategy is one way to resume a paused workflow.
type Strategy struct {
	Name     string
	Snapshot bool // restore a snapshot instead of replaying history
	Args     bool // replay also compares arguments, not only kind and label
	Intent   bool // save each step before running it
	Pin      bool // only restore a snapshot into the exact same code
}

// Strategies lists the five strategies in report order.
var Strategies = [5]Strategy{
	{Name: "replay-name"},
	{Name: "replay-args", Args: true},
	{Name: "replay-intent", Args: true, Intent: true},
	{Name: "snapshot-map", Snapshot: true},
	{Name: "snapshot-pin", Snapshot: true, Pin: true},
}

// Find returns the strategy with the given name.
func Find(name string) (Strategy, error) {
	for _, s := range Strategies {
		if s.Name == name {
			return s, nil
		}
	}
	return Strategy{}, fmt.Errorf("unknown strategy %q", name)
}

// Event is one completed step or wait.
type Event struct {
	Kind   lang.Kind
	Label  string
	Args   []lang.Value
	Result lang.Value
}

// Call renders the event as label(args).
func (e Event) Call() string { return lang.FormatCall(e.Label, e.Args) }

// State is what was saved before the pause. Replay strategies use Events and
// Intent; snapshot strategies use Done and Snap.
type State struct {
	Events []Event
	Intent *Event // a step that was saved as started but not as done
	Done   int
	Snap   *lang.Snapshot
}

// RefusedError means the engine declined to resume. It is always returned
// before the new code makes any call to the world.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return e.Reason }

func refuse(format string, args ...any) error {
	return &RefusedError{Reason: fmt.Sprintf(format, args...)}
}

// Hooks are called as the run makes progress, so a store can save it. Nil
// fields are skipped; an error stops the run.
type Hooks struct {
	Intent func(seq int, e Event) error
	Done   func(seq int, e Event, snap lang.Snapshot) error
}

// Run resumes program p from state s using strategy st and runs it to the
// end. Call number n gets the idempotency key "<run>/<n>".
func Run(p *lang.Program, input lang.Value, s State, st Strategy, run string, w world.World, maxEvents int, h Hooks) (lang.Value, error) {
	var vm *lang.VM
	var err error
	seq := 0
	switch {
	case st.Snapshot && s.Snap != nil:
		if vm, err = lang.Restore(p, *s.Snap, st.Pin, input); err != nil {
			return nil, &RefusedError{Reason: err.Error()}
		}
		seq = s.Done
	case st.Snapshot && s.Done > 0:
		return nil, fmt.Errorf("state has %d events but no snapshot", s.Done)
	default:
		if vm, err = lang.New(p, input); err != nil {
			return nil, err
		}
	}
	history := s.Events
	if st.Snapshot {
		history = nil
	}
	intent := s.Intent
	if st.Snapshot {
		intent = nil
	}
	for {
		y, result, err := vm.Run()
		replaying := seq < len(history)
		if err != nil {
			if replaying {
				return nil, refuse("the new code crashed while replaying history: %v", err)
			}
			return nil, err
		}
		if y == nil {
			if replaying {
				return nil, refuse("the new code finished after %d events, but %d were already recorded", seq, len(history))
			}
			if intent != nil {
				return nil, refuse("%s may already have happened, but the new code finishes without it", intent.Call())
			}
			return result, nil
		}
		call := lang.FormatCall(y.Label, y.Args)
		if replaying {
			old := history[seq]
			if old.Kind != y.Kind || old.Label != y.Label || (st.Args && old.Call() != call) {
				return nil, refuse("event %d was %s, but the new code asks for %s", seq+1, old.Call(), call)
			}
			vm.Resume(old.Result)
			seq++
			continue
		}
		if intent != nil {
			if intent.Kind != y.Kind || intent.Call() != call {
				return nil, refuse("%s may already have happened, but the new code does %s next", intent.Call(), call)
			}
			intent = nil
		}
		if seq >= maxEvents {
			return nil, fmt.Errorf("more than %d events", maxEvents)
		}
		seq++
		ev := Event{Kind: y.Kind, Label: y.Label, Args: y.Args}
		if st.Intent && y.Kind == lang.Step && h.Intent != nil {
			if err := h.Intent(seq, ev); err != nil {
				return nil, err
			}
		}
		if ev.Result, err = w.Do(fmt.Sprintf("%s/%d", run, seq), y.Kind, y.Label, y.Args); err != nil {
			return nil, err
		}
		vm.Resume(ev.Result)
		if h.Done != nil {
			if err := h.Done(seq, ev, vm.Snapshot()); err != nil {
				return nil, err
			}
		}
	}
}
