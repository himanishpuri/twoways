// Package report prints the outcome of sweeps as text, HTML or JSON.
package report

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/sweep"
)

const reset = "\x1b[0m"

// symbol is the mark shown for a verdict.
func symbol(v sweep.Verdict) string {
	switch v {
	case sweep.OK:
		return "✓"
	case sweep.Refused:
		return "–"
	case sweep.Failed:
		return "!"
	case sweep.Wrong:
		return "✗"
	}
	return "?"
}

// ansi is the terminal colour for a verdict, or none.
func ansi(v sweep.Verdict) string {
	switch v {
	case sweep.OK:
		return "\x1b[32m"
	case sweep.Refused:
		return "\x1b[90m"
	case sweep.Failed:
		return "\x1b[33m"
	case sweep.Wrong:
		return "\x1b[31m"
	}
	return ""
}

var verdicts = []sweep.Verdict{sweep.OK, sweep.Refused, sweep.Failed, sweep.Wrong}

func verdictAt(col int) sweep.Verdict {
	if col >= 1 && col <= len(verdicts) {
		return verdicts[col-1]
	}
	return ""
}

// tally counts cells by verdict for one strategy.
type tally struct {
	ok, refused, failed, wrong int
}

func (t *tally) add(v sweep.Verdict) {
	switch v {
	case sweep.OK:
		t.ok++
	case sweep.Refused:
		t.refused++
	case sweep.Failed:
		t.failed++
	case sweep.Wrong:
		t.wrong++
	}
}

func (t tally) total() int { return t.ok + t.refused + t.failed + t.wrong }

// counts returns one tally per strategy over rows.
func counts(rows []sweep.Row) []tally {
	t := make([]tally, len(engine.Strategies))
	for _, r := range rows {
		for si, row := range r.Cells {
			if si >= len(t) {
				break
			}
			for _, c := range row {
				t[si].add(c.Verdict)
			}
		}
	}
	return t
}

// table is a grid of plain strings with an aligned header.
type table struct {
	header []string
	rows   [][]string
}

// write prints the table with columns padded to their widest cell. colour,
// when non-nil, decorates a padded cell; widths are measured before it runs.
func (t table) write(b *strings.Builder, colour func(header bool, col int, s string) string) {
	widths := make([]int, len(t.header))
	for _, row := range append([][]string{t.header}, t.rows...) {
		for c, s := range row {
			if n := utf8.RuneCountInString(s); n > widths[c] {
				widths[c] = n
			}
		}
	}
	for ri, row := range append([][]string{t.header}, t.rows...) {
		header := ri == 0
		for c, s := range row {
			if c > 0 {
				b.WriteString("  ")
			}
			if c < len(row)-1 {
				if n := widths[c] - utf8.RuneCountInString(s); n > 0 {
					s += strings.Repeat(" ", n)
				}
			}
			if colour != nil {
				s = colour(header, c, s)
			}
			b.WriteString(s)
		}
		b.WriteByte('\n')
	}
}

func pct(n, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(n) / float64(total)
}

func countCell(n, total int) string {
	return fmt.Sprintf("%d (%.1f%%)", n, pct(n, total))
}

func countTable(b *strings.Builder, rows []sweep.Row, colour bool) {
	t := counts(rows)
	tbl := table{header: []string{"strategy", "ok", "refused", "failed", "wrong"}}
	for i, st := range engine.Strategies {
		c := t[i]
		tbl.rows = append(tbl.rows, []string{
			st.Name,
			countCell(c.ok, c.total()),
			countCell(c.refused, c.total()),
			countCell(c.failed, c.total()),
			countCell(c.wrong, c.total()),
		})
	}
	tbl.write(b, func(header bool, col int, s string) string {
		if !colour || !header || col == 0 {
			return s
		}
		if a := ansi(verdictAt(col)); a != "" {
			return a + s + reset
		}
		return s
	})
}

func gridTable(b *strings.Builder, r sweep.Row, pauses []sweep.Pause, colour bool) {
	tbl := table{header: []string{"strategy"}}
	for _, p := range pauses {
		tbl.header = append(tbl.header, p.String())
	}
	for si, st := range engine.Strategies {
		cells := []string{st.Name}
		for _, c := range r.Cells[si] {
			cells = append(cells, symbol(c.Verdict))
		}
		tbl.rows = append(tbl.rows, cells)
	}
	tbl.write(b, func(header bool, col int, s string) string {
		if !colour || header || col == 0 {
			return s
		}
		for _, v := range verdicts {
			if strings.HasPrefix(strings.TrimSpace(s), symbol(v)) {
				return ansi(v) + s + reset
			}
		}
		return s
	})
}

func splitRows(rows []sweep.Row) (written, generated []sweep.Row) {
	for _, r := range rows {
		if r.Edit.Kind == "written" {
			written = append(written, r)
		} else {
			generated = append(generated, r)
		}
	}
	return written, generated
}

// Text prints per scenario a counts table for written edits and one for
// generated edits, a grid per written edit, and a final total.
func Text(w io.Writer, rs []*sweep.Result, colour bool) error {
	var b strings.Builder
	for i, v := range verdicts {
		mark := symbol(v)
		if colour {
			mark = ansi(v) + mark + reset
		}
		if i > 0 {
			b.WriteString("   ")
		}
		fmt.Fprintf(&b, "%s %s", mark, v)
	}
	b.WriteString("\n\n")
	for _, r := range rs {
		fmt.Fprintf(&b, "== %s: %s\n", r.Scenario.Name, r.Scenario.Title)
		written, generated := splitRows(r.Rows)
		if len(written) > 0 {
			fmt.Fprintf(&b, "\n%d written edits x %d pause points\n", len(written), len(r.Pauses))
			countTable(&b, written, colour)
			for _, row := range written {
				fmt.Fprintf(&b, "\n%s: %s\n", row.Edit.Name, row.Edit.Title)
				gridTable(&b, row, r.Pauses, colour)
			}
		}
		if len(generated) > 0 {
			fmt.Fprintf(&b, "\n%d generated edits x %d pause points\n", len(generated), len(r.Pauses))
			countTable(&b, generated, colour)
		}
		b.WriteByte('\n')
	}
	var all []sweep.Row
	for _, r := range rs {
		all = append(all, r.Rows...)
	}
	if len(all) > 0 && len(rs) > 1 {
		fmt.Fprintf(&b, "== total: %d scenarios, %d edits\n", len(rs), len(all))
		countTable(&b, all, colour)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// pauseWords says in plain words where the old code stopped.
func pauseWords(calls []string, p sweep.Pause) string {
	if p.InDoubt {
		if p.Events < len(calls) {
			return calls[p.Events] + " reached the world but was not saved"
		}
		return "a step reached the world but was not saved"
	}
	switch {
	case p.Events == 0:
		return "paused before anything happened"
	case p.Events <= len(calls):
		return "paused after event " + strconv.Itoa(p.Events) + ", " + calls[p.Events-1] + ", was saved"
	default:
		return "paused after event " + strconv.Itoa(p.Events)
	}
}
