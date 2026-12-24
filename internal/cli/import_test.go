package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func importProject(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"path": r.URL.Path, "tenant": r.Header.Get("X-Tenant"), "tier": r.Header.Get("X-Tier")})
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	for name, content := range map[string]string{
		"http-client.env.json": `{"dev":{}}`,
		// The base variables every file uses, with one that reads another.
		"shared/base.http":   "@baseUrl = " + srv.URL + "\n@version = v1\n@api = {{baseUrl}}/{{version}}\n@tenant = shared\n@tier = bronze\n",
		"shared/tenant.http": "# @import ./base.http\n@tenant = acme\n\n###\n# @name ping\nGET {{api}}/ping\n",
		// Its own variable beats an imported one, a later import an
		// earlier one, and an import's imports are followed.
		"users/users.http": "# @import ../shared/base.http\n# @import ../shared/tenant.http\n# @name list-users\n@version = v2\nGET {{api}}/users\nX-Tenant: {{tenant}}\nX-Tier: {{tier}}\n",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, path, content)
	}
	return dir
}

// # @import gives a file the variables of another: its own win, a later
// import beats an earlier one, and describe says where each came from.
func TestImportBringsAnotherFilesVariables(t *testing.T) {
	dir := importProject(t)
	code, stdout, stderr := execute(t, "run", "list-users", "-C", dir, "--env", "dev", "--no-session", "--json")
	if code != 0 {
		t.Fatalf("code=%d err=%s out=%s", code, stderr, stdout)
	}
	body := jsonLines(t, stdout)[0]["response"].(map[string]any)["body"].(map[string]any)
	if body["path"] != "/v2/users" || body["tenant"] != "acme" || body["tier"] != "bronze" {
		t.Errorf("the request used %v", body)
	}
	_, stdout, _ = execute(t, "describe", "list-users", "-C", dir, "--env", "dev", "--json")
	for _, want := range []string{`shared/base.http:3 @api`, `shared/tenant.http:2 @tenant`, `shared/base.http:5 @tier`} {
		if !strings.Contains(stdout, want) {
			t.Errorf("describe does not say %q:\n%s", want, stdout)
		}
	}
	if code, stdout, _ := execute(t, "validate", "-C", dir); code != 0 {
		t.Errorf("validate: code=%d %s", code, stdout)
	}
	// A file that imports nothing has none of them.
	mustWrite(t, filepath.Join(dir, "alone.http"), "# @name alone\nGET {{api}}/x\n")
	if code, _, stderr := execute(t, "run", "alone", "-C", dir, "--env", "dev", "--no-session"); code != 2 || !strings.Contains(stderr, "api") {
		t.Errorf("a file with no import: code=%d err=%s", code, stderr)
	}
}

// An import names a request file of the project, and nothing else: not
// a file outside it, a file that is not one, or itself. A circle of
// imports is followed once.
func TestImportStaysInsideTheProject(t *testing.T) {
	dir := importProject(t)
	outside := filepath.Join(filepath.Dir(dir), "outside.http")
	mustWrite(t, outside, "@secret = from-outside\n")
	t.Cleanup(func() { _ = os.Remove(outside) })
	mustWrite(t, filepath.Join(dir, "notes.txt"), "@secret = from-a-text-file\n")
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Skip("no symlinks here")
	}
	mustWrite(t, filepath.Join(dir, "bad.http"), strings.Join([]string{
		"# @import ../outside.http", "# @import " + outside, "# @import ./notes.txt", "# @import ./link.txt",
		"# @import ./bad.http", "# @import", "# @import ./missing.http",
		"# @name bad", "GET http://127.0.0.1:1/{{secret}}", ""}, "\n"))
	code, stdout, _ := execute(t, "validate", "-C", dir)
	if code == 0 || strings.Count(stdout, "(bad-import)") != 7 {
		t.Errorf("validate: code=%d, want seven bad imports:\n%s", code, stdout)
	}
	for _, want := range []string{"bad.http:1:", "no request file of the project is at that path", "a file cannot import itself", "@import needs the path"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("validate does not say %q:\n%s", want, stdout)
		}
	}
	if code, _, stderr := execute(t, "run", "bad", "-C", dir, "--env", "dev", "--no-session"); code != 2 || !strings.Contains(stderr, "secret") || strings.Contains(stderr, "from-") {
		t.Errorf("a variable came from outside the project: code=%d err=%s", code, stderr)
	}

	// Two files that import each other: each has the other's variables.
	mustWrite(t, filepath.Join(dir, "a.http"), "# @import ./b.http\n# @name a\n@one = 1\nGET http://127.0.0.1:1/{{one}}{{two}}\n")
	mustWrite(t, filepath.Join(dir, "b.http"), "# @import ./a.http\n# @name b\n@two = 2\nGET http://127.0.0.1:1/{{one}}{{two}}\n")
	for _, name := range []string{"a", "b"} {
		if code, stdout, stderr := execute(t, "run", name, "-C", dir, "--env", "dev", "--no-session", "--dry-run"); code != 0 || !strings.Contains(stdout, "http://127.0.0.1:1/12") {
			t.Errorf("%s in a circle of imports: code=%d out=%s err=%s", name, code, stdout, stderr)
		}
	}
}

// fmt keeps an import, first among a request's directives.
func TestFmtKeepsImportFirst(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.http"), "# @name a\n# @import ./b.http\nGET http://x/\n")
	mustWrite(t, filepath.Join(dir, "b.http"), "@v = 1\n")
	if code, _, stderr := execute(t, "fmt", "-C", dir); code != 0 {
		t.Fatalf("fmt: %d %s", code, stderr)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "a.http"))
	if string(got) != "# @import ./b.http\n# @name a\nGET http://x/\n" {
		t.Errorf("formatted:\n%s", got)
	}
}
