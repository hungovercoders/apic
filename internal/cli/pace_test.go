package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --repeat runs the targets again and again on one session, so a pass
// has what the pass before it captured, and stops at one that fails.
func TestRunRepeat(t *testing.T) {
	dir := dataProject(t)
	code, stdout, stderr := execute(t, "run", "echo", "-C", dir, "--env", "dev", "--no-session", "--var", "id=a", "--repeat", "3", "--json")
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, stderr)
	}
	objs := jsonLines(t, stdout)
	if len(objs) != 3 {
		t.Fatalf("%d results, want 3: %s", len(objs), stdout)
	}
	for i, o := range objs {
		it := o["iteration"].(map[string]any)
		if it["index"] != float64(i+1) || it["total"] != 3.0 || len(it["row"].(map[string]any)) != 0 {
			t.Errorf("result %d: iteration %v", i, it)
		}
	}
	if body := objs[1]["response"].(map[string]any)["body"].(map[string]any); body["prev"] != "a" {
		t.Errorf("the second pass did not have what the first captured: %v", body)
	}

	// The human report heads each pass and tallies them.
	_, stdout, _ = execute(t, "run", "echo", "-C", dir, "--env", "dev", "--no-session", "--var", "id=a", "--repeat", "2")
	for _, want := range []string{"iteration 1/2", "iteration 2/2", "2 of 2 iterations:", "2 passed"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report lacks %q:\n%s", want, stdout)
		}
	}

	// A pass that fails ends the run, unless --keep-going.
	code, stdout, _ = execute(t, "run", "echo", "-C", dir, "--env", "dev", "--no-session", "--var", "id=bad", "--repeat", "3", "--json")
	if code != 1 || len(jsonLines(t, stdout)) != 1 {
		t.Errorf("a failing pass: code=%d, %d results", code, len(jsonLines(t, stdout)))
	}
	code, stdout, _ = execute(t, "run", "echo", "-C", dir, "--env", "dev", "--no-session", "--var", "id=bad", "--repeat", "3", "--keep-going", "--json")
	if code != 1 || len(jsonLines(t, stdout)) != 3 {
		t.Errorf("a failing pass kept going: code=%d, %d results", code, len(jsonLines(t, stdout)))
	}
}

// --delay waits before every request but the first: within a flow,
// between passes of --repeat and between rows of --data.
func TestRunDelay(t *testing.T) {
	dir := dataProject(t)
	mustWrite(t, filepath.Join(dir, "rows.csv"), "id\na\nb\n")
	for name, args := range map[string][]string{
		"a flow":   {"run", "echo", "echo", "--var", "id=a"},
		"--repeat": {"run", "echo", "--var", "id=a", "--repeat", "2"},
		"--data":   {"run", "echo", "--data", filepath.Join(dir, "rows.csv")},
	} {
		started := time.Now()
		code, _, stderr := execute(t, append(args, "-C", dir, "--env", "dev", "--no-session", "--delay", "150ms")...)
		if took := time.Since(started); code != 0 || took < 150*time.Millisecond || took > 5*time.Second {
			t.Errorf("%s: code=%d took %s, want one pause of 150ms: %s", name, code, took, stderr)
		}
	}
	// One request has nothing to wait for.
	started := time.Now()
	if code, _, _ := execute(t, "run", "echo", "-C", dir, "--env", "dev", "--no-session", "--var", "id=a", "--delay", "2s"); code != 0 || time.Since(started) > time.Second {
		t.Errorf("one request waited: code=%d took %s", code, time.Since(started))
	}
}

// Both are bounded, so a command cannot be turned into a load test or
// left waiting for a day, and neither goes with what it cannot mean.
func TestRunPaceIsBounded(t *testing.T) {
	dir := dataProject(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--repeat", "0"}, "--repeat 0: expected a number from 1 to 1000"},
		{[]string{"--repeat", "1001"}, "--repeat 1001: expected a number from 1 to 1000"},
		{[]string{"--delay", "11m"}, "--delay 11m0s: expected a duration from 0 to 10m0s"},
		{[]string{"--delay", "-1s"}, "--delay -1s: expected a duration"},
		{[]string{"--repeat", "2", "--data", "rows.csv"}, "--repeat and --data each run the targets several times"},
		{[]string{"--repeat", "2", "--dry-run"}, "it does not take --data or --repeat"},
	} {
		code, _, stderr := execute(t, append([]string{"run", "echo", "-C", dir, "--env", "dev", "--var", "id=a"}, c.args...)...)
		if code != 2 || !strings.Contains(stderr, c.want) || !strings.Contains(stderr, "E203") {
			t.Errorf("%v: code=%d err=%s", c.args, code, stderr)
		}
	}
}
