package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/world"
)

const flow = `package flow

func workflow(order record) record {
	total := 0
	for _, item := range order.items {
		ok := wait("stock.check", item)
		if ok {
			step("stock.reserve", item)
			total += item
		}
	}
	paid := step("payments.charge", order.id, total)
	return record{"paid": paid, "total": total}
}
`

var replies = map[string]lang.Value{`stock.check(2)`: false}

func compile(t testing.TB, src string) *lang.Program {
	t.Helper()
	p, err := lang.Compile("flow.flow", []byte(src), "workflow")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func input(t testing.TB) lang.Value {
	v, err := lang.DecodeValue([]byte(`{"id":"o-1","items":[1,2,3]}`))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type recording struct {
	events []Event
	snaps  [][]byte // snaps[k] is the encoded snapshot after k events
	log    []world.Entry
	result lang.Value
}

func record(t *testing.T, p *lang.Program) recording {
	t.Helper()
	m, _ := lang.New(p, input(t))
	r := recording{snaps: [][]byte{m.Snapshot().Encode()}}
	w := world.NewFake(replies, nil)
	h := Hooks{Done: func(seq int, e Event, snap lang.Snapshot) error {
		r.events = append(r.events, e)
		r.snaps = append(r.snaps, snap.Encode())
		return nil
	}}
	res, err := Run(p, input(t), State{}, Strategies[0], "run", w, 100, h)
	if err != nil {
		t.Fatal(err)
	}
	r.log, r.result = w.Log, res
	return r
}

// resume seeds the world and state as if the run stopped after k events,
// with event k+1 already done in the world when inDoubt.
func resume(t *testing.T, r recording, p *lang.Program, st Strategy, k int, inDoubt bool) (*world.Fake, lang.Value, error) {
	t.Helper()
	prior := r.log[:k]
	s := State{Events: r.events[:k], Done: k}
	if inDoubt {
		prior = r.log[:k+1]
		if st.Intent {
			s.Intent = &r.events[k]
		}
	}
	snap, err := lang.DecodeSnapshot(r.snaps[k])
	if err != nil {
		t.Fatal(err)
	}
	s.Snap = &snap
	w := world.NewFake(replies, prior)
	res, err := Run(p, input(t), s, st, "run", w, 100, Hooks{})
	return w, res, err
}

func logString(log []world.Entry) string {
	var calls []string
	for _, e := range log {
		calls = append(calls, e.Key+" "+e.Call())
	}
	return strings.Join(calls, "\n")
}

func TestResumeUnchangedEverywhere(t *testing.T) {
	p := compile(t, flow)
	r := record(t, p)
	if len(r.events) != 6 {
		t.Fatalf("got %d events", len(r.events))
	}
	for _, st := range Strategies {
		for k := 0; k <= len(r.events); k++ {
			for _, inDoubt := range []bool{false, true} {
				if inDoubt && (k == len(r.events) || r.events[k].Kind != lang.Step) {
					continue
				}
				w, res, err := resume(t, r, p, st, k, inDoubt)
				if err != nil {
					t.Fatalf("%s at %d (in doubt %v): %v", st.Name, k, inDoubt, err)
				}
				if got, want := logString(w.Log), logString(r.log); got != want {
					t.Errorf("%s at %d (in doubt %v): log\n%s\nwant\n%s", st.Name, k, inDoubt, got, want)
				}
				if !lang.Equal(res, r.result) {
					t.Errorf("%s at %d: result %s", st.Name, k, lang.Encode(res))
				}
				if inDoubt && w.Deduped != 1 {
					t.Errorf("%s at %d*: deduped %d, want 1", st.Name, k, w.Deduped)
				}
			}
		}
	}
}

func TestRefusals(t *testing.T) {
	p := compile(t, flow)
	r := record(t, p)
	tests := []struct {
		name, src, strategy string
		k                   int
		inDoubt             bool
		want                string
	}{
		{"different label", strings.Replace(flow, `"stock.reserve"`, `"stock.hold"`, 1), "replay-name", 2, false,
			`event 2 was stock.reserve(1), but the new code asks for stock.hold(1)`},
		{"different args", strings.Replace(flow, `order.id, total`, `order.id, total+1`, 1), "replay-args", 6, false,
			`event 6 was payments.charge("o-1",4), but the new code asks for payments.charge("o-1",5)`},
		{"finished early", strings.Replace(flow, "\tpaid := step(\"payments.charge\", order.id, total)\n", "\tpaid := 0\n", 1), "replay-name", 6, false,
			`the new code finished after 5 events, but 6 were already recorded`},
		{"crash in replay", strings.Replace(flow, "total += item", "total += item / (item - 1)", 1), "replay-name", 3, false,
			`the new code crashed while replaying history: flow.flow:9: division by zero`},
		{"intent", strings.Replace(flow, "\tpaid :=", "\tstep(\"fraud.check\", order.id)\n\tpaid :=", 1), "replay-intent", 5, true,
			`payments.charge("o-1",4) may already have happened, but the new code does fraud.check("o-1") next`},
		{"snapshot site", strings.Replace(flow, `"stock.check"`, `"stock.look"`, 1), "snapshot-map", 3, false,
			`the new code has no wait "stock.check"`},
		{"pin", strings.Replace(flow, "total += item", "total += item * 2", 1), "snapshot-pin", 1, false,
			`the code is not the code the snapshot was taken from`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, err := Find(tt.strategy)
			if err != nil {
				t.Fatal(err)
			}
			w, _, err := resume(t, r, compile(t, tt.src), st, tt.k, tt.inDoubt)
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Reason != tt.want {
				t.Fatalf("got %v\nwant %s", err, tt.want)
			}
			if n := len(r.log[:tt.k]); len(w.Log) > n+1 {
				t.Errorf("refusal made %d new calls", len(w.Log)-n)
			}
		})
	}
}

func TestDifferentArgsAreReplayedByName(t *testing.T) {
	p := compile(t, flow)
	r := record(t, p)
	edited := compile(t, strings.Replace(flow, "step(\"stock.reserve\", item)", "step(\"stock.reserve\", item+10)", 1))
	if _, _, err := resume(t, r, edited, Strategies[0], 2, false); err != nil {
		t.Errorf("replay-name: %v", err)
	}
	_, _, err := resume(t, r, edited, Strategies[1], 2, false)
	want := `event 2 was stock.reserve(1), but the new code asks for stock.reserve(11)`
	if err == nil || err.Error() != want {
		t.Errorf("replay-args: got %v, want %s", err, want)
	}
}

func TestKeyReuseConflict(t *testing.T) {
	w := world.NewFake(nil, nil)
	if _, err := w.Do("run/1", lang.Step, "pay", []lang.Value{int64(100)}); err != nil {
		t.Fatal(err)
	}
	res, err := w.Do("run/1", lang.Step, "pay", []lang.Value{int64(100)})
	if err != nil || res != "pay:ok" || w.Deduped != 1 || len(w.Log) != 1 {
		t.Fatalf("repeat: %v %v deduped=%d log=%d", res, err, w.Deduped, len(w.Log))
	}
	_, err = w.Do("run/1", lang.Step, "pay", []lang.Value{int64(90)})
	if err == nil || err.Error() != "idempotency key run/1 was already used for pay(100)" {
		t.Fatalf("conflict: %v", err)
	}
	w.Do("run/2", lang.Wait, "ask", nil)
	w.Do("run/2", lang.Wait, "ask", nil)
	if len(w.Log) != 3 {
		t.Errorf("waits were deduplicated")
	}
}

// stopAfter fails every call after the first n.
type stopAfter struct {
	w *world.Fake
	n int
}

var errStop = errors.New("stop")

func (s *stopAfter) Do(key string, kind lang.Kind, label string, args []lang.Value) (lang.Value, error) {
	if s.n == 0 {
		return nil, errStop
	}
	s.n--
	return s.w.Do(key, kind, label, args)
}

func TestStoreResumes(t *testing.T) {
	p := compile(t, flow)
	want := logString(record(t, p).log)
	for _, st := range Strategies {
		for k := 0; k <= 6; k++ {
			dir := t.TempDir()
			w := world.NewFake(replies, nil)
			for i, n := range []int{k, 100} {
				store, state, err := Open(dir, st, input(t))
				if err != nil {
					t.Fatal(err)
				}
				_, err = Run(p, input(t), state, st, "run", &stopAfter{w, n}, 100, store.Hooks())
				store.Close()
				if i == 0 && k < 6 && err != errStop || i == 1 && err != nil {
					t.Fatalf("%s k=%d pass %d: %v", st.Name, k, i, err)
				}
			}
			if got := logString(w.Log); got != want {
				t.Errorf("%s k=%d: log\n%s\nwant\n%s", st.Name, k, got, want)
			}
		}
	}
}

func TestStoreIntentAfterCrash(t *testing.T) {
	p := compile(t, flow)
	dir := t.TempDir()
	st := Strategies[2]
	w := world.NewFake(replies, nil)
	store, state, _ := Open(dir, st, input(t))
	// The world performs the third call, then the process dies before saving it.
	h := store.Hooks()
	h.Done = func(seq int, e Event, snap lang.Snapshot) error {
		if seq == 2 {
			return errStop
		}
		return store.Hooks().Done(seq, e, snap)
	}
	if _, err := Run(p, input(t), state, st, "run", w, 100, h); err != errStop {
		t.Fatal(err)
	}
	store.Close()
	store, state, err := Open(dir, st, input(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if len(state.Events) != 1 || state.Intent == nil || state.Intent.Call() != "stock.reserve(1)" {
		t.Fatalf("state: %+v", state)
	}
	if _, err := Run(p, input(t), state, st, "run", w, 100, store.Hooks()); err != nil {
		t.Fatal(err)
	}
	if w.Deduped != 1 || len(w.Log) != 6 {
		t.Errorf("deduped=%d log=%d", w.Deduped, len(w.Log))
	}
}

func TestJournalDamage(t *testing.T) {
	p := compile(t, flow)
	st := Strategies[1]
	dir := t.TempDir()
	store, state, _ := Open(dir, st, input(t))
	Run(p, input(t), state, st, "run", &stopAfter{world.NewFake(replies, nil), 3}, 100, store.Hooks())
	store.Close()
	path := filepath.Join(dir, "journal")
	good, _ := os.ReadFile(path)

	os.WriteFile(path, append(append([]byte{}, good...), good[:20]...), 0o644)
	store, state, err := Open(dir, st, input(t))
	if err != nil || len(state.Events) != 3 {
		t.Fatalf("torn tail: %v, %d events", err, len(state.Events))
	}
	store.Close()
	if b, _ := os.ReadFile(path); string(b) != string(good) {
		t.Error("torn tail was not cut off")
	}

	bad := []byte(string(good))
	bad[12] ^= 1
	os.WriteFile(path, bad, 0o644)
	if _, _, err := Open(dir, st, input(t)); err == nil || !strings.Contains(err.Error(), "line 1 is corrupt") {
		t.Errorf("middle corruption: %v", err)
	}

	if _, _, err := Open(dir, Strategies[0], input(t)); err == nil {
		t.Error("opened with a different strategy")
	}
}
