package report

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/scenario"
	"github.com/himanishpuri/twoways/internal/sweep"
)

var testPauses = []sweep.Pause{
	{Events: 0},
	{Events: 0, InDoubt: true},
	{Events: 1},
	{Events: 1, InDoubt: true},
}

var testCalls = []string{`stock.reserve("o-1001")`, `payments.charge("o-1001",100)`}

var testVerdicts = []sweep.Verdict{sweep.OK, sweep.Wrong, sweep.Refused, sweep.Failed}

func testEdit(name, title, kind string) scenario.Edit {
	return scenario.Edit{
		Name:   name,
		Title:  title,
		Kind:   kind,
		Source: []byte("func workflow() {\n\tstep(\"audit.note\", 1)\n}\n"),
	}
}

func testRow(e scenario.Edit, n int) sweep.Row {
	cells := make([][]sweep.Cell, len(engine.Strategies))
	for si := range cells {
		cells[si] = make([]sweep.Cell, n)
		for pi := range n {
			v := testVerdicts[(si+pi+len(e.Name))%len(testVerdicts)]
			cells[si][pi] = sweep.Cell{Verdict: v, Reason: "reason for " + e.Name}
		}
	}
	return sweep.Row{Edit: e, Cells: cells}
}

func testResults() []*sweep.Result {
	checkout := &sweep.Result{
		Scenario: &scenario.Scenario{Name: "checkout", Title: "Retry-proof checkout"},
		Pauses:   testPauses,
		Calls:    testCalls,
		Rows: []sweep.Row{
			testRow(testEdit("charge-after-packing", "Move the charge after packing", "written"), len(testPauses)),
			testRow(testEdit("fraud-check", "Check for fraud before charging", "written"), len(testPauses)),
			testRow(testEdit("move-2", "Moved a statement", "move"), len(testPauses)),
			testRow(testEdit("move-3", "Moved another statement", "move"), len(testPauses)),
		},
		Dropped: sweep.Dropped{Duplicate: 1, Compile: 2, Crash: 3, Rules: 4},
	}
	refunds := &sweep.Result{
		Scenario: &scenario.Scenario{Name: "refunds", Title: "Refund batch"},
		Pauses:   testPauses[:2],
		Calls:    testCalls[:1],
		Rows: []sweep.Row{
			testRow(testEdit("largest-first", "Pay the largest refund first", "written"), 2),
		},
	}
	return []*sweep.Result{checkout, refunds}
}

func TestTextCountsAddUp(t *testing.T) {
	rs := testResults()
	for _, r := range rs {
		written, _ := splitRows(r.Rows)
		for si, got := range counts(written) {
			if got.total() != len(written)*len(r.Pauses) {
				t.Errorf("%s/%s: counted %d cells, want %d", r.Scenario.Name, engine.Strategies[si].Name, got.total(), len(written)*len(r.Pauses))
			}
		}
	}

	var b strings.Builder
	if err := Text(&b, rs, false); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	// The first scenario's first written edit contributes one count cell per
	// verdict, each of the form "count (pct%)".
	written, _ := splitRows(rs[0].Rows)
	t0 := counts(written)[0]
	for _, want := range []string{
		countCell(t0.ok, t0.total()),
		countCell(t0.refused, t0.total()),
		countCell(t0.failed, t0.total()),
		countCell(t0.wrong, t0.total()),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text lacks count %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Error("plain text contains escape codes")
	}
}

func TestTextColour(t *testing.T) {
	var b strings.Builder
	if err := Text(&b, testResults(), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "\x1b[") {
		t.Error("coloured text has no escape codes")
	}
}

func TestHTMLEscapes(t *testing.T) {
	rs := testResults()
	rs[0].Rows[0].Edit.Title = `<script>alert(1)</script>`

	var b bytes.Buffer
	if err := HTML(&b, rs); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	if strings.Contains(out, "<script>alert(1)</script>") {
		t.Error("html contains an unescaped script tag")
	}
	if !strings.Contains(out, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("html does not escape the edit title")
	}
	if strings.Contains(out, "http://") || strings.Contains(out, "https://") {
		t.Error("html refers to an external resource")
	}

	cells := 0
	for _, r := range rs {
		cells += len(r.Rows) * len(engine.Strategies) * len(r.Pauses)
	}
	if got := strings.Count(out, `<button class="cell`); got != cells {
		t.Errorf("html has %d cell buttons, want %d", got, cells)
	}
	if !strings.Contains(out, `data-edit="0" data-strategy="0" data-pause="0"`) {
		t.Error("html cells lack their data attributes")
	}
}

func TestJSONRoundTrip(t *testing.T) {
	rs := testResults()
	var b bytes.Buffer
	if err := JSON(&b, rs); err != nil {
		t.Fatal(err)
	}
	var got jsonOut
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, b.String())
	}
	if want := buildJSON(rs); !reflect.DeepEqual(got, want) {
		t.Errorf("round trip differs:\ngot  %#v\nwant %#v", got, want)
	}
	if !strings.Contains(b.String(), `"verdict":"`) {
		t.Error("json lacks verdict fields")
	}
}

func TestPauseWords(t *testing.T) {
	cases := []struct {
		pause sweep.Pause
		want  string
	}{
		{sweep.Pause{Events: 0}, "paused before anything happened"},
		{sweep.Pause{Events: 1}, `paused after event 1, stock.reserve("o-1001"), was saved`},
		{sweep.Pause{Events: 1, InDoubt: true}, `payments.charge("o-1001",100) reached the world but was not saved`},
	}
	for _, c := range cases {
		if got := pauseWords(testCalls, c.pause); got != c.want {
			t.Errorf("pauseWords(%v) = %q, want %q", c.pause, got, c.want)
		}
	}
}
