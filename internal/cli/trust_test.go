package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hungovercoders/apic/internal/project"
)

// apic trust records the user's approval outside the project, --show
// reports it, --revoke removes it, and until it is given a project that
// sets auth.allowExec still cannot run a command.
func TestTrustApprovesExec(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv(project.ConfigDirEnv, cfg)
	t.Setenv(project.AllowExecEnv, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	mustWrite(t, dir+"/apic.yaml", "auth:\n  allowExec: true\n")
	mustWrite(t, dir+"/a.http", "### One\n# @name one\n# @auth exec go env GOOS\n# @assert status == 200\nGET "+srv.URL+"/\n")
	run := func(args ...string) (int, string) {
		a := New()
		var out bytes.Buffer
		a.Stdout, a.Stderr = &out, &out
		code := a.Execute(context.Background(), append(args, "-C", dir))
		return code, out.String()
	}
	show := func() trustResult {
		code, out := run("trust", "--show", "--json")
		var res trustResult
		if err := json.Unmarshal([]byte(out), &res); err != nil || code != 0 {
			t.Fatalf("show: code=%d %v %s", code, err, out)
		}
		return res
	}
	if code, out := run("run", "one", "--no-proxy"); code != 2 || !strings.Contains(out, "apic trust") || !strings.Contains(out, "E105") {
		t.Fatalf("before trust: code=%d %s", code, out)
	}
	if res := show(); res.Trusted || res.File != filepath.Join(cfg, "trusted.json") {
		t.Fatalf("show before: %+v", res)
	}
	if code, out := run("trust"); code != 0 || !strings.Contains(out, "is now trusted") {
		t.Fatalf("trust: code=%d %s", code, out)
	}
	if code, out := run("trust"); code != 0 || !strings.Contains(out, "already trusted") {
		t.Fatalf("trust again: code=%d %s", code, out)
	}
	if res := show(); !res.Trusted || res.Changed {
		t.Fatalf("show after: %+v", res)
	}
	if code, out := run("run", "one", "--no-proxy"); code != 0 {
		t.Fatalf("after trust: code=%d %s", code, out)
	}
	if code, out := run("trust", "--revoke"); code != 0 || !strings.Contains(out, "no longer trusted") {
		t.Fatalf("revoke: code=%d %s", code, out)
	}
	if res := show(); res.Trusted {
		t.Fatalf("show after revoke: %+v", res)
	}
	// The environment variable approves without the file, for CI.
	t.Setenv(project.AllowExecEnv, "1")
	if code, out := run("run", "one", "--no-proxy"); code != 0 {
		t.Fatalf("with %s: code=%d %s", project.AllowExecEnv, code, out)
	}
	if code, out := run("trust", "--show", "--revoke"); code != 2 || !strings.Contains(out, "E203") {
		t.Fatalf("both flags: code=%d %s", code, out)
	}
}
