package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var exe string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "twoways-test")
	if err != nil {
		panic(err)
	}
	exe = filepath.Join(dir, "twoways")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func twoways(t *testing.T, args ...string) (string, int) {
	t.Helper()
	out, err := exec.Command(exe, args...).CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		t.Fatal(err)
	}
	return string(out), 0
}

// TestRunStory pauses a real checkout, deploys an edit and resumes it from
// the snapshot on disk.
func TestRunStory(t *testing.T) {
	state := t.TempDir()
	out, code := twoways(t, "run", "-dir", state, "-mode", "snapshot-map", "-stop-after", "3", "examples/checkout")
	if code != 0 || !strings.Contains(out, "Stopped after event 3") {
		t.Fatalf("first run (exit %d):\n%s", code, out)
	}
	out, code = twoways(t, "run", "-dir", state, "-mode", "snapshot-map", "examples/checkout", "charge-after-packing")
	if code != 1 || !strings.Contains(out, "wrong: customer charged 2 times") {
		t.Fatalf("second run (exit %d):\n%s", code, out)
	}
	out, code = twoways(t, "run", "-dir", state, "-mode", "replay-intent", "examples/checkout")
	if code != 1 || !strings.Contains(out, "was saved with strategy snapshot-map") {
		t.Fatalf("strategy change (exit %d):\n%s", code, out)
	}
}

func duplicates(t *testing.T, out string) int {
	t.Helper()
	m := regexp.MustCompile(`(?m)^total\s+\d+\s+\d+\s+\d+\s+(\d+)$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no total line in:\n%s", out)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func TestCrash(t *testing.T) {
	out, code := twoways(t, "crash", "examples/trip")
	if code != 0 || duplicates(t, out) != 0 {
		t.Fatalf("crash (exit %d):\n%s", code, out)
	}
	out, _ = twoways(t, "crash", "-no-keys", "examples/trip")
	if duplicates(t, out) == 0 {
		t.Fatalf("crash -no-keys found no duplicates:\n%s", out)
	}
}

func TestUsage(t *testing.T) {
	if out, code := twoways(t); code != 0 || !strings.Contains(out, "twoways sweep") {
		t.Errorf("bare command (exit %d):\n%s", code, out)
	}
	if _, code := twoways(t, "nope"); code != 2 {
		t.Errorf("unknown command exit %d", code)
	}
	if _, code := twoways(t, "explain", "examples/checkout", "gift-note"); code != 2 {
		t.Errorf("missing flags exit %d", code)
	}
	if out, code := twoways(t, "explain", "-at", "1*", "-mode", "replay-intent", "examples/checkout", "charge-after-packing"); code != 0 || !strings.Contains(out, "refused: ") {
		t.Errorf("explain (exit %d):\n%s", code, out)
	}
}
