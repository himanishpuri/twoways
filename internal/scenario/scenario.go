// Package scenario loads an example: a workflow, the rules its outside
// effects must follow, its input and the edits to try on it.
package scenario

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/world"
)

// Scenario is one example folder.
type Scenario struct {
	Dir, Name, Title string
	Input            lang.Value
	Replies          map[string]lang.Value
	Source           []byte
	V1, Check        *lang.Program
}

// Edit is a changed version of the workflow.
type Edit struct {
	Name, Title string
	Kind        string // "written" for edits in edits/, else the generator that made it
	Source      []byte
	Program     *lang.Program
}

// FreshLimit caps the number of events in a run that starts from nothing.
const FreshLimit = 10_000

// Load reads the scenario in dir: scenario.json, workflow.flow and
// check.flow.
func Load(dir string) (*Scenario, error) {
	b, err := os.ReadFile(filepath.Join(dir, "scenario.json"))
	if err != nil {
		return nil, err
	}
	v, err := lang.DecodeValue(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", filepath.Join(dir, "scenario.json"), err)
	}
	conf, _ := v.(map[string]any)
	s := &Scenario{Dir: dir, Name: filepath.Base(filepath.Clean(dir)), Input: conf["input"], Replies: map[string]lang.Value{}}
	s.Title, _ = conf["title"].(string)
	if s.Title == "" {
		return nil, fmt.Errorf("%s: scenario.json needs a title", dir)
	}
	if r, ok := conf["replies"].(map[string]any); ok {
		s.Replies = r
	}
	if s.Source, err = os.ReadFile(filepath.Join(dir, "workflow.flow")); err != nil {
		return nil, err
	}
	if s.V1, err = lang.Compile(filepath.Join(dir, "workflow.flow"), s.Source, "workflow"); err != nil {
		return nil, err
	}
	check, err := os.ReadFile(filepath.Join(dir, "check.flow"))
	if err != nil {
		return nil, err
	}
	if s.Check, err = lang.Compile(filepath.Join(dir, "check.flow"), check, "check"); err != nil {
		return nil, err
	}
	return s, nil
}

// Edits returns the written edits in edits/, sorted by name.
func (s *Scenario) Edits() ([]Edit, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "edits", "*.flow"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var edits []Edit
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		p, err := lang.Compile(f, src, "workflow")
		if err != nil {
			return nil, err
		}
		edits = append(edits, Edit{Name: strings.TrimSuffix(filepath.Base(f), ".flow"), Title: title(src), Kind: "written", Source: src, Program: p})
	}
	return edits, nil
}

// title returns the text of a leading "// ..." comment line.
func title(src []byte) string {
	line, _, _ := bytes.Cut(src, []byte("\n"))
	if t, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("//")); ok {
		return string(bytes.TrimSpace(t))
	}
	return ""
}

// Find returns the written edit with the given name.
func (s *Scenario) Find(name string) (Edit, error) {
	edits, err := s.Edits()
	if err != nil {
		return Edit{}, err
	}
	for _, e := range edits {
		if e.Name == name {
			return e, nil
		}
	}
	return Edit{}, fmt.Errorf("%s has no edit %q", s.Dir, name)
}

// Judge runs check.flow on the world's effects and the workflow's result.
// It returns "" when every rule holds, else a description of what broke.
func (s *Scenario) Judge(effects, result lang.Value) (string, error) {
	m, err := lang.New(s.Check, effects, result)
	if err != nil {
		return "", err
	}
	y, v, err := m.Run()
	if err != nil {
		return "", fmt.Errorf("check failed: %v", err)
	}
	if y != nil {
		return "", fmt.Errorf("check.flow must not call %s", y.Kind)
	}
	msg, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("check returned %s, not a string", lang.Encode(v))
	}
	return msg, nil
}

// Fresh runs p from the start, uninterrupted, against a new world.
func (s *Scenario) Fresh(p *lang.Program) ([]world.Entry, lang.Value, error) {
	w := world.NewFake(s.Replies, nil)
	res, err := engine.Run(p, s.Input, engine.State{}, engine.Strategies[0], "run", w, FreshLimit, engine.Hooks{})
	return w.Log, res, err
}
