// Package world is the fake outside world that workflows talk to. It logs
// every call it receives; the log is what verdicts are judged on.
package world

import (
	"fmt"
	"sync"

	"github.com/himanishpuri/twoways/internal/lang"
)

// Entry is one call the world received.
type Entry struct {
	Key    string
	Kind   lang.Kind
	Label  string
	Args   []lang.Value
	Result lang.Value
}

// Call renders the entry as label(args).
func (e Entry) Call() string { return lang.FormatCall(e.Label, e.Args) }

// Encode returns the entry as one line of canonical JSON.
func (e Entry) Encode() []byte {
	return lang.Encode(map[string]any{"key": e.Key, "kind": string(e.Kind), "label": e.Label, "args": list(e.Args), "result": e.Result})
}

// DecodeEntry parses an entry written by Encode.
func DecodeEntry(b []byte) (Entry, error) {
	v, err := lang.DecodeValue(b)
	if err != nil {
		return Entry{}, err
	}
	r, ok := v.(map[string]any)
	if !ok {
		return Entry{}, fmt.Errorf("entry is not an object")
	}
	e := Entry{Result: r["result"]}
	var okKey, okKind, okLabel, okArgs bool
	e.Key, okKey = r["key"].(string)
	kind, okKind := r["kind"].(string)
	e.Kind = lang.Kind(kind)
	e.Label, okLabel = r["label"].(string)
	e.Args, okArgs = r["args"].([]any)
	if !okKey || !okKind || !okLabel || !okArgs || (e.Kind != lang.Step && e.Kind != lang.Wait) {
		return Entry{}, fmt.Errorf("entry needs key, kind, label and args")
	}
	return e, nil
}

func list(args []lang.Value) []any {
	if args == nil {
		return []any{}
	}
	return args
}

// World receives calls from a running workflow. key identifies the call so
// that a repeated step can be recognised.
type World interface {
	Do(key string, kind lang.Kind, label string, args []lang.Value) (lang.Value, error)
}

// Fake is an in-memory world. Steps with a key it has seen before return the
// earlier result instead of happening again, unless IgnoreKeys is set.
type Fake struct {
	Replies    map[string]lang.Value
	IgnoreKeys bool
	Log        []Entry
	Deduped    int

	mu   sync.Mutex
	keys map[string]int
}

// NewFake returns a world that answers with replies and already holds the
// calls in prior.
func NewFake(replies map[string]lang.Value, prior []Entry) *Fake {
	f := &Fake{Replies: replies, Log: append([]Entry(nil), prior...), keys: map[string]int{}}
	for i, e := range f.Log {
		if e.Kind == lang.Step {
			f.keys[e.Key] = i
		}
	}
	return f
}

// Reply returns the answer the world gives to a call: a reply for the exact
// call, else one for the label, else "<label>:ok" for a step and true for a
// wait.
func Reply(replies map[string]lang.Value, kind lang.Kind, label string, args []lang.Value) lang.Value {
	if v, ok := replies[lang.FormatCall(label, args)]; ok {
		return v
	}
	if v, ok := replies[label]; ok {
		return v
	}
	if kind == lang.Wait {
		return true
	}
	return label + ":ok"
}

// Do performs one call.
func (f *Fake) Do(key string, kind lang.Kind, label string, args []lang.Value) (lang.Value, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if kind == lang.Step && !f.IgnoreKeys {
		if i, ok := f.keys[key]; ok {
			old := f.Log[i]
			if old.Label != label || old.Call() != lang.FormatCall(label, args) {
				return nil, fmt.Errorf("idempotency key %s was already used for %s", key, old.Call())
			}
			f.Deduped++
			return old.Result, nil
		}
	}
	result := Reply(f.Replies, kind, label, args)
	f.Log = append(f.Log, Entry{Key: key, Kind: kind, Label: label, Args: list(args), Result: result})
	if kind == lang.Step {
		f.keys[key] = len(f.Log) - 1
	}
	return result, nil
}

// Effects returns the log as the value check functions receive: a list of
// records with kind, label, args and result.
func (f *Fake) Effects() lang.Value { return Effects(f.Log) }

// Effects converts a log into the value check functions receive.
func Effects(log []Entry) lang.Value {
	out := make([]any, len(log))
	for i, e := range log {
		out[i] = map[string]any{"kind": string(e.Kind), "label": e.Label, "args": list(e.Args), "result": e.Result}
	}
	return out
}
