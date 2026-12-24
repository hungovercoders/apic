package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// jobsProject is five flows against a server that says how many
// requests it held at once.
func jobsProject(t *testing.T, hold time.Duration) (dir string, peak *atomic.Int32) {
	t.Helper()
	peak = &atomic.Int32{}
	var inFlight atomic.Int32
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		mu.Lock()
		if n > peak.Load() {
			peak.Store(n)
		}
		mu.Unlock()
		time.Sleep(hold)
		if strings.HasPrefix(r.URL.Path, "/fail") {
			w.WriteHeader(http.StatusInternalServerError)
		}
		http.SetCookie(w, &http.Cookie{Name: "seen", Value: strings.Trim(r.URL.Path, "/")})
		fmt.Fprintf(w, `{"path":%q,"token":"tok-%s","cookie":%q,"auth":%q}`, r.URL.Path, strings.Trim(r.URL.Path, "/"), r.Header.Get("Cookie"), r.Header.Get("X-Token"))
	}))
	t.Cleanup(srv.Close)
	dir = t.TempDir()
	mustWrite(t, filepath.Join(dir, "http-client.env.json"), `{"dev":{"baseUrl":"`+srv.URL+`"}}`)
	mustWrite(t, filepath.Join(dir, "apic.yaml"), "env: dev\ncookies: true\n")
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		// Two requests: the second reads what the first captured, so a
		// file is still a flow.
		mustWrite(t, filepath.Join(dir, name+".http"), fmt.Sprintf(
			"# @name %[1]s-first\n# @capture token = body.$.token\n# @assert status == 200\nGET {{baseUrl}}/%[1]s\n\n###\n# @name %[1]s-second\n# @assert body.$.auth == tok-%[1]s\n# @assert body.$.cookie == seen=%[1]s\nGET {{baseUrl}}/%[1]s/2\nX-Token: {{token}}\n", name))
	}
	return dir, peak
}

// --jobs runs targets at once, each a flow of its own, and prints them
// in the order given.
func TestRunJobsRunsTargetsAtOnceInOrder(t *testing.T) {
	dir, peak := jobsProject(t, 40*time.Millisecond)
	args := []string{"run", "e.http", "a.http", "d.http", "b.http", "c.http", "-C", dir, "--json"}
	code, stdout, stderr := execute(t, append(args, "--jobs", "5")...)
	if code != 0 {
		t.Fatalf("code=%d err=%s out=%s", code, stderr, stdout)
	}
	var names []string
	for _, line := range jsonLines(t, stdout) {
		names = append(names, line["request"].(map[string]any)["name"].(string))
	}
	if got, want := strings.Join(names, " "), "e-first e-second a-first a-second d-first d-second b-first b-second c-first c-second"; got != want {
		t.Errorf("order:\n got %s\nwant %s", got, want)
	}
	if peak.Load() < 2 {
		t.Errorf("at most %d requests at once: the targets did not run side by side", peak.Load())
	}
	// A job is apart from the session and the cookie file: nothing is
	// written, whichever job would have won.
	for _, f := range []string{"session.json", "cookies.json"} {
		if _, err := os.Stat(filepath.Join(dir, ".apic", f)); err == nil {
			t.Errorf(".apic/%s was written by a parallel run", f)
		}
	}
	// Without --jobs the same targets run one at a time and print the same.
	peak.Store(0)
	code, serial, _ := execute(t, append(args, "--no-session")...)
	if code != 0 || peak.Load() != 1 {
		t.Errorf("without --jobs: code=%d, %d at once", code, peak.Load())
	}
	if len(jsonLines(t, serial)) != 10 {
		t.Errorf("without --jobs: %d results", len(jsonLines(t, serial)))
	}
	// --jobs is a ceiling.
	peak.Store(0)
	if code, _, _ := execute(t, append(args, "--jobs", "2")...); code != 0 || peak.Load() > 2 {
		t.Errorf("--jobs 2: code=%d, %d at once", code, peak.Load())
	}
}

// A job starts from what the session and the jar hold, and does not
// write to them.
func TestRunJobsStartFromTheSession(t *testing.T) {
	dir, _ := jobsProject(t, 0)
	mustWrite(t, filepath.Join(dir, "uses.http"), "# @name uses\n# @assert body.$.auth == tok-a\nGET {{baseUrl}}/uses\nX-Token: {{token}}\n")
	if code, _, stderr := execute(t, "run", "a-first", "-C", dir); code != 0 {
		t.Fatal(stderr)
	}
	before, _ := os.ReadFile(filepath.Join(dir, ".apic", "session.json"))
	code, stdout, stderr := execute(t, "run", "uses", "b.http", "c.http", "-C", dir, "--jobs", "3")
	if code != 0 {
		t.Fatalf("code=%d err=%s out=%s", code, stderr, stdout)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, ".apic", "session.json")); string(after) != string(before) {
		t.Errorf("the session changed:\n%s\n%s", before, after)
	}
	if !strings.Contains(stdout, "5 passed") && !strings.Contains(stdout, "5/5") {
		t.Errorf("no summary of the five requests:\n%s", stdout)
	}
}

// A failed job starts no more; --keep-going runs them all. Either way
// the exit code is the failure's.
func TestRunJobsStopsAtAFailure(t *testing.T) {
	dir, _ := jobsProject(t, 20*time.Millisecond)
	mustWrite(t, filepath.Join(dir, "fail.http"), "# @name fail\n# @assert status == 200\nGET {{baseUrl}}/fail\n")
	args := []string{"run", "fail.http", "a.http", "b.http", "c.http", "d.http", "e.http", "-C", dir}
	code, stdout, _ := execute(t, append(args, "--jobs", "2")...)
	if code != 1 || !strings.Contains(stdout, "targets not run after a failure") {
		t.Errorf("code=%d out=%s", code, stdout)
	}
	if strings.Contains(stdout, "e-first") {
		t.Errorf("the last target ran after the failure:\n%s", stdout)
	}
	code, stdout, _ = execute(t, append(args, "--jobs", "2", "--keep-going", "--json")...)
	if code != 1 || len(jsonLines(t, stdout)) != 11 {
		t.Errorf("--keep-going: code=%d, %d results", code, len(jsonLines(t, stdout)))
	}
	// A target that names nothing fails its job, with the usual error.
	if code, _, stderr := execute(t, "run", "a.http", "nope.http", "-C", dir, "--jobs", "2"); code != 2 || !strings.Contains(stderr, "nope.http") {
		t.Errorf("an unknown target: code=%d err=%s", code, stderr)
	}
}

func TestRunJobsIsBounded(t *testing.T) {
	dir, _ := jobsProject(t, 0)
	for _, tc := range [][]string{
		{"--jobs", "0"}, {"--jobs", "65"}, {"--jobs", "2", "--repeat", "2"}, {"--jobs", "2", "--delay", "1s"}, {"--jobs", "2", "--data", "rows.csv"},
	} {
		code, _, stderr := execute(t, append([]string{"run", "a.http", "b.http", "-C", dir}, tc...)...)
		if code != 2 || !strings.Contains(stderr, "--jobs") || !strings.Contains(stderr, "E203") {
			t.Errorf("%v: code=%d err=%s", tc, code, stderr)
		}
	}
}
