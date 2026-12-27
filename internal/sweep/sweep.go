// Package sweep pauses a workflow at every point, deploys each edit, resumes
// it with every strategy and judges the outcome by its outside effects.
package sweep

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/scenario"
	"github.com/himanishpuri/twoways/internal/world"
)

// Verdict is the outcome of one resumed run.
type Verdict string

const (
	OK      Verdict = "ok"      // finished and every rule holds
	Refused Verdict = "refused" // the engine declined to resume
	Failed  Verdict = "failed"  // stopped with an error
	Wrong   Verdict = "wrong"   // finished but broke a rule
)

// Pause is a point where the old code stopped: after Events saved events,
// and when InDoubt, after the next step reached the world without being
// saved.
type Pause struct {
	Events  int
	InDoubt bool
}

func (p Pause) String() string {
	if p.InDoubt {
		return strconv.Itoa(p.Events) + "*"
	}
	return strconv.Itoa(p.Events)
}

// ParsePause parses "3" or "3*".
func ParsePause(s string) (Pause, error) {
	n, err := strconv.Atoi(strings.TrimSuffix(s, "*"))
	if err != nil || n < 0 {
		return Pause{}, fmt.Errorf("bad pause point %q: use a number like 3, or 3* for a step that was done but not saved", s)
	}
	return Pause{Events: n, InDoubt: strings.HasSuffix(s, "*")}, nil
}

// Cell is the outcome of one edit, strategy and pause.
type Cell struct {
	Verdict Verdict
	Reason  string
}

// Row holds one edit's cells, indexed [strategy][pause].
type Row struct {
	Edit  scenario.Edit
	Cells [][]Cell
}

// Dropped counts generated edits that were not used, by reason.
type Dropped struct{ Duplicate, Compile, Crash, Rules int }

// Result is a whole sweep of one scenario.
type Result struct {
	Scenario *scenario.Scenario
	Pauses   []Pause
	Calls    []string // the old code's calls in order; Calls[k] is event k+1
	Rows     []Row
	Dropped  Dropped
}

// baseline is an uninterrupted run of the old code with everything needed
// to pause it anywhere.
type baseline struct {
	events []engine.Event
	snaps  [][]byte // snaps[k]: encoded snapshot after k events
	log    []world.Entry
	result lang.Value
	pauses []Pause
}

func record(s *scenario.Scenario) (*baseline, error) {
	m, err := lang.New(s.V1, s.Input)
	if err != nil {
		return nil, err
	}
	b := &baseline{snaps: [][]byte{m.Snapshot().Encode()}}
	w := world.NewFake(s.Replies, nil)
	h := engine.Hooks{Done: func(seq int, e engine.Event, snap lang.Snapshot) error {
		b.events = append(b.events, e)
		b.snaps = append(b.snaps, snap.Encode())
		return nil
	}}
	if b.result, err = engine.Run(s.V1, s.Input, engine.State{}, engine.Strategies[0], "run", w, scenario.FreshLimit, h); err != nil {
		return nil, fmt.Errorf("%s: the original workflow fails: %v", s.Name, err)
	}
	b.log = w.Log
	msg, err := s.Judge(w.Effects(), b.result)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", s.Name, err)
	}
	if msg != "" {
		return nil, fmt.Errorf("%s: the original workflow breaks its own rules: %s", s.Name, msg)
	}
	for k := 0; k <= len(b.events); k++ {
		b.pauses = append(b.pauses, Pause{Events: k})
		if k < len(b.events) && b.events[k].Kind == lang.Step {
			b.pauses = append(b.pauses, Pause{Events: k, InDoubt: true})
		}
	}
	return b, nil
}

// fresh is an uninterrupted run, used to describe what a good run looked like.
type fresh struct {
	effects []byte
	result  lang.Value
}

func runFresh(s *scenario.Scenario, p *lang.Program) *fresh {
	log, res, err := s.Fresh(p)
	if err != nil {
		return nil
	}
	return &fresh{lang.Encode(world.Effects(log)), res}
}

func (f *fresh) same(effects []byte, result lang.Value) bool {
	return f != nil && bytes.Equal(f.effects, effects) && lang.Equal(f.result, result)
}

// resume runs edit p from pause point at under strategy st.
func (b *baseline) resume(s *scenario.Scenario, p *lang.Program, st engine.Strategy, at Pause) (*world.Fake, lang.Value, error) {
	k := at.Events
	if k > len(b.events) || at.InDoubt && (k == len(b.events) || b.events[k].Kind != lang.Step) {
		return nil, nil, fmt.Errorf("%s has no pause point %s", s.Name, at)
	}
	prior := b.log[:k]
	state := engine.State{Events: b.events[:k], Done: k}
	if at.InDoubt {
		prior = b.log[:k+1]
		if st.Intent {
			state.Intent = &b.events[k]
		}
	}
	snap, err := lang.DecodeSnapshot(b.snaps[k])
	if err != nil {
		return nil, nil, err
	}
	state.Snap = &snap
	w := world.NewFake(s.Replies, prior)
	res, err := engine.Run(p, s.Input, state, st, "run", w, 10*len(b.events)+100, engine.Hooks{})
	return w, res, err
}

func (b *baseline) cell(s *scenario.Scenario, p *lang.Program, old, new *fresh, st engine.Strategy, at Pause) (Cell, *world.Fake, lang.Value, error) {
	w, res, err := b.resume(s, p, st, at)
	if w == nil {
		return Cell{}, nil, nil, err
	}
	var refused *engine.RefusedError
	switch {
	case errors.As(err, &refused):
		return Cell{Refused, refused.Reason}, w, res, nil
	case err != nil:
		return Cell{Failed, err.Error()}, w, res, nil
	}
	effects := w.Effects()
	msg, err := s.Judge(effects, res)
	switch {
	case err != nil:
		return Cell{Failed, err.Error()}, w, res, nil
	case msg != "":
		return Cell{Wrong, msg}, w, res, nil
	}
	enc := lang.Encode(effects)
	switch {
	case new.same(enc, res):
		return Cell{OK, "finished as the new version"}, w, res, nil
	case old.same(enc, res):
		return Cell{OK, "finished as the old version"}, w, res, nil
	}
	return Cell{OK, "finished as a mix of old and new; every rule holds"}, w, res, nil
}

// Sweep tries every edit at every pause point under every strategy.
func Sweep(s *scenario.Scenario, edits []scenario.Edit) (*Result, error) {
	b, err := record(s)
	if err != nil {
		return nil, err
	}
	old := runFresh(s, s.V1)
	r := &Result{Scenario: s, Pauses: b.pauses, Rows: make([]Row, len(edits))}
	for _, e := range b.events {
		r.Calls = append(r.Calls, e.Call())
	}
	errs := make([]error, len(edits))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.NumCPU() {
		wg.Go(func() {
			for i := range next {
				r.Rows[i], errs[i] = b.row(s, edits[i], old)
			}
		})
	}
	for i := range edits {
		next <- i
	}
	close(next)
	wg.Wait()
	return r, errors.Join(errs...)
}

func (b *baseline) row(s *scenario.Scenario, e scenario.Edit, old *fresh) (Row, error) {
	new := runFresh(s, e.Program)
	row := Row{Edit: e, Cells: make([][]Cell, len(engine.Strategies))}
	for i, st := range engine.Strategies {
		row.Cells[i] = make([]Cell, len(b.pauses))
		for j, at := range b.pauses {
			c, _, _, err := b.cell(s, e.Program, old, new, st, at)
			if err != nil {
				return row, err
			}
			row.Cells[i][j] = c
		}
	}
	return row, nil
}

// Trace is the story of one cell: the world calls before the pause, the
// calls made after the edit was deployed, and the outcome.
type Trace struct {
	Before, After []world.Entry
	Result        lang.Value
	Cell          Cell
}

// Explain reruns one cell and returns its story.
func Explain(s *scenario.Scenario, e scenario.Edit, at Pause, st engine.Strategy) (*Trace, error) {
	b, err := record(s)
	if err != nil {
		return nil, err
	}
	c, w, res, err := b.cell(s, e.Program, runFresh(s, s.V1), runFresh(s, e.Program), st, at)
	if err != nil {
		return nil, err
	}
	n := at.Events
	if at.InDoubt {
		n++
	}
	return &Trace{Before: w.Log[:n], After: w.Log[n:], Result: res, Cell: c}, nil
}
