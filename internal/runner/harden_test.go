package runner

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hungovercoders/apic/internal/httpfile"
	"github.com/hungovercoders/apic/internal/project"
)

func loadProject(t *testing.T, files map[string]string) (*project.Project, string) {
	t.Helper()
	dir := writeProject(t, files)
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p, dir
}

// A response is the server's text, so `>> file` may not replace what apic,
// git or an agent is configured by, a request file, or an executable.
func TestSaveRefusesProtectedTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("auth:\n  allowExec: true\n"))
	}))
	t.Cleanup(srv.Close)
	targets := []string{
		"./apic.yaml", "./APIC.yaml", "./http-client.env.json", "./http-client.private.env.json",
		"./.env", "./.env.local", "./.mcp.json", "./.gitignore", "./.git/hooks/pre-commit",
		"./.apic/session.json", "./.claude/settings.json", "./other.http", "./features/x.feature",
		"./tool.sh", "./out/ok.txt",
	}
	var b strings.Builder
	for i, target := range targets {
		fmt.Fprintf(&b, "### t\n# @name t%d\nGET %s/\n\n>>! %s\n\n", i, srv.URL, target)
	}
	p, dir := loadProject(t, map[string]string{
		"api.http":  b.String(),
		"apic.yaml": "history: 0\n",
		"tool.sh":   "#!/bin/sh\n",
	})
	if err := os.Chmod(filepath.Join(dir, "tool.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := New(p, Options{NoSession: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, target := range targets {
		req, err := p.Lookup(fmt.Sprintf("t%d", i))
		if err != nil {
			t.Fatal(err)
		}
		res, err := r.Run(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		allowed := target == "./out/ok.txt" || (target == "./tool.sh" && runtime.GOOS == "windows")
		if allowed != res.OK {
			t.Errorf("%s: ok=%v errors=%v", target, res.OK, res.Errors)
		}
		if !allowed && (len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "cannot be saved over it")) {
			t.Errorf("%s: want a refusal, got %v", target, res.Errors)
		}
	}
	if diags := p.Validate(); len(diags) < 13 {
		t.Errorf("validate reported %d problems, want one per protected target: %+v", len(diags), diags)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "apic.yaml")); string(got) != "history: 0\n" {
		t.Errorf("apic.yaml was rewritten: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "tool.sh")); runtime.GOOS != "windows" && string(got) != "#!/bin/sh\n" {
		t.Errorf("tool.sh was rewritten: %q", got)
	}
}

// File variables that refer to each other many times over are refused
// quickly instead of being expanded, whether the result is huge or empty.
func TestExpansionIsBounded(t *testing.T) {
	fanout := func(first string) string {
		var b strings.Builder
		b.WriteString("@v0 = " + first + "\n")
		for i := 1; i <= 8; i++ {
			fmt.Fprintf(&b, "@v%d = %s\n", i, strings.Repeat(fmt.Sprintf("{{v%d}}", i-1), 200))
		}
		b.WriteString("\n### d\n# @name d\nGET http://127.0.0.1:1/{{v8}}\n")
		return b.String()
	}
	for name, first := range map[string]string{"large": "xxxxxxxxxx", "empty": ""} {
		t.Run(name, func(t *testing.T) {
			p, _ := loadProject(t, map[string]string{"api.http": fanout(first)})
			r, err := New(p, Options{NoSession: true})
			if err != nil {
				t.Fatal(err)
			}
			req, err := p.Lookup("d")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := r.Run(context.Background(), req)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil || (!strings.Contains(err.Error(), "expands to more than") && !strings.Contains(err.Error(), "variable references")) {
					t.Fatalf("want an expansion limit error, got %v", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("expansion did not stop")
			}
		})
	}
	if _, err := randomBuiltin("$random.alphabetic(3000000000)"); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("want a length limit, got %v", err)
	}
}

// A redirect to another host does not take a credential with it, whatever
// the header is called and however it got there, nor the Referer, and a
// 307 does not re-send a body that held a secret.
func TestCrossHostRedirectDropsCredentials(t *testing.T) {
	var got http.Header
	var landed int
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		landed++
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(final.Close)
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := http.StatusFound
		if r.Method == http.MethodPost {
			code = http.StatusTemporaryRedirect
		}
		http.Redirect(w, r, final.URL+"/landed", code)
	}))
	t.Cleanup(start.Close)
	p, _ := loadProject(t, map[string]string{
		"http-client.env.json":         `{"dev": {"base": "` + start.URL + `"}}`,
		"http-client.private.env.json": `{"dev": {"vault": "v-secret", "pw": "p-secret"}}`,
		"api.http": `# @name headers
GET {{base}}/a?api_key={{vault}}
X-Vault-Token: {{vault}}
X-Tenant: {{vault}}
Private-Token: literal
X-Plain: plain

###
# @name exec
# @auth apikey {{vault}} header=X-Custom
GET {{base}}/b

###
# @name body
POST {{base}}/c
Content-Type: application/json

{"password": "{{pw}}"}

###
# @name plainbody
POST {{base}}/d
Content-Type: application/json

{"n": 1}
`,
	})
	r, err := New(p, Options{Env: "dev", NoSession: true})
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string) *Result {
		t.Helper()
		req, err := p.Lookup(name)
		if err != nil {
			t.Fatal(err)
		}
		res, err := r.Run(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	run("headers")
	for _, h := range []string{"X-Vault-Token", "X-Tenant", "Private-Token", "Referer"} {
		if v := got.Get(h); v != "" {
			t.Errorf("%s crossed to another host: %q", h, v)
		}
	}
	if got.Get("X-Plain") != "plain" {
		t.Errorf("X-Plain should survive, got %q", got.Get("X-Plain"))
	}
	run("exec")
	if v := got.Get("X-Custom"); v != "" {
		t.Errorf("the auth header crossed to another host: %q", v)
	}
	before := landed
	if res := run("body"); res.Response.Status != http.StatusTemporaryRedirect || landed != before {
		t.Errorf("a secret body followed a 307: status %d, landed %d times", res.Response.Status, landed-before)
	}
	if res := run("plainbody"); res.Response.Status != http.StatusOK {
		t.Errorf("a plain body should follow a 307, got %d", res.Response.Status)
	}
}

// --redact masks a credential wherever it sits in the URL: the userinfo,
// a secret substituted into the path, and every query value; the host and
// the rest of the path stay readable.
func TestRedactMasksURLPathAndUserinfo(t *testing.T) {
	p, _ := loadProject(t, map[string]string{
		"http-client.env.json":         `{"dev": {"host": "api.example.com"}}`,
		"http-client.private.env.json": `{"dev": {"key": "PRIV/SECRET", "pw": "hunter2"}}`,
		"api.http":                     "# @name u\nGET https://alice:{{pw}}@{{host}}/v1/keys/{{key}}/items?k={{key}}&page=2\n",
	})
	r, err := New(p, Options{Env: "dev", NoSession: true, Vars: map[string]string{"unused": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := p.Lookup("u")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := r.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	got := resolved.DisplayURL(true)
	if want := "https://***@api.example.com/v1/keys/***/items?k=***&page=***"; got != want {
		t.Errorf("redacted URL\n got %s\nwant %s", got, want)
	}
	if plain := resolved.DisplayURL(false); !strings.Contains(plain, "hunter2") {
		t.Errorf("without --redact the URL is as written, got %s", plain)
	}
}

// A variable the environment inherits is labelled $shared, not with the
// environment's name; and a request that resolved but could not connect
// reports the URL it tried rather than its template.
func TestSharedSourceAndResolvedURLOnTransportFailure(t *testing.T) {
	p, _ := loadProject(t, map[string]string{
		"apic.yaml":            "history: 0\n",
		"http-client.env.json": `{"$shared": {"common": "c"}, "dev": {"baseUrl": "http://127.0.0.1:1"}}`,
		"api.http":             "### One\n# @name one\nGET {{baseUrl}}/x\n",
	})
	r, err := New(p, Options{Env: "dev", NoSession: true, NoProxy: true})
	if err != nil {
		t.Fatal(err)
	}
	req := mustLookup(t, r, "one")
	for name, want := range map[string]string{"common": "[$shared]", "baseUrl": "[dev]"} {
		info, ok, err := r.lookup(req, name, &expansion{})
		if err != nil || !ok || !strings.HasSuffix(info.Source, want) {
			t.Fatalf("%s: source = %q, ok=%v err=%v", name, info.Source, ok, err)
		}
	}
	results, err := r.RunAll(context.Background(), []*httpfile.Request{req})
	if err == nil || len(results) != 1 || results[0].Request.URL != "http://127.0.0.1:1/x" {
		t.Fatalf("err=%v results=%+v", err, results)
	}
}
