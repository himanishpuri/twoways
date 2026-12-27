package lang

import (
	"strings"
	"testing"
)

func mustDecode(t *testing.T, s string) Value {
	t.Helper()
	v, err := DecodeValue([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// reply answers every yield with its label plus its first argument.
func reply(y *Yield) Value {
	if y.Kind == Wait {
		return true
	}
	if len(y.Args) > 0 {
		return y.Label + ":" + string(Encode(y.Args[0]))
	}
	return y.Label
}

// finish runs m to the end, answering yields with reply, and returns the
// calls it made and the result.
func finish(t *testing.T, m *VM) ([]string, Value) {
	t.Helper()
	var calls []string
	for {
		y, res, err := m.Run()
		if err != nil {
			t.Fatal(err)
		}
		if y == nil {
			return calls, res
		}
		calls = append(calls, FormatCall(y.Label, y.Args))
		m.Resume(reply(y))
	}
}

func compileRun(t *testing.T, body string, args ...Value) (Value, error) {
	t.Helper()
	p, err := Compile("t.flow", []byte("package flow\n"+body), "workflow")
	if err != nil {
		return nil, err
	}
	m, err := New(p, args...)
	if err != nil {
		return nil, err
	}
	for {
		y, res, err := m.Run()
		if err != nil || y == nil {
			return res, err
		}
		m.Resume(reply(y))
	}
}

func TestEval(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"arithmetic", `func workflow() int { return (7 + 3) * 4 / 3 % 7 - -2 }`, `8`},
		{"strings", `func workflow() any { return list{"a" + "b", "a" < "b", len("héllo"), str(list{1, "x"}), str("y")} }`, `["ab",true,6,"[1,\"x\"]","y"]`},
		{"short circuit", `func workflow() any {
	xs := list{}
	ok := len(xs) > 0 && xs[0] == 1
	ok2 := len(xs) == 0 || xs[5] == 1
	return list{ok, ok2, !ok}
}`, `[false,true,true]`},
		{"deep equality", `func workflow() any {
	return list{record{"a": list{1, 2}} == record{"a": list{1, 2}}, list{1} != list{"1"}, nil == nil}
}`, `[true,true,true]`},
		{"loops", `func workflow() any {
	out := list{}
	for i := 0; i < 5; i++ {
		if i == 1 {
			continue
		}
		for j, x := range (list{10, 20, 30}) {
			if j == 2 {
				break
			}
			out = append(out, i*100+x)
		}
		if i == 3 {
			break
		}
	}
	n := 0
	for n < 3 {
		n++
	}
	for range (list{1, 2}) {
		n += 10
	}
	return append(out, n)
}`, `[10,20,210,220,310,320,23]`},
		{"helpers and recursion", `func fib(n int) int {
	if n < 2 {
		return n
	}
	return fib(n-1) + fib(n-2)
}
func pick(r record, k string) any { return r.x + k }
func nothing() {}
func workflow() any { return list{fib(15), pick(record{"x": "a"}, "b"), nothing()} }`, `[610,"ab",null]`},
		{"else if", `func grade(n int) string {
	if n > 90 {
		return "a"
	} else if n > 50 {
		return "b"
	} else {
		return "c"
	}
}
func workflow() any { return list{grade(95), grade(60), grade(1)} }`, `["a","b","c"]`},
		{"values never change", `func workflow() any {
	a := list{1}
	b := append(a, 2)
	c := append(a, 3)
	return list{a, b, c}
}`, `[[1],[1,2],[1,3]]`},
		{"sibling scopes reuse names", `func workflow() int {
	n := 0
	for _, x := range (list{1, 2}) {
		n += x
	}
	for _, x := range (list{3}) {
		n += x
	}
	if true {
		y := 1
		n += y
	} else {
		y := 2
		n += y
	}
	return n
}`, `7`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := compileRun(t, tt.src)
			if err != nil {
				t.Fatal(err)
			}
			if s := string(Encode(got)); s != tt.want {
				t.Errorf("got %s, want %s", s, tt.want)
			}
		})
	}
}

func TestCompileErrors(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"import", "import \"fmt\"\nfunc workflow() {}", "t.flow:2:1: imports are not supported"},
		{"type", "type T int\nfunc workflow() {}", "t.flow:2:1: type declarations are not supported"},
		{"package var", "var x = 1\nfunc workflow() {}", "t.flow:2:1: package-level var declarations are not supported"},
		{"closure", "func workflow() {\n\tf := func() {}\n}", "t.flow:3:7: closures are not supported"},
		{"goroutine", "func h() {}\nfunc workflow() {\n\tgo h()\n}", "t.flow:4:2: goroutines are not supported"},
		{"defer", "func h() {}\nfunc workflow() {\n\tdefer h()\n}", "t.flow:4:2: defer is not supported"},
		{"map", "func workflow() {\n\tm := map[string]int{}\n}", "t.flow:3:7: maps are not supported; use record"},
		{"float", "func workflow() {\n\tx := 1.5\n}", "t.flow:3:7: only whole numbers are supported"},
		{"label", "func workflow() {\nL:\n\tfor {\n\t}\n}", "t.flow:3:1: labels are not supported"},
		{"switch", "func workflow() {\n\tswitch {\n\t}\n}", "t.flow:3:2: switch is not supported; use if and else"},
		{"var decl", "func workflow() {\n\tvar x int\n}", "t.flow:3:2: use := instead of declarations"},
		{"method", "func (r record) m() {}\nfunc workflow() {}", "t.flow:2:1: methods are not supported"},
		{"bad type", "func workflow(x float64) {}", "t.flow:2:17: types must be one of int, string, bool, list, record or any"},
		{"field assignment", "func workflow(r record) {\n\tr.x = 1\n}", "t.flow:3:2: only plain variables can be assigned; values never change in place"},
		{"multi assign", "func workflow() {\n\ta, b := 1, 2\n}", "t.flow:3:2: assign one value at a time"},
		{"package call", "func workflow() {\n\tfmt.Println(1)\n}", "t.flow:3:2: packages and methods are not available"},
		{"shadowing", "func workflow(x int) {\n\tif true {\n\t\tx := 2\n\t}\n}", "t.flow:4:3: x is already declared; shadowing is not allowed"},
		{"redeclare", "func workflow() {\n\tx := 1\n\tx := 2\n}", "t.flow:4:2: x is already declared; shadowing is not allowed"},
		{"declare builtin", "func workflow() {\n\tlen := 1\n}", "t.flow:3:2: len is a built-in name and cannot be declared"},
		{"declare type", "func workflow() {\n\trecord := 1\n}", "t.flow:3:2: record is a built-in name and cannot be declared"},
		{"undefined", "func workflow() {\n\tx = 1\n}", "t.flow:3:2: undefined: x"},
		{"step in expression", "func workflow() {\n\tx := 1 + step(\"a\")\n}", "t.flow:3:11: step can only be a whole statement or the whole right side of an assignment"},
		{"step in helper", "func h() {\n\tstep(\"a\")\n}\nfunc workflow() {}", "t.flow:3:2: step can only be used in func workflow"},
		{"step label", "func workflow(x string) {\n\twait(x)\n}", "t.flow:3:7: the first argument of wait must be a string literal"},
		{"break outside loop", "func workflow() {\n\tbreak\n}", "t.flow:3:2: break is not inside a loop"},
		{"conversion", "func workflow() {\n\tx := int(1)\n}", "t.flow:3:7: type conversions are not supported"},
		{"arity", "func h(a int) {}\nfunc workflow() {\n\th()\n}", "t.flow:4:2: h takes 1 argument(s), got 0"},
		{"unused value", "func workflow() {\n\t1\n}", "t.flow:3:2: this value is not used"},
		{"duplicate key", "func workflow() {\n\tx := record{\"a\": 1, \"a\": 2}\n}", "t.flow:3:22: duplicate key \"a\""},
		{"no entry", "func other() {}", "t.flow: no func workflow"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := compileRun(t, tt.src)
			if err == nil || err.Error() != tt.want {
				t.Errorf("got %v\nwant %s", err, tt.want)
			}
		})
	}
}

func TestRuntimeErrors(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"divide by zero", "func workflow(n int) int {\n\treturn 10 / n\n}", "t.flow:3: division by zero"},
		{"bad field", "func workflow(n int) any {\n\tr := record{\"a\": 1}\n\treturn r.b\n}", "t.flow:4: record has no field b"},
		{"field of int", "func workflow(n int) any {\n\treturn n.b\n}", "t.flow:3: cannot read field b of int"},
		{"bad index", "func workflow(n int) any {\n\treturn list{1}[n+3]\n}", "t.flow:3: index 3 out of range (length 1)"},
		{"mixed add", "func workflow(n int) any {\n\treturn n + \"x\"\n}", "t.flow:3: cannot use + with int and string"},
		{"non-bool condition", "func workflow(n int) {\n\tif n {\n\t}\n}", "t.flow:3: condition is int, not bool"},
		{"range over int", "func workflow(n int) {\n\tfor range n {\n\t}\n}", "t.flow:3: cannot range over int"},
		{"fuel", "func workflow(n int) {\n\tfor {\n\t}\n}", "t.flow:3: ran too long without a step or wait"},
		{"deep recursion", "func f(n int) int {\n\treturn f(n)\n}\nfunc workflow(n int) int {\n\treturn f(n)\n}", "t.flow:3: too many nested calls"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := compileRun(t, tt.src, int64(0))
			if err == nil || err.Error() != tt.want {
				t.Errorf("got %v\nwant %s", err, tt.want)
			}
		})
	}
}

func TestFuelResetsAtEachYield(t *testing.T) {
	_, err := compileRun(t, `func workflow() {
	for i := 0; i < 5; i++ {
		for j := 0; j < 100000; j++ {
		}
		step("tick")
	}
}`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestValues(t *testing.T) {
	v := mustDecode(t, `{"b":[1,"x<y",true,null],"a":{"z":-3}}`)
	if got := string(Encode(v)); got != `{"a":{"z":-3},"b":[1,"x<y",true,null]}` {
		t.Errorf("Encode = %s", got)
	}
	for _, bad := range []string{`1.5`, `1e3`, `99999999999999999999`, `{} {}`, `[1`} {
		if _, err := DecodeValue([]byte(bad)); err == nil {
			t.Errorf("DecodeValue(%s) succeeded", bad)
		}
	}
	if got := FormatCall("payments.charge", []Value{"o-1001", int64(100)}); got != `payments.charge("o-1001",100)` {
		t.Errorf("FormatCall = %s", got)
	}
	if !Equal(mustDecode(t, `{"a":[1]}`), map[string]any{"a": []any{int64(1)}}) || Equal(int64(1), "1") {
		t.Error("Equal is wrong")
	}
}

func TestHashIgnoresNamesAndLayout(t *testing.T) {
	a := "package flow\nfunc workflow(order record) any {\n\ttotal := order.n\n\tstep(\"x\", total)\n\treturn total\n}\n"
	b := "package flow\n\n// renamed\nfunc workflow(o record) any {\n\n\tsum := o.n // comment\n\tstep(\"x\", sum)\n\treturn sum\n}\n"
	c := strings.Replace(a, `"x"`, `"y"`, 1)
	pa, _ := Compile("a.flow", []byte(a), "workflow")
	pb, _ := Compile("b.flow", []byte(b), "workflow")
	pc, _ := Compile("c.flow", []byte(c), "workflow")
	if pa.Hash() != pb.Hash() {
		t.Error("renaming changed the hash")
	}
	if pa.Hash() == pc.Hash() {
		t.Error("changing a label did not change the hash")
	}
}

const nested = `package flow

func double(n int) int { return n * 2 }

func workflow(order record) record {
	total := 0
	notes := list{}
	for i, box := range order.boxes {
		if len(box) == 0 {
			continue
		}
		for _, item := range box {
			if item < 0 {
				break
			}
			ok := wait("check.item", i, item)
			if ok {
				total += double(item)
			}
			note := step("note.add", item)
			notes = append(notes, note)
		}
		step("box.done", i, total)
	}
	paid := step("payments.charge", order.id, total)
	return record{"total": total, "notes": notes, "paid": paid}
}
`

// TestSnapshotEverywhere pauses at every yield, saves the state through
// JSON, restores it and checks that the rest of the run is unchanged.
func TestSnapshotEverywhere(t *testing.T) {
	p, err := Compile("nested.flow", []byte(nested), "workflow")
	if err != nil {
		t.Fatal(err)
	}
	input := mustDecode(t, `{"id":"o-1","boxes":[[1,2],[],[3,-1,4],[5]]}`)
	m, _ := New(p, input)
	wantCalls, wantResult := finish(t, m)
	if len(wantCalls) != 12 {
		t.Fatalf("got %d calls: %v", len(wantCalls), wantCalls)
	}
	for k := 0; k <= len(wantCalls); k++ {
		for _, pin := range []bool{true, false} {
			m, _ := New(p, input)
			snap := m.Snapshot()
			for i := 0; i < k; i++ {
				y, _, err := m.Run()
				if err != nil {
					t.Fatal(err)
				}
				m.Resume(reply(y))
				snap = m.Snapshot()
			}
			decoded, err := DecodeSnapshot(snap.Encode())
			if err != nil {
				t.Fatal(err)
			}
			r, err := Restore(p, decoded, pin, input)
			if err != nil {
				t.Fatalf("k=%d pin=%v: %v", k, pin, err)
			}
			calls, result := finish(t, r)
			if got, want := strings.Join(calls, " "), strings.Join(wantCalls[k:], " "); got != want {
				t.Errorf("k=%d pin=%v: calls\n%s\nwant\n%s", k, pin, got, want)
			}
			if !Equal(result, wantResult) {
				t.Errorf("k=%d pin=%v: result %s, want %s", k, pin, Encode(result), Encode(wantResult))
			}
		}
	}
}

func TestRestoreRefusals(t *testing.T) {
	src := "package flow\nfunc workflow(id string) {\n\tcar := step(\"car.hold\", id)\n\twait(\"ok\", car)\n\twait(\"ok\", car)\n}\n"
	p, _ := Compile("a.flow", []byte(src), "workflow")
	m, _ := New(p, "x")
	y, _, _ := m.Run()
	m.Resume(reply(y))
	y, _, _ = m.Run()
	m.Resume(reply(y))
	snap := m.Snapshot() // after the first wait "ok"
	edits := []struct{ name, src, want string }{
		{"missing site", strings.ReplaceAll(src, `"ok"`, `"fine"`), `the new code has no wait "ok"`},
		{"ambiguous", strings.Replace(src, "\twait(\"ok\", car)\n", "\twait(\"ok\", car)\n\twait(\"ok\", car)\n", 1), `cannot tell which wait "ok" to resume at: 2 before, 3 now`},
		{"missing variable", strings.ReplaceAll(src, "car", "vehicle"), `the snapshot has no value for "vehicle"`},
	}
	for _, e := range edits {
		p2, err := Compile("b.flow", []byte(e.src), "workflow")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(p2, snap, false); err == nil || err.Error() != e.want {
			t.Errorf("%s: got %v, want %s", e.name, err, e.want)
		}
		if _, err := Restore(p2, snap, true); err == nil {
			t.Errorf("%s: pinned restore of changed code succeeded", e.name)
		}
	}
}
