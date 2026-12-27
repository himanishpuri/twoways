package sweep

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/himanishpuri/twoways/internal/scenario"
	"github.com/himanishpuri/twoways/internal/world"
)

func exampleDirs(t *testing.T) []string {
	t.Helper()
	dirs, err := filepath.Glob("../../examples/*")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) == 0 {
		t.Fatal("no examples found")
	}
	return dirs
}

func TestMutateStable(t *testing.T) {
	for _, dir := range exampleDirs(t) {
		s, err := scenario.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		first, dropped, err := Mutate(s)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		second, droppedAgain, err := Mutate(s)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		t.Logf("%s: %d edits kept, dropped %+v", s.Name, len(first), dropped)
		if len(first) == 0 {
			t.Errorf("%s: no edits generated", s.Name)
		}
		if dropped != droppedAgain {
			t.Errorf("%s: drop counts differ between runs: %+v and %+v", s.Name, dropped, droppedAgain)
		}
		if len(first) != len(second) {
			t.Fatalf("%s: %d edits then %d", s.Name, len(first), len(second))
		}
		for i := range first {
			a, b := first[i], second[i]
			if a.Name != b.Name || !bytes.Equal(a.Source, b.Source) {
				t.Errorf("%s: edit %d differs between runs: %q and %q", s.Name, i, a.Name, b.Name)
			}
		}
	}
}

func TestMutateFresh(t *testing.T) {
	for _, dir := range exampleDirs(t) {
		s, err := scenario.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		edits, _, err := Mutate(s)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		for _, e := range edits {
			log, res, err := s.Fresh(e.Program)
			if err != nil {
				t.Errorf("%s/%s: fresh run failed: %v", s.Name, e.Name, err)
				continue
			}
			msg, err := s.Judge(world.Effects(log), res)
			if err != nil {
				t.Errorf("%s/%s: %v", s.Name, e.Name, err)
			} else if msg != "" {
				t.Errorf("%s/%s: breaks the rules: %s", s.Name, e.Name, msg)
			}
			if e.Title == "" {
				t.Errorf("%s/%s: no title", s.Name, e.Name)
			}
		}
	}
}

func TestMutateKinds(t *testing.T) {
	kinds := map[string]int{}
	for _, dir := range exampleDirs(t) {
		s, err := scenario.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		edits, _, err := Mutate(s)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		for _, e := range edits {
			kinds[e.Kind]++
		}
	}
	for _, kind := range []string{"move", "delete", "insert-step", "tweak-int", "reverse-loop", "rename-var"} {
		if kinds[kind] == 0 {
			t.Errorf("kind %q produced no kept edits", kind)
		}
	}
}

func TestMutateMoveTitles(t *testing.T) {
	s := tinyScenario(t)
	edits, dropped, err := Mutate(s)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range edits {
		if e.Kind == "move" {
			got = append(got, e.Title)
		}
	}
	want := []string{
		`Move line 5 (step("one", order.id)) before line 7`,
		`Move line 5 (step("one", order.id)) to the end of the block`,
		`Move line 6 (step("two", order.id)) to the end of the block`,
		`Move line 7 (return record{"order": order.id}) before line 5`,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("move titles:\n got %q\nwant %q", got, want)
	}
	if dropped.Duplicate < 2 {
		t.Errorf("Dropped.Duplicate = %d, want at least 2", dropped.Duplicate)
	}
}

func tinyScenario(t *testing.T) *scenario.Scenario {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"scenario.json": `{"title": "Tiny workflow", "input": {"id": "o-1"}}`,
		"workflow.flow": `// Tiny workflow.
package flow

func workflow(order record) record {
	step("one", order.id)
	step("two", order.id)
	return record{"order": order.id}
}
`,
		"check.flow": `// Every tiny run is fine.
package flow

func check(effects list, result record) string {
	return ""
}
`,
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	s, err := scenario.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
