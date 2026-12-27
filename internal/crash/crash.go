// Package crash kills a running workflow at controlled moments and checks
// that resuming it afterwards neither loses nor repeats an effect.
package crash

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/himanishpuri/twoways/internal/engine"
	"github.com/himanishpuri/twoways/internal/lang"
	"github.com/himanishpuri/twoways/internal/scenario"
	"github.com/himanishpuri/twoways/internal/world"
)

// The moments around one event at which a fault can fire.
const (
	BeforeEffect = "before-effect"
	AfterEffect  = "after-effect"
	TornSave     = "torn-save"
	AfterSave    = "after-save"
)

var phases = []string{BeforeEffect, AfterEffect, TornSave, AfterSave}

// Fault is a place in a run where the process should die.
type Fault struct {
	Event int
	Phase string
}

// FaultFromEnv reads a fault from TWOWAYS_CRASH=<event>:<phase>. It returns
// nil, nil when the variable is unset.
func FaultFromEnv() (*Fault, error) {
	v := os.Getenv("TWOWAYS_CRASH")
	if v == "" {
		return nil, nil
	}
	event, phase, ok := strings.Cut(v, ":")
	if !ok {
		return nil, fmt.Errorf("TWOWAYS_CRASH must be <event>:<phase>, not %q", v)
	}
	n, err := strconv.Atoi(event)
	if err != nil || n < 1 {
		return nil, fmt.Errorf("event %q is not a positive number", event)
	}
	for _, p := range phases {
		if p == phase {
			return &Fault{Event: n, Phase: phase}, nil
		}
	}
	return nil, fmt.Errorf("unknown crash phase %q", phase)
}

// World wraps a world so that a fault around an effect kills the process.
func (f *Fault) World(w world.World) world.World { return faultWorld{f: f, World: w} }

type faultWorld struct {
	f *Fault
	world.World
}

func (w faultWorld) Do(key string, kind lang.Kind, label string, args []lang.Value) (lang.Value, error) {
	hit := w.f.effect(key)
	if hit && w.f.Phase == BeforeEffect {
		kill()
	}
	v, err := w.World.Do(key, kind, label, args)
	if hit && w.f.Phase == AfterEffect {
		kill()
	}
	return v, err
}

// effect reports whether the call with this key is the fault's event and the
// fault fires around an effect.
func (f *Fault) effect(key string) bool {
	if f.Phase != BeforeEffect && f.Phase != AfterEffect {
		return false
	}
	n, err := strconv.Atoi(key[strings.LastIndexByte(key, '/')+1:])
	return err == nil && n == f.Event
}

// Hooks wraps hooks so that an after-save fault kills the process once the
// event is saved.
func (f *Fault) Hooks(h engine.Hooks) engine.Hooks {
	if f.Phase != AfterSave {
		return h
	}
	done := h.Done
	h.Done = func(seq int, e engine.Event, snap lang.Snapshot) error {
		if done != nil {
			if err := done(seq, e, snap); err != nil {
				return err
			}
		}
		if seq == f.Event {
			kill()
		}
		return nil
	}
	return h
}

// Tear reports whether the save of this event should be written only halfway
// before the process dies.
func (f *Fault) Tear(seq int) bool { return f.Phase == TornSave && seq == f.Event }

func kill() {
	syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

// Report sums up one crash test. A run counts as recovered when it finished
// with exactly the steps of an uninterrupted run.
type Report struct {
	Runs       int
	Recovered  int
	Deduped    int // repeated steps the world recognised by their key
	Duplicates int // repeated steps that reached the world as new calls
	Failures   []string
}

// Test runs the workflow in dir in a child process for every event and every
// fault phase under the replay-intent and snapshot-pin strategies, lets each
// child die, and runs it again. With noKeys the world forgets idempotency
// keys, which is the control: duplicates must then reach the world.
func Test(exe, dir string, noKeys bool) (*Report, error) {
	s, err := scenario.Load(dir)
	if err != nil {
		return nil, err
	}
	log, _, err := s.Fresh(s.V1)
	if err != nil {
		return nil, err
	}
	baseline := calls(log)
	report := &Report{}
	for _, name := range []string{"replay-intent", "snapshot-pin"} {
		st, err := engine.Find(name)
		if err != nil {
			return nil, err
		}
		for event := 1; event <= len(log); event++ {
			for _, phase := range phases {
				report.Runs++
				dups := report.Duplicates
				if msg := runCase(exe, dir, s, st, event, phase, noKeys, baseline, report); msg != "" {
					report.Failures = append(report.Failures, msg)
				} else if report.Duplicates == dups {
					report.Recovered++
				}
			}
		}
	}
	return report, nil
}

// runCase runs one child, kills it at the fault, resumes it and compares the
// steps the world received with the uninterrupted run. It returns a failure
// message, or "" when the case recovered, and adds to the report's counters.
func runCase(exe, dir string, s *scenario.Scenario, st engine.Strategy, event int, phase string, noKeys bool, baseline []string, report *Report) string {
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%s %s crash at %d:%s: ", s.Name, st.Name, event, phase) + fmt.Sprintf(format, args...)
	}
	fake := world.NewFake(s.Replies, nil)
	fake.IgnoreKeys = noKeys
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail("%v", err)
	}
	srv := &http.Server{Handler: world.Handler(fake)}
	go srv.Serve(ln)
	url := "http://" + ln.Addr().String()
	state, err := os.MkdirTemp("", "twoways-crash-")
	if err != nil {
		srv.Close()
		return fail("%v", err)
	}
	defer os.RemoveAll(state)

	runChild := func(fault string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "run", "-world", url, "-dir", state, "-mode", st.Name, dir)
		cmd.Env = env(fault)
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return out, fmt.Errorf("timed out%s", tail(out))
		}
		return out, err
	}

	out, err := runChild(fmt.Sprintf("%d:%s", event, phase))
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		closeServer(srv)
		if err == nil {
			return fail("the process did not die%s", tail(out))
		}
		return fail("could not start the process: %v", err)
	}
	ws, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		closeServer(srv)
		return fail("the process exited without SIGKILL: %v%s", err, tail(out))
	}

	out, err = runChild("")

	// Stop the server before reading the fake's log.
	if cerr := closeServer(srv); cerr != nil {
		return fail("%v", cerr)
	}
	got := calls(fake.Log)
	extra, missing := compare(baseline, got)
	report.Deduped += fake.Deduped
	report.Duplicates += extra
	switch {
	case missing != "":
		return fail("%s", missing)
	case extra > 0 && !noKeys:
		return fail("the world received %d more steps than the uninterrupted run%s", extra, tail(out))
	case err != nil && (!noKeys || extra == 0):
		return fail("the run after the crash failed: %v%s", err, tail(out))
	}
	return ""
}

// closeServer shuts the server down and waits for the handlers to finish.
func closeServer(srv *http.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// env returns the child's environment with the fault, if any, replacing any
// fault inherited from this process.
func env(fault string) []string {
	parent := os.Environ()
	out := make([]string, 0, len(parent)+1)
	for _, kv := range parent {
		if !strings.HasPrefix(kv, "TWOWAYS_CRASH=") {
			out = append(out, kv)
		}
	}
	if fault != "" {
		out = append(out, "TWOWAYS_CRASH="+fault)
	}
	return out
}

// calls renders the steps of a log, skipping waits.
func calls(log []world.Entry) []string {
	var out []string
	for _, e := range log {
		if e.Kind == lang.Step {
			out = append(out, e.Call())
		}
	}
	return out
}

// compare matches the steps of the uninterrupted run, in order, against the
// steps the world received. Steps the world saw but the baseline did not are
// extra; a baseline step without a match is a failure.
func compare(want, got []string) (extra int, missing string) {
	j := 0
	for _, call := range got {
		if j == len(want) {
			extra++
			continue
		}
		if call == want[j] {
			j++
			continue
		}
		extra++
	}
	if j < len(want) {
		return extra, fmt.Sprintf("step %d %s never reached the world", j+1, want[j])
	}
	return extra, ""
}

// tail returns a child's output for a failure message.
func tail(out []byte) string {
	s := strings.TrimSpace(string(out))
	if s == "" {
		return ""
	}
	return ": " + s
}
