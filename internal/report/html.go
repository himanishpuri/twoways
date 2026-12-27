package report

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"strconv"

	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/sweep"
)

//go:embed report.tmpl.html
var reportSource string

var reportTmpl = template.Must(template.New("report").Parse(reportSource))

type cellView struct {
	Class, Symbol, Label          string
	EditID, StrategyIdx, PauseIdx int
}

type editRow struct {
	Name, Title string
	Cells       []cellView
}

type heatmap struct {
	Name   string
	Pauses []string
	Rows   []editRow
}

type htmlScenario struct {
	Name, Title   string
	Calls         []string
	Pauses        []string
	Written       []*heatmap
	Generated     []*heatmap
	GeneratedEdit int
	Dropped       sweep.Dropped
}

type segment struct {
	Class, Symbol, Pct string
	Count              int
}

type bar struct {
	Name     string
	Total    int
	Segments []segment
	Label    string
}

type htmlData struct {
	Scenarios []*htmlScenario
	Totals    []bar
	Blob      template.JS
}

type blobCell struct {
	Verdict  string `json:"verdict"`
	Reason   string `json:"reason"`
	Pause    string `json:"pause"`
	Strategy string `json:"strategy"`
}

type blobEdit struct {
	ID     int          `json:"id"`
	Title  string       `json:"title"`
	Kind   string       `json:"kind"`
	Source string       `json:"source"`
	Cells  [][]blobCell `json:"cells"`
}

type blobData struct {
	Edits []blobEdit `json:"edits"`
}

func heatRow(r sweep.Row, id, si int, pauses, words []string) editRow {
	er := editRow{Name: r.Edit.Name, Title: r.Edit.Title}
	name := engine.Strategies[si].Name
	for pi := range pauses {
		var c sweep.Cell
		if si < len(r.Cells) && pi < len(r.Cells[si]) {
			c = r.Cells[si][pi]
		}
		er.Cells = append(er.Cells, cellView{
			Class:       string(c.Verdict),
			Symbol:      symbol(c.Verdict),
			Label:       fmt.Sprintf("%s, %s, %s: %s", r.Edit.Name, words[pi], name, c.Verdict),
			EditID:      id,
			StrategyIdx: si,
			PauseIdx:    pi,
		})
	}
	return er
}

func heatmapFor(name string, pauses []string, rows []sweep.Row, idx []int, ids map[int]int, si int, words []string) *heatmap {
	hm := &heatmap{Name: name, Pauses: pauses}
	for _, i := range idx {
		hm.Rows = append(hm.Rows, heatRow(rows[i], ids[i], si, pauses, words))
	}
	return hm
}

func pctText(n, total int) string {
	return strconv.FormatFloat(pct(n, total), 'f', 1, 64)
}

func segments(t tally) []segment {
	out := []segment{
		{Class: "ok", Symbol: "✓", Count: t.ok, Pct: pctText(t.ok, t.total())},
		{Class: "refused", Symbol: "–", Count: t.refused, Pct: pctText(t.refused, t.total())},
		{Class: "failed", Symbol: "!", Count: t.failed, Pct: pctText(t.failed, t.total())},
		{Class: "wrong", Symbol: "✗", Count: t.wrong, Pct: pctText(t.wrong, t.total())},
	}
	kept := out[:0]
	for _, s := range out {
		if s.Count > 0 {
			kept = append(kept, s)
		}
	}
	return kept
}

func buildHTML(rs []*sweep.Result) (*htmlData, error) {
	d := &htmlData{}
	blob := blobData{}
	nextID := 0
	totals := make([]tally, len(engine.Strategies))

	for _, r := range rs {
		pauses := make([]string, len(r.Pauses))
		words := make([]string, len(r.Pauses))
		for i, p := range r.Pauses {
			pauses[i] = p.String()
			words[i] = pauseWords(r.Calls, p)
		}
		sc := &htmlScenario{Name: r.Scenario.Name, Title: r.Scenario.Title, Calls: r.Calls, Pauses: pauses, Dropped: r.Dropped}
		ids := make(map[int]int, len(r.Rows))
		var written, generated []int
		for i, row := range r.Rows {
			id := nextID
			nextID++
			ids[i] = id
			if row.Edit.Kind == "written" {
				written = append(written, i)
			} else {
				generated = append(generated, i)
			}
			be := blobEdit{ID: id, Title: row.Edit.Title, Kind: row.Edit.Kind, Source: string(row.Edit.Source)}
			be.Cells = make([][]blobCell, len(engine.Strategies))
			for si := range engine.Strategies {
				be.Cells[si] = make([]blobCell, len(pauses))
				for pi := range pauses {
					var c sweep.Cell
					if si < len(row.Cells) && pi < len(row.Cells[si]) {
						c = row.Cells[si][pi]
						totals[si].add(c.Verdict)
					}
					be.Cells[si][pi] = blobCell{
						Verdict:  string(c.Verdict),
						Reason:   c.Reason,
						Pause:    words[pi],
						Strategy: engine.Strategies[si].Name,
					}
				}
			}
			blob.Edits = append(blob.Edits, be)
		}
		for si, st := range engine.Strategies {
			sc.Written = append(sc.Written, heatmapFor(st.Name, pauses, r.Rows, written, ids, si, words))
			if len(generated) > 0 {
				sc.Generated = append(sc.Generated, heatmapFor(st.Name, pauses, r.Rows, generated, ids, si, words))
			}
		}
		sc.GeneratedEdit = len(generated)
		d.Scenarios = append(d.Scenarios, sc)
	}

	for si, st := range engine.Strategies {
		t := totals[si]
		d.Totals = append(d.Totals, bar{
			Name:     st.Name,
			Total:    t.total(),
			Segments: segments(t),
			Label:    fmt.Sprintf("%s: ok %d, refused %d, failed %d, wrong %d", st.Name, t.ok, t.refused, t.failed, t.wrong),
		})
	}

	b, err := json.Marshal(blob)
	if err != nil {
		return nil, err
	}
	d.Blob = template.JS(b)
	return d, nil
}

// HTML writes one self-contained page: totals bars, then per scenario one
// heatmap per strategy, with a panel describing the clicked cell.
func HTML(w io.Writer, rs []*sweep.Result) error {
	d, err := buildHTML(rs)
	if err != nil {
		return err
	}
	return reportTmpl.Execute(w, d)
}

type jsonCell struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

type jsonEdit struct {
	Name  string                `json:"name"`
	Title string                `json:"title"`
	Kind  string                `json:"kind"`
	Cells map[string][]jsonCell `json:"cells"`
}

type jsonDropped struct {
	Duplicate int `json:"duplicate"`
	Compile   int `json:"compile"`
	Crash     int `json:"crash"`
	Rules     int `json:"rules"`
}

type jsonScenario struct {
	Name       string      `json:"name"`
	Title      string      `json:"title"`
	Pauses     []string    `json:"pauses"`
	Strategies []string    `json:"strategies"`
	Dropped    jsonDropped `json:"dropped"`
	Edits      []jsonEdit  `json:"edits"`
}

type jsonOut struct {
	Scenarios []jsonScenario `json:"scenarios"`
}

func buildJSON(rs []*sweep.Result) jsonOut {
	names := make([]string, len(engine.Strategies))
	for i, st := range engine.Strategies {
		names[i] = st.Name
	}
	out := jsonOut{Scenarios: make([]jsonScenario, 0, len(rs))}
	for _, r := range rs {
		sc := jsonScenario{
			Name:       r.Scenario.Name,
			Title:      r.Scenario.Title,
			Pauses:     make([]string, len(r.Pauses)),
			Strategies: names,
			Dropped: jsonDropped{
				Duplicate: r.Dropped.Duplicate,
				Compile:   r.Dropped.Compile,
				Crash:     r.Dropped.Crash,
				Rules:     r.Dropped.Rules,
			},
			Edits: make([]jsonEdit, 0, len(r.Rows)),
		}
		for i, p := range r.Pauses {
			sc.Pauses[i] = p.String()
		}
		for _, row := range r.Rows {
			e := jsonEdit{Name: row.Edit.Name, Title: row.Edit.Title, Kind: row.Edit.Kind, Cells: map[string][]jsonCell{}}
			for si, st := range engine.Strategies {
				cells := make([]jsonCell, 0, len(r.Pauses))
				for pi := range r.Pauses {
					var c sweep.Cell
					if si < len(row.Cells) && pi < len(row.Cells[si]) {
						c = row.Cells[si][pi]
					}
					cells = append(cells, jsonCell{Verdict: string(c.Verdict), Reason: c.Reason})
				}
				e.Cells[st.Name] = cells
			}
			sc.Edits = append(sc.Edits, e)
		}
		out.Scenarios = append(out.Scenarios, sc)
	}
	return out
}

// JSON writes the sweeps as one machine-readable object.
func JSON(w io.Writer, rs []*sweep.Result) error {
	b, err := json.Marshal(buildJSON(rs))
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}
