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
				if err == nil || !(strings.Contains(err.Error(), "expands to more than") || strings.Contains(err.Error(), "variable references")) {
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
