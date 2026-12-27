// Command twoways changes a workflow's code while it is paused and checks
// which edits resume safely, which are refused, and which silently do the
// wrong thing.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/himanishpuri/twoways/internal/crash"
	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/report"
	"github.com/himanishpuri/twoways/internal/scenario"
	"github.com/himanishpuri/twoways/internal/sweep"
	"github.com/himanishpuri/twoways/internal/world"
)

const help = `twoways: change a workflow's code while it is paused, and see what happens.

Commands:
  sweep [-generate] [-html FILE] [-json FILE] DIR...
      Try every edit at every pause point under all five strategies.
      twoways sweep -generate -html report.html examples/*

  explain -at POINT -mode STRATEGY DIR EDIT
      Tell the story of one cell of the sweep.
      twoways explain -at 3 -mode snapshot-map examples/checkout charge-after-packing

  run -dir STATE [-mode STRATEGY] [-stop-after N] [-world URL] DIR [EDIT]
      Run a workflow for real, saving its state in STATE. Run again to resume.
      twoways run -dir /tmp/order -mode snapshot-map -stop-after 3 examples/checkout

  crash [-no-keys] DIR...
      Kill real processes at every step and check that they recover.
      twoways crash examples/*

Strategies: replay-name, replay-args, replay-intent, snapshot-map, snapshot-pin.
Pause points: 3 means after event 3 was saved; 3* means step 4 also reached
the world but was not saved.
`

// usageError makes main exit with status 2.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func main() {
	if len(os.Args) < 2 {
		fmt.Print(help)
		return
	}
	cmds := map[string]func([]string) error{"sweep": cmdSweep, "explain": cmdExplain, "run": cmdRun, "crash": cmdCrash}
	cmd, ok := cmds[os.Args[1]]
	if !ok {
		if os.Args[1] == "help" || os.Args[1] == "-h" || os.Args[1] == "--help" {
			fmt.Print(help)
			return
		}
		fmt.Fprintf(os.Stderr, "twoways: unknown command %q\n\n%s", os.Args[1], help)
		os.Exit(2)
	}
	if err := cmd(os.Args[2:]); err != nil {
		var u usageError
		if errors.As(err, &u) {
			fmt.Fprintf(os.Stderr, "twoways %s: %s\n", os.Args[1], u.msg)
			os.Exit(2)
		}
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(os.Stderr, "twoways: %v\n", err)
			os.Exit(1)
		}
		os.Exit(2)
	}
}

func newFlags(name, args string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "usage: twoways %s %s\n", name, args)
		fs.PrintDefaults()
	}
	return fs
}

func parse(fs *flag.FlagSet, args []string, min, max int) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if n := fs.NArg(); n < min || max >= 0 && n > max {
		fs.Usage()
		return flag.ErrHelp
	}
	return nil
}

func cmdSweep(args []string) error {
	fs := newFlags("sweep", "[-generate] [-html FILE] [-json FILE] DIR...")
	generate := fs.Bool("generate", false, "also try edits generated from the workflow")
	htmlFile := fs.String("html", "", "write an HTML report to `FILE`")
	jsonFile := fs.String("json", "", "write a JSON report to `FILE`")
	if err := parse(fs, args, 1, -1); err != nil {
		return err
	}
	var results []*sweep.Result
	for _, dir := range fs.Args() {
		s, err := scenario.Load(dir)
		if err != nil {
			return err
		}
		edits, err := s.Edits()
		if err != nil {
			return err
		}
		var dropped sweep.Dropped
		if *generate {
			more, d, err := sweep.Mutate(s)
			if err != nil {
				return err
			}
			edits, dropped = append(edits, more...), d
		}
		r, err := sweep.Sweep(s, edits)
		if err != nil {
			return err
		}
		r.Dropped = dropped
		results = append(results, r)
	}
	if err := report.Text(os.Stdout, results, colour()); err != nil {
		return err
	}
	if *htmlFile != "" {
		if err := writeFile(*htmlFile, func(w io.Writer) error { return report.HTML(w, results) }); err != nil {
			return err
		}
	}
	if *jsonFile != "" {
		return writeFile(*jsonFile, func(w io.Writer) error { return report.JSON(w, results) })
	}
	return nil
}

func colour() bool {
	if _, set := os.LookupEnv("NO_COLOR"); set {
		return false
	}
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func writeFile(path string, write func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	if err := write(w); err != nil {
		f.Close()
		return err
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// findEdit returns a written edit, or a generated one such as move-3.
func findEdit(s *scenario.Scenario, name string) (scenario.Edit, error) {
	e, err := s.Find(name)
	if err == nil {
		return e, nil
	}
	generated, _, gerr := sweep.Mutate(s)
	if gerr != nil {
		return scenario.Edit{}, gerr
	}
	for _, g := range generated {
		if g.Name == name {
			return g, nil
		}
	}
	return scenario.Edit{}, err
}

func cmdExplain(args []string) error {
	fs := newFlags("explain", "-at POINT -mode STRATEGY DIR EDIT")
	at := fs.String("at", "", "pause point, such as 3 or 3*")
	mode := fs.String("mode", "", "strategy used to resume")
	if err := parse(fs, args, 2, 2); err != nil {
		return err
	}
	if *at == "" || *mode == "" {
		return usageError{"-at and -mode are required"}
	}
	pause, err := sweep.ParsePause(*at)
	if err != nil {
		return usageError{err.Error()}
	}
	st, err := engine.Find(*mode)
	if err != nil {
		return usageError{err.Error()}
	}
	s, err := scenario.Load(fs.Arg(0))
	if err != nil {
		return err
	}
	e, err := findEdit(s, fs.Arg(1))
	if err != nil {
		return err
	}
	tr, err := sweep.Explain(s, e, pause, st)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s\n\n", s.Name, s.Title)
	if len(tr.Before) == 0 {
		fmt.Println("The old code was paused before it did anything.")
	} else {
		fmt.Println("The old code made these calls, then paused:")
	}
	for i, en := range tr.Before {
		note := ""
		if pause.InDoubt && i == len(tr.Before)-1 {
			note = "   (done, but not saved before the pause)"
		}
		fmt.Printf("  %s%s\n", entry(i+1, en), note)
	}
	fmt.Printf("\nDeployed %s: %s\nResumed with %s.\n\n", e.Name, e.Title, st.Name)
	if len(tr.After) == 0 {
		fmt.Println("The new code made no calls.")
	} else {
		fmt.Println("The new code made these calls:")
	}
	for i, en := range tr.After {
		fmt.Printf("  %s\n", entry(len(tr.Before)+i+1, en))
	}
	if tr.Cell.Verdict == sweep.OK || tr.Cell.Verdict == sweep.Wrong {
		fmt.Printf("\nResult: %s\n", lang.Encode(tr.Result))
	}
	fmt.Printf("\n%s: %s\n", tr.Cell.Verdict, tr.Cell.Reason)
	return nil
}

func entry(n int, e world.Entry) string {
	return fmt.Sprintf("%2d. %-4s %s -> %s", n, e.Kind, e.Call(), lang.Encode(e.Result))
}

// fileWorld is a fake world whose log survives restarts in a JSON Lines file.
type fileWorld struct {
	*world.Fake
	f *os.File
}

func openFileWorld(path string, replies map[string]lang.Value) (*fileWorld, error) {
	var prior []world.Entry
	if b, err := os.ReadFile(path); err == nil {
		for line := range strings.Lines(string(b)) {
			e, err := world.DecodeEntry([]byte(line))
			if err != nil {
				return nil, fmt.Errorf("%s: %v", path, err)
			}
			prior = append(prior, e)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &fileWorld{world.NewFake(replies, prior), f}, nil
}

func (w *fileWorld) Do(key string, kind lang.Kind, label string, args []lang.Value) (lang.Value, error) {
	n := len(w.Log)
	res, err := w.Fake.Do(key, kind, label, args)
	for _, e := range w.Log[n:] {
		if _, err := w.f.Write(append(e.Encode(), '\n')); err != nil {
			return nil, err
		}
		if err := w.f.Sync(); err != nil {
			return nil, err
		}
	}
	return res, err
}

// printer prints every call the workflow makes.
type printer struct{ world.World }

func (p printer) Do(key string, kind lang.Kind, label string, args []lang.Value) (lang.Value, error) {
	res, err := p.World.Do(key, kind, label, args)
	_, seq, _ := strings.Cut(key, "/")
	if err != nil {
		fmt.Printf("  %3s. %-4s %s -> error: %v\n", seq, kind, lang.FormatCall(label, args), err)
	} else {
		fmt.Printf("  %3s. %-4s %s -> %s\n", seq, kind, lang.FormatCall(label, args), lang.Encode(res))
	}
	return res, err
}

var errStopped = errors.New("stopped")

func cmdRun(args []string) error {
	fs := newFlags("run", "-dir STATE [-mode STRATEGY] [-stop-after N] [-world URL] DIR [EDIT]")
	dir := fs.String("dir", "", "folder that holds the saved state")
	mode := fs.String("mode", "replay-intent", "strategy used to save and resume")
	stopAfter := fs.Int("stop-after", 0, "stop once event `N` is saved")
	worldURL := fs.String("world", "", "use the world served at `URL` instead of a local log")
	if err := parse(fs, args, 1, 2); err != nil {
		return err
	}
	if *dir == "" {
		return usageError{"-dir is required"}
	}
	st, err := engine.Find(*mode)
	if err != nil {
		return usageError{err.Error()}
	}
	s, err := scenario.Load(fs.Arg(0))
	if err != nil {
		return err
	}
	p, name := s.V1, "the original workflow"
	if fs.NArg() == 2 {
		e, err := findEdit(s, fs.Arg(1))
		if err != nil {
			return err
		}
		p, name = e.Program, e.Name
	}
	fault, err := crash.FaultFromEnv()
	if err != nil {
		return err
	}
	store, state, err := engine.Open(*dir, st, s.Input)
	if err != nil {
		return err
	}
	defer store.Close()

	var w world.World
	var effects func() ([]world.Entry, error)
	if *worldURL != "" {
		c := world.Client{URL: *worldURL}
		w, effects = c, c.Log
	} else {
		fw, err := openFileWorld(filepath.Join(*dir, "world.jsonl"), s.Replies)
		if err != nil {
			return err
		}
		defer fw.f.Close()
		w, effects = fw, func() ([]world.Entry, error) { return fw.Log, nil }
	}
	hooks := store.Hooks()
	if fault != nil {
		w, hooks = fault.World(w), fault.Hooks(hooks)
		store.Tear = fault.Tear
	}
	if *stopAfter > 0 {
		done := hooks.Done
		hooks.Done = func(seq int, e engine.Event, snap lang.Snapshot) error {
			if err := done(seq, e, snap); err != nil {
				return err
			}
			if seq == *stopAfter {
				return errStopped
			}
			return nil
		}
	}

	saved := len(state.Events)
	if st.Snapshot {
		saved = state.Done
	}
	switch {
	case state.Intent != nil:
		fmt.Printf("Resuming %s with %s after event %d. %s was started but not saved.\n", name, st.Name, saved, state.Intent.Call())
	case saved > 0:
		fmt.Printf("Resuming %s with %s after event %d.\n", name, st.Name, saved)
	default:
		fmt.Printf("Starting %s with %s.\n", name, st.Name)
	}
	res, err := engine.Run(p, s.Input, state, st, "run", printer{w}, 10_000, hooks)
	var refused *engine.RefusedError
	switch {
	case errors.Is(err, errStopped):
		fmt.Printf("Stopped after event %d. Run again to resume.\n", *stopAfter)
		return nil
	case errors.As(err, &refused):
		return fmt.Errorf("refused: %s", refused.Reason)
	case err != nil:
		return err
	}
	log, err := effects()
	if err != nil {
		return err
	}
	msg, err := s.Judge(world.Effects(log), res)
	if err != nil {
		return err
	}
	fmt.Printf("Result: %s\n", lang.Encode(res))
	if msg != "" {
		fmt.Printf("wrong: %s\n", msg)
		return errors.New("the run broke the rules in check.flow")
	}
	fmt.Println("ok: every rule in check.flow holds")
	return nil
}

func cmdCrash(args []string) error {
	fs := newFlags("crash", "[-no-keys] DIR...")
	noKeys := fs.Bool("no-keys", false, "make the world ignore idempotency keys, to show what they prevent")
	if err := parse(fs, args, 1, -1); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Printf("%-10s %6s %10s %8s %11s\n", "scenario", "kills", "recovered", "deduped", "duplicates")
	var total crash.Report
	for _, dir := range fs.Args() {
		r, err := crash.Test(exe, dir, *noKeys)
		if err != nil {
			return err
		}
		fmt.Printf("%-10s %6d %10d %8d %11d\n", filepath.Base(filepath.Clean(dir)), r.Runs, r.Recovered, r.Deduped, r.Duplicates)
		total.Runs += r.Runs
		total.Recovered += r.Recovered
		total.Deduped += r.Deduped
		total.Duplicates += r.Duplicates
		total.Failures = append(total.Failures, r.Failures...)
	}
	fmt.Printf("%-10s %6d %10d %8d %11d\n", "total", total.Runs, total.Recovered, total.Deduped, total.Duplicates)
	fmt.Println()
	fmt.Println("kills:      processes killed with SIGKILL at a step, then restarted")
	fmt.Println("deduped:    repeated steps the world recognised by their idempotency key")
	fmt.Println("duplicates: repeated steps that reached the world anyway")
	if len(total.Failures) > 0 {
		fmt.Println()
		for i, f := range total.Failures {
			if i == 10 {
				fmt.Printf("... and %d more\n", len(total.Failures)-10)
				break
			}
			fmt.Println(f)
		}
		return fmt.Errorf("%d of %d runs did not recover cleanly", len(total.Failures), total.Runs)
	}
	return nil
}
