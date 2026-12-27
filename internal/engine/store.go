package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/himanishpuri/twoways/internal/lang"
)

// Store keeps a run's state on disk. Replay strategies append to a journal;
// snapshot strategies replace a snapshot file atomically.
type Store struct {
	// Tear, when it returns true for an event, makes the save of that event
	// write only half its bytes and then kill the process. It exists to test
	// recovery from torn writes.
	Tear func(seq int) bool

	dir     string
	st      Strategy
	journal *os.File
}

type meta struct {
	Strategy string          `json:"strategy"`
	Input    json.RawMessage `json:"input"`
}

// Open opens or creates the state in dir and returns what was saved so far.
func Open(dir string, st Strategy, input lang.Value) (*Store, State, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, State{}, err
	}
	s := &Store{dir: dir, st: st}
	if err := s.checkMeta(input); err != nil {
		return nil, State{}, err
	}
	var state State
	var err error
	if st.Snapshot {
		state, err = s.loadSnapshot()
	} else {
		state, err = s.loadJournal()
	}
	if err != nil {
		s.Close()
		return nil, State{}, err
	}
	return s, state, nil
}

func (s *Store) checkMeta(input lang.Value) error {
	path := filepath.Join(s.dir, "meta.json")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		b, _ = json.Marshal(meta{Strategy: s.st.Name, Input: lang.Encode(input)})
		return writeAtomic(path, b, nil)
	}
	if err != nil {
		return err
	}
	var m meta
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("%s: %v", path, err)
	}
	if m.Strategy != s.st.Name {
		return fmt.Errorf("%s was saved with strategy %s, not %s", s.dir, m.Strategy, s.st.Name)
	}
	saved, err := lang.DecodeValue(m.Input)
	if err != nil {
		return fmt.Errorf("%s: %v", path, err)
	}
	if !lang.Equal(saved, input) {
		return fmt.Errorf("%s was saved with a different input", s.dir)
	}
	return nil
}

// Hooks returns the hooks that save progress to this store.
func (s *Store) Hooks() Hooks {
	h := Hooks{Done: s.done}
	if s.st.Intent {
		h.Intent = func(seq int, e Event) error { return s.appendRecord("intent", seq, e, false) }
	}
	return h
}

// Close releases the journal file.
func (s *Store) Close() error {
	if s.journal != nil {
		return s.journal.Close()
	}
	return nil
}

func (s *Store) done(seq int, e Event, snap lang.Snapshot) error {
	tear := s.Tear != nil && s.Tear(seq)
	if !s.st.Snapshot {
		return s.appendRecord("done", seq, e, tear)
	}
	b := lang.Encode(map[string]any{"done": int64(seq), "snapshot": json.RawMessage(snap.Encode())})
	var torn func(*os.File)
	if tear {
		torn = func(f *os.File) {
			f.Write(b[:len(b)/2])
			die(f)
		}
	}
	return writeAtomic(filepath.Join(s.dir, "snapshot.json"), b, torn)
}

func die(f *os.File) {
	f.Sync()
	syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

func (s *Store) appendRecord(typ string, seq int, e Event, tear bool) error {
	rec := map[string]any{"type": typ, "seq": int64(seq), "kind": string(e.Kind), "label": e.Label, "args": args(e.Args)}
	if typ == "done" {
		rec["result"] = e.Result
	}
	body := lang.Encode(rec)
	line := fmt.Appendf(nil, "%08x %s\n", crc32.ChecksumIEEE(body), body)
	if tear {
		s.journal.Write(line[:len(line)/2])
		die(s.journal)
	}
	if _, err := s.journal.Write(line); err != nil {
		return err
	}
	return s.journal.Sync()
}

func args(a []lang.Value) []any {
	if a == nil {
		return []any{}
	}
	return a
}

func (s *Store) loadJournal() (State, error) {
	path := filepath.Join(s.dir, "journal")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return State{}, err
	}
	s.journal = f
	data, err := os.ReadFile(path)
	if err != nil {
		return State{}, err
	}
	var state State
	good := 0 // bytes of valid records
	for n := 1; good < len(data); n++ {
		rest := data[good:]
		end := bytes.IndexByte(rest, '\n')
		last := end < 0 || end == len(rest)-1
		var e Event
		var typ string
		var seq int
		ok := end >= 0
		if ok {
			typ, seq, e, ok = parseRecord(rest[:end])
		}
		if !ok {
			if last {
				break // a torn final write: drop it
			}
			return State{}, fmt.Errorf("%s: line %d is corrupt", path, n)
		}
		next := len(state.Events) + 1
		switch {
		case seq != next:
			return State{}, fmt.Errorf("%s: line %d is event %d, expected %d", path, n, seq, next)
		case typ == "intent":
			state.Intent = &e
		case state.Intent != nil && state.Intent.Call() != e.Call():
			return State{}, fmt.Errorf("%s: line %d does not match the saved intent", path, n)
		default:
			state.Intent = nil
			state.Events = append(state.Events, e)
		}
		good += end + 1
	}
	if err := f.Truncate(int64(good)); err != nil {
		return State{}, err
	}
	if _, err := f.Seek(int64(good), 0); err != nil {
		return State{}, err
	}
	return state, nil
}

func parseRecord(line []byte) (typ string, seq int, e Event, ok bool) {
	if len(line) < 10 || line[8] != ' ' {
		return
	}
	var sum uint32
	if _, err := fmt.Sscanf(string(line[:8]), "%08x", &sum); err != nil || sum != crc32.ChecksumIEEE(line[9:]) {
		return
	}
	v, err := lang.DecodeValue(line[9:])
	if err != nil {
		return
	}
	r, _ := v.(map[string]any)
	typ, _ = r["type"].(string)
	n, _ := r["seq"].(int64)
	kind, _ := r["kind"].(string)
	e.Kind = lang.Kind(kind)
	e.Label, _ = r["label"].(string)
	e.Args, _ = r["args"].([]any)
	e.Result = r["result"]
	return typ, int(n), e, (typ == "intent" || typ == "done") && e.Label != ""
}

func (s *Store) loadSnapshot() (State, error) {
	path := filepath.Join(s.dir, "snapshot.json")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, err
	}
	var file struct {
		Done     int             `json:"done"`
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		return State{}, fmt.Errorf("%s: %v", path, err)
	}
	snap, err := lang.DecodeSnapshot(file.Snapshot)
	if err != nil {
		return State{}, fmt.Errorf("%s: %v", path, err)
	}
	return State{Done: file.Done, Snap: &snap}, nil
}

// writeAtomic replaces path with b: write a temporary file, sync it, rename
// it over path and sync the directory. torn, if set, is called instead of
// writing the full contents.
func writeAtomic(path string, b []byte, torn func(*os.File)) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if torn != nil {
		torn(f)
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
