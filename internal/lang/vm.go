package lang

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	maxFuel  = 1_000_000 // instructions allowed between two yields
	maxDepth = 10_000    // nested helper calls
)

// Yield is a call to the outside world that the program is waiting on.
type Yield struct {
	Kind  Kind
	Label string
	Args  []Value
}

type state uint8

const (
	fresh state = iota
	yielded
	resumed
	stopped
)

type frame struct {
	pc    int
	slots []Value
}

// VM runs a compiled program. Its state can be saved with Snapshot whenever
// it is not executing.
type VM struct {
	p      *Program
	stack  []Value
	frames []frame
	state  state
	site   int
}

// New starts a program from the top with the given arguments.
func New(p *Program, args ...Value) (*VM, error) {
	f := p.funcs[p.entry]
	if len(args) != f.params {
		return nil, fmt.Errorf("func %s takes %d argument(s), got %d", f.name, f.params, len(args))
	}
	slots := make([]Value, f.slots)
	copy(slots, args)
	return &VM{p: p, frames: []frame{{pc: f.start, slots: slots}}}, nil
}

// Run executes until the next step or wait, which it returns, or until the
// program finishes, when it returns nil and the result.
func (m *VM) Run() (*Yield, Value, error) {
	switch m.state {
	case yielded:
		return nil, nil, errors.New("lang: Run called before Resume")
	case stopped:
		return nil, nil, errors.New("lang: the program has already stopped")
	}
	y, v, err := m.loop()
	if err != nil || y == nil {
		m.state = stopped
	}
	return y, v, err
}

// Resume hands over the result of the pending step or wait.
func (m *VM) Resume(result Value) {
	if m.state != yielded {
		panic("lang: Resume without a pending step or wait")
	}
	m.stack = append(m.stack, result)
	m.state = resumed
}

func (m *VM) fail(pc int, format string, args ...any) error {
	return fmt.Errorf("%s:%d: %s", m.p.file, m.p.lines[pc], fmt.Sprintf(format, args...))
}

func (m *VM) pop() Value {
	v := m.stack[len(m.stack)-1]
	m.stack = m.stack[:len(m.stack)-1]
	return v
}

func (m *VM) popN(n int) []Value {
	out := make([]Value, n)
	copy(out, m.stack[len(m.stack)-n:])
	m.stack = m.stack[:len(m.stack)-n]
	return out
}

func (m *VM) loop() (*Yield, Value, error) {
	p := m.p
	fr := &m.frames[len(m.frames)-1]
	pc := fr.pc
	for fuel := 0; ; fuel++ {
		if fuel == maxFuel {
			return nil, nil, m.fail(pc, "ran too long without a step or wait")
		}
		at := pc
		in := p.code[pc]
		pc++
		switch in.op {
		case opConst:
			m.stack = append(m.stack, p.consts[in.a])
		case opLoad:
			m.stack = append(m.stack, fr.slots[in.a])
		case opStore:
			fr.slots[in.a] = m.pop()
		case opPop:
			m.pop()
		case opAdd, opSub, opMul, opDiv, opMod, opLt, opLe, opGt, opGe:
			b := m.pop()
			a := m.pop()
			v, msg := binary(in.op, a, b)
			if msg != "" {
				return nil, nil, m.fail(at, "%s", msg)
			}
			m.stack = append(m.stack, v)
		case opEq, opNe:
			b := m.pop()
			a := m.pop()
			m.stack = append(m.stack, Equal(a, b) == (in.op == opEq))
		case opNot:
			b, ok := m.pop().(bool)
			if !ok {
				return nil, nil, m.fail(at, "! needs a bool")
			}
			m.stack = append(m.stack, !b)
		case opNeg:
			n, ok := m.pop().(int64)
			if !ok {
				return nil, nil, m.fail(at, "- needs an int")
			}
			m.stack = append(m.stack, -n)
		case opJump:
			pc = in.a
		case opJumpFalse:
			v := m.pop()
			b, ok := v.(bool)
			if !ok {
				return nil, nil, m.fail(at, "condition is %s, not bool", typeName(v))
			}
			if !b {
				pc = in.a
			}
		case opJumpKeep:
			b, ok := m.stack[len(m.stack)-1].(bool)
			if !ok {
				return nil, nil, m.fail(at, "&& and || need bool values")
			}
			if b == (in.b == 1) {
				pc = in.a
			} else {
				m.pop()
			}
		case opBool:
			if _, ok := m.stack[len(m.stack)-1].(bool); !ok {
				return nil, nil, m.fail(at, "&& and || need bool values")
			}
		case opField:
			v := m.pop()
			name := p.consts[in.a].(string)
			r, ok := v.(map[string]any)
			if !ok {
				return nil, nil, m.fail(at, "cannot read field %s of %s", name, typeName(v))
			}
			x, ok := r[name]
			if !ok {
				return nil, nil, m.fail(at, "record has no field %s", name)
			}
			m.stack = append(m.stack, x)
		case opIndex:
			iv := m.pop()
			lv := m.pop()
			l, ok := lv.([]any)
			if !ok {
				return nil, nil, m.fail(at, "cannot index %s", typeName(lv))
			}
			i, ok := iv.(int64)
			if !ok {
				return nil, nil, m.fail(at, "index is %s, not int", typeName(iv))
			}
			if i < 0 || i >= int64(len(l)) {
				return nil, nil, m.fail(at, "index %d out of range (length %d)", i, len(l))
			}
			m.stack = append(m.stack, l[i])
		case opRecord:
			kv := m.popN(2 * in.a)
			r := make(map[string]any, in.a)
			for i := 0; i < len(kv); i += 2 {
				r[kv[i].(string)] = kv[i+1]
			}
			m.stack = append(m.stack, r)
		case opList:
			m.stack = append(m.stack, m.popN(in.a))
		case opLen:
			switch v := m.pop().(type) {
			case []any:
				m.stack = append(m.stack, int64(len(v)))
			case string:
				m.stack = append(m.stack, int64(len(v)))
			case map[string]any:
				m.stack = append(m.stack, int64(len(v)))
			default:
				return nil, nil, m.fail(at, "cannot take len of %s", typeName(v))
			}
		case opAppend:
			items := m.popN(in.a)
			lv := m.pop()
			l, ok := lv.([]any)
			if !ok {
				return nil, nil, m.fail(at, "cannot append to %s", typeName(lv))
			}
			out := make([]any, len(l), len(l)+len(items))
			copy(out, l)
			m.stack = append(m.stack, append(out, items...))
		case opStr:
			v := m.pop()
			if s, ok := v.(string); ok {
				m.stack = append(m.stack, s)
			} else {
				m.stack = append(m.stack, string(Encode(v)))
			}
		case opRangeList:
			v := m.stack[len(m.stack)-1]
			if _, ok := v.([]any); !ok {
				return nil, nil, m.fail(at, "cannot range over %s", typeName(v))
			}
		case opCall:
			if len(m.frames) == maxDepth {
				return nil, nil, m.fail(at, "too many nested calls")
			}
			f := p.funcs[in.a]
			slots := make([]Value, f.slots)
			copy(slots, m.stack[len(m.stack)-in.b:])
			m.stack = m.stack[:len(m.stack)-in.b]
			fr.pc = pc
			m.frames = append(m.frames, frame{pc: f.start, slots: slots})
			fr = &m.frames[len(m.frames)-1]
			pc = f.start
		case opReturn:
			v := m.pop()
			m.frames = m.frames[:len(m.frames)-1]
			if len(m.frames) == 0 {
				return nil, v, nil
			}
			fr = &m.frames[len(m.frames)-1]
			pc = fr.pc
			m.stack = append(m.stack, v)
		case opYield:
			s := p.Sites[in.a]
			args := m.popN(s.NArgs)
			fr.pc = pc
			m.site = in.a
			m.state = yielded
			return &Yield{Kind: s.Kind, Label: s.Label, Args: args}, nil, nil
		default:
			panic(fmt.Sprintf("lang: unknown opcode %d", in.op))
		}
	}
}

func binary(op opcode, a, b Value) (Value, string) {
	if x, ok := a.(int64); ok {
		if y, ok := b.(int64); ok {
			switch op {
			case opAdd:
				return x + y, ""
			case opSub:
				return x - y, ""
			case opMul:
				return x * y, ""
			case opDiv, opMod:
				if y == 0 {
					return nil, "division by zero"
				}
				if op == opDiv {
					return x / y, ""
				}
				return x % y, ""
			case opLt:
				return x < y, ""
			case opLe:
				return x <= y, ""
			case opGt:
				return x > y, ""
			case opGe:
				return x >= y, ""
			}
		}
	}
	if x, ok := a.(string); ok {
		if y, ok := b.(string); ok {
			switch op {
			case opAdd:
				return x + y, ""
			case opLt:
				return x < y, ""
			case opLe:
				return x <= y, ""
			case opGt:
				return x > y, ""
			case opGe:
				return x >= y, ""
			}
		}
	}
	names := map[opcode]string{opAdd: "+", opSub: "-", opMul: "*", opDiv: "/", opMod: "%", opLt: "<", opLe: "<=", opGt: ">", opGe: ">="}
	return nil, fmt.Sprintf("cannot use %s with %s and %s", names[op], typeName(a), typeName(b))
}

// Saved is one variable in a snapshot.
type Saved struct {
	Name  string
	Slot  int
	Value Value
}

// Snapshot is the saved state of a paused program: the variables in scope at
// the site where it paused and the result that site received.
type Snapshot struct {
	Hash    string
	Started bool
	Kind    Kind
	Label   string
	Nth     int
	Same    int
	Vars    []Saved
	Result  Value
}

// Snapshot saves the program state. It is valid before the first Run and
// between Resume and the next Run.
func (m *VM) Snapshot() Snapshot {
	switch m.state {
	case fresh:
		return Snapshot{Hash: m.p.hash}
	case resumed:
		s := m.p.Sites[m.site]
		slots := m.frames[0].slots
		vars := make([]Saved, len(s.Scope))
		for i, v := range s.Scope {
			vars[i] = Saved{Name: v.Name, Slot: v.Slot, Value: slots[v.Slot]}
		}
		return Snapshot{Hash: m.p.hash, Started: true, Kind: s.Kind, Label: s.Label, Nth: s.Nth, Same: s.Same,
			Vars: vars, Result: m.stack[len(m.stack)-1]}
	}
	panic("lang: Snapshot is valid only before the first Run or between Resume and Run")
}

// Restore rebuilds a VM from a snapshot. With pin, the program must be the
// one the snapshot was taken from. Without pin, the snapshot's site is found
// in p by kind, label and position, and variables are restored by name.
// Every error is a refusal made before anything runs.
func Restore(p *Program, s Snapshot, pin bool, args ...Value) (*VM, error) {
	if pin && s.Hash != p.hash {
		return nil, errors.New("the code is not the code the snapshot was taken from")
	}
	if !s.Started {
		return New(p, args...)
	}
	var cands []int
	for i, site := range p.Sites {
		if site.Kind == s.Kind && site.Label == s.Label {
			cands = append(cands, i)
		}
	}
	if len(cands) == 0 {
		return nil, fmt.Errorf("the new code has no %s %q", s.Kind, s.Label)
	}
	if len(cands) != s.Same || s.Nth >= len(cands) {
		return nil, fmt.Errorf("cannot tell which %s %q to resume at: %d before, %d now", s.Kind, s.Label, s.Same, len(cands))
	}
	at := cands[s.Nth]
	site := p.Sites[at]
	slots := make([]Value, p.funcs[p.entry].slots)
	if pin {
		for _, v := range s.Vars {
			if v.Slot < 0 || v.Slot >= len(slots) {
				return nil, fmt.Errorf("the snapshot uses slot %d, which the code does not have", v.Slot)
			}
			slots[v.Slot] = v.Value
		}
	} else {
		saved := make(map[string]Value, len(s.Vars))
		for _, v := range s.Vars {
			saved[v.Name] = v.Value
		}
		for _, v := range site.Scope {
			x, ok := saved[v.Name]
			if !ok {
				return nil, fmt.Errorf("the snapshot has no value for %q", v.Name)
			}
			slots[v.Slot] = x
		}
	}
	return &VM{p: p, frames: []frame{{pc: site.PC, slots: slots}}, stack: []Value{s.Result}, state: resumed, site: at}, nil
}

type savedJSON struct {
	Name  string          `json:"name"`
	Slot  int             `json:"slot"`
	Value json.RawMessage `json:"value"`
}

type snapshotJSON struct {
	Hash    string          `json:"hash"`
	Started bool            `json:"started"`
	Kind    Kind            `json:"kind,omitempty"`
	Label   string          `json:"label,omitempty"`
	Nth     int             `json:"nth"`
	Same    int             `json:"same"`
	Vars    []savedJSON     `json:"vars"`
	Result  json.RawMessage `json:"result"`
}

// Encode returns the snapshot as JSON.
func (s Snapshot) Encode() []byte {
	j := snapshotJSON{Hash: s.Hash, Started: s.Started, Kind: s.Kind, Label: s.Label, Nth: s.Nth, Same: s.Same,
		Vars: make([]savedJSON, len(s.Vars)), Result: Encode(s.Result)}
	for i, v := range s.Vars {
		j.Vars[i] = savedJSON{Name: v.Name, Slot: v.Slot, Value: Encode(v.Value)}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(j); err != nil {
		panic(err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// DecodeSnapshot parses a snapshot written by Encode.
func DecodeSnapshot(b []byte) (Snapshot, error) {
	var j snapshotJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return Snapshot{}, err
	}
	s := Snapshot{Hash: j.Hash, Started: j.Started, Kind: j.Kind, Label: j.Label, Nth: j.Nth, Same: j.Same,
		Vars: make([]Saved, len(j.Vars))}
	var err error
	if len(j.Result) > 0 {
		if s.Result, err = DecodeValue(j.Result); err != nil {
			return Snapshot{}, err
		}
	}
	for i, v := range j.Vars {
		s.Vars[i] = Saved{Name: v.Name, Slot: v.Slot}
		if s.Vars[i].Value, err = DecodeValue(v.Value); err != nil {
			return Snapshot{}, err
		}
	}
	return s, nil
}
