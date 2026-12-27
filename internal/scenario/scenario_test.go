package scenario

import (
	"path/filepath"
	"testing"

	"github.com/himanishpuri/twoways/internal/world"
)

// TestExamplesPassFreshRuns checks that the original workflow and every
// written edit pass their rules when run normally from the start. A failure
// here is a bug in the example, not a finding.
func TestExamplesPassFreshRuns(t *testing.T) {
	dirs, _ := filepath.Glob("../../examples/*")
	if len(dirs) != 3 {
		t.Fatalf("found %d examples", len(dirs))
	}
	for _, dir := range dirs {
		s, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		edits, err := s.Edits()
		if err != nil {
			t.Fatal(err)
		}
		if len(edits) < 4 {
			t.Errorf("%s: only %d edits", s.Name, len(edits))
		}
		programs := map[string]Edit{"(original)": {Name: "(original)", Program: s.V1}}
		for _, e := range edits {
			if e.Title == "" {
				t.Errorf("%s/%s has no title", s.Name, e.Name)
			}
			programs[e.Name] = e
		}
		for name, e := range programs {
			log, res, err := s.Fresh(e.Program)
			if err != nil {
				t.Errorf("%s/%s: %v", s.Name, name, err)
				continue
			}
			msg, err := s.Judge(world.Effects(log), res)
			if err != nil || msg != "" {
				t.Errorf("%s/%s: %q %v", s.Name, name, msg, err)
			}
		}
	}
}
