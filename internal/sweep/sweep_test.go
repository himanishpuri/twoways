package sweep

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/scenario"
	"github.com/himanishpuri/twoways/internal/world"
)

func load(t *testing.T, name string) *scenario.Scenario {
	t.Helper()
	s, err := scenario.Load(filepath.Join("../../examples", name))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sweepAll(t *testing.T, s *scenario.Scenario, generated bool) *Result {
	t.Helper()
	edits, err := s.Edits()
	if err != nil {
		t.Fatal(err)
	}
	if generated {
		more, _, err := Mutate(s)
		if err != nil {
			t.Fatal(err)
		}
		edits = append(edits, more...)
	}
	r, err := Sweep(s, edits)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func pauseIndex(t *testing.T, r *Result, at string) int {
	t.Helper()
	for i, p := range r.Pauses {
		if p.String() == at {
			return i
		}
	}
	t.Fatalf("%s has no pause %s", r.Scenario.Name, at)
	return 0
}

// TestAnchors pins verdicts that follow from the rules by hand.
func TestAnchors(t *testing.T) {
	anchors := []struct {
		edit, at string
		want     [5]Verdict // in engine.Strategies order
	}{
		{"checkout/charge-after-packing", "1*", [5]Verdict{Wrong, Wrong, Refused, Wrong, Refused}},
		{"checkout/charge-after-packing", "3", [5]Verdict{Refused, Refused, Refused, Wrong, Refused}},
		{"checkout/ten-percent-off", "1*", [5]Verdict{Failed, Failed, Refused, OK, Refused}},
		{"checkout/ten-percent-off", "3", [5]Verdict{Wrong, Refused, Refused, OK, Refused}},
		{"checkout/receipt-before-shipping", "4", [5]Verdict{Refused, Refused, Refused, Wrong, Refused}},
		{"refunds/largest-first", "1", [5]Verdict{Wrong, Refused, Refused, OK, Refused}},
		{"refunds/approve-all-first", "1*", [5]Verdict{Wrong, Wrong, Refused, Refused, Refused}},
		{"trip/cancel-flight-first", "4", [5]Verdict{Refused, Refused, Refused, Wrong, Refused}},
		{"trip/confirm-first", "0*", [5]Verdict{Wrong, Wrong, Refused, Wrong, Refused}},
		{"trip/confirm-first", "3", [5]Verdict{Refused, Refused, Refused, Wrong, Refused}},
		{"trip/rename-variable", "3", [5]Verdict{OK, OK, OK, Refused, OK}},
	}
	results := map[string]*Result{}
	for _, a := range anchors {
		name, edit, _ := strings.Cut(a.edit, "/")
		r := results[name]
		if r == nil {
			r = sweepAll(t, load(t, name), false)
			results[name] = r
		}
		j := pauseIndex(t, r, a.at)
		found := false
		for _, row := range r.Rows {
			if row.Edit.Name != edit {
				continue
			}
			found = true
			for i, st := range engine.Strategies {
				if c := row.Cells[i][j]; c.Verdict != a.want[i] {
					t.Errorf("%s at %s under %s: %s (%s), want %s", a.edit, a.at, st.Name, c.Verdict, c.Reason, a.want[i])
				}
			}
		}
		if !found {
			t.Errorf("no edit %s", a.edit)
		}
	}
}

func TestExplainTellsTheStory(t *testing.T) {
	s := load(t, "checkout")
	e, err := s.Find("charge-after-packing")
	if err != nil {
		t.Fatal(err)
	}
	st, _ := engine.Find("snapshot-map")
	tr, err := Explain(s, e, Pause{Events: 3}, st)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Before) != 3 || tr.Cell.Verdict != Wrong || tr.Cell.Reason != "customer charged 2 times" {
		t.Fatalf("got %d calls before, %+v", len(tr.Before), tr.Cell)
	}
	charges := 0
	for _, e := range append(tr.Before, tr.After...) {
		if e.Label == "payments.charge" {
			charges++
		}
	}
	if charges != 2 {
		t.Errorf("%d charges", charges)
	}
}

// TestProperties checks rules that must hold for every edit, written or
// generated.
func TestProperties(t *testing.T) {
	for _, name := range []string{"checkout", "refunds", "trip"} {
		s := load(t, name)
		unchanged := scenario.Edit{Name: "unchanged", Kind: "written", Source: s.Source, Program: s.V1}
		r := sweepAll(t, s, true)
		base, err := Sweep(s, []scenario.Edit{unchanged})
		if err != nil {
			t.Fatal(err)
		}
		for i, st := range engine.Strategies {
			for j, c := range base.Rows[0].Cells[i] {
				if c.Verdict != OK || c.Reason != "finished as the new version" {
					t.Errorf("%s unchanged code under %s at %s: %+v", name, st.Name, base.Pauses[j], c)
				}
			}
		}
		b, err := record(s)
		if err != nil {
			t.Fatal(err)
		}
		intent := engine.Strategies[2]
		for _, row := range r.Rows {
			log, res, err := s.Fresh(row.Edit.Program)
			if err != nil {
				t.Fatal(err)
			}
			want := string(lang.Encode(world.Effects(log)))
			for i, st := range engine.Strategies {
				for j, c := range row.Cells[i] {
					if c.Verdict == Wrong && (st.Intent || st.Pin) {
						t.Errorf("%s/%s at %s under %s: wrong: %s", name, row.Edit.Name, r.Pauses[j], st.Name, c.Reason)
					}
					if c.Verdict != OK || st != intent {
						continue
					}
					w, got, err := b.resume(s, row.Edit.Program, st, r.Pauses[j])
					if err != nil {
						t.Fatal(err)
					}
					if string(lang.Encode(w.Effects())) != want || !lang.Equal(got, res) {
						t.Errorf("%s/%s at %s: replay-intent finished differently from a fresh run of the new code", name, row.Edit.Name, r.Pauses[j])
					}
				}
			}
		}
	}
}

func TestDeterministic(t *testing.T) {
	s := load(t, "refunds")
	a := sweepAll(t, s, false)
	b := sweepAll(t, s, false)
	for i := range a.Rows {
		for k := range a.Rows[i].Cells {
			for j := range a.Rows[i].Cells[k] {
				if a.Rows[i].Cells[k][j] != b.Rows[i].Cells[k][j] {
					t.Fatalf("cell %d/%d/%d differs", i, k, j)
				}
			}
		}
	}
}

func TestParsePause(t *testing.T) {
	for _, s := range []string{"0", "3", "3*"} {
		p, err := ParsePause(s)
		if err != nil || p.String() != s {
			t.Errorf("%s: %v %v", s, p, err)
		}
	}
	for _, s := range []string{"", "-1", "x", "3**"} {
		if _, err := ParsePause(s); err == nil {
			t.Errorf("%q parsed", s)
		}
	}
}
