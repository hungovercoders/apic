package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hungovercoders/apic/internal/project"
)

// TestInitGitignoresEveryCredentialFile pins that `apic init` ignores each
// file apic itself treats as a secret source. .env was missing, so a project
// scaffolded by apic would happily commit it.
func TestInitGitignoresEveryCredentialFile(t *testing.T) {
	dir := t.TempDir()
	app := New()
	var stdout, stderr bytes.Buffer
	app.Stdout = &stdout
	app.Stderr = &stderr
	if code := app.Execute(context.Background(), []string{"init", dir}); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}

	data, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatalf("init should write a .gitignore: %v", err)
	}
	got := string(data)
	for _, want := range []string{"http-client.private.env.json", ".env", ".apic/"} {
		if !strings.Contains(got, want) {
			t.Errorf("generated .gitignore is missing %q:\n%s", want, got)
		}
	}
}

// TestInitPointsAtTheSchema pins the modeline that gives editors completion
// and validation for apic.yaml, and that the file still parses as config.
func TestInitPointsAtTheSchema(t *testing.T) {
	dir := t.TempDir()
	app := New()
	var stdout, stderr bytes.Buffer
	app.Stdout = &stdout
	app.Stderr = &stderr
	if code := app.Execute(context.Background(), []string{"init", dir, "--env", "qa"}); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "apic.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "# yaml-language-server: $schema=https://apic.sh/schemas/apic.schema.json\n") {
		t.Fatalf("apic.yaml should start with the schema modeline:\n%s", data)
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Config.Env != "qa" {
		t.Fatalf("env = %q, want qa", p.Config.Env)
	}
}

func TestImportDetectsPostmanCollections(t *testing.T) {
	dir := t.TempDir()
	col := filepath.Join(dir, "c.postman_collection.json")
	mustWrite(t, col, `{"info": {"name": "c", "schema": "https://schema.getpostman.com/json/collection/v2.1.0/collection.json"}, "item": [{"name": "ping", "request": "https://x/ping", "event": [{"listen": "test", "script": {"exec": ["pm.response.to.have.status(200);", "pm.foo();"]}}]}]}`)
	env := filepath.Join(dir, "dev.postman_environment.json")
	mustWrite(t, env, `{"name": "dev", "values": [{"key": "a", "value": "1", "enabled": true}], "_postman_variable_scope": "environment"}`)
	exec := func(args ...string) (string, int) {
		app := New()
		var stdout, stderr bytes.Buffer
		app.Stdout, app.Stderr = &stdout, &stderr
		code := app.Execute(context.Background(), args)
		return stdout.String() + stderr.String(), code
	}
	out, code := exec("import", col, "-o", filepath.Join(dir, "out"), "--postman-env", env)
	if code != 0 || !strings.Contains(out, "wrote "+filepath.Join(dir, "out", "c.http")) || !strings.Contains(out, "note  ping: pm.foo();:") || !strings.Contains(out, "1 request(s) generated") {
		t.Fatalf("import:\n%s", out)
	}
	if got := mustReadFile(t, filepath.Join(dir, "out", "apic.yaml")); !strings.Contains(got, "env: dev\n") {
		t.Errorf("apic.yaml = %q", got)
	}
	out, code = exec("--json", "import", col, "-o", filepath.Join(dir, "out2"))
	if code != 0 || !strings.Contains(out, `"unsupported"`) || !strings.Contains(out, `"requests": 1`) {
		t.Fatalf("import --json:\n%s", out)
	}
	if out, code = exec("import", env, "-o", dir); code != 2 || !strings.Contains(out, "is a Postman environment") {
		t.Errorf("an environment file alone: %d %s", code, out)
	}
	spec := filepath.Join(dir, "openapi.yaml")
	mustWrite(t, spec, "openapi: 3.0.0\ninfo: {title: t, version: '1'}\npaths: {}\n")
	if out, code = exec("import", spec, "--postman-env", env, "-o", dir); code != 2 || !strings.Contains(out, "--postman-env goes with") {
		t.Errorf("postman env with OpenAPI: %d %s", code, out)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestImportCurlAppendsARequest(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "http-client.env.json"), `{"dev": {"baseUrl": "https://api.example.com"}}`)
	mustWrite(t, filepath.Join(dir, "todos.http"), "### existing\n# @name post-todos\nPOST {{baseUrl}}/todos\n")
	exec := func(stdin string, args ...string) (string, string, int) {
		app := New()
		var stdout, stderr bytes.Buffer
		app.Stdout, app.Stderr, app.Stdin = &stdout, &stderr, strings.NewReader(stdin)
		code := app.Execute(context.Background(), append([]string{"-C", dir, "--env", "dev"}, args...))
		return stdout.String(), stderr.String(), code
	}
	cmd := `curl -X POST https://api.example.com/todos -H "Content-Type: application/json" -d '{"title":"x"}' --bogus`
	out, errOut, code := exec("", "import", "--curl", cmd, "--into", "todos.http")
	if code != 0 || out != "added post-todos-2 to todos.http\n" || !strings.Contains(errOut, "note: unknown flag --bogus") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	got := mustReadFile(t, filepath.Join(dir, "todos.http"))
	want := "### existing\n# @name post-todos\nPOST {{baseUrl}}/todos\n\n### POST /todos\n# @name post-todos-2\n# @assert status == 200\nPOST {{baseUrl}}/todos\nContent-Type: application/json\n\n{\"title\":\"x\"}\n"
	if got != want {
		t.Errorf("file:\n%s\nwant:\n%s", got, want)
	}
	// Printed without --into, read from stdin, named explicitly, as JSON.
	out, _, code = exec("curl https://api.example.com/health", "--json", "import", "--curl", "-", "--name", "ping")
	if code != 0 || !strings.Contains(out, `"name": "ping"`) || !strings.Contains(out, `GET {{baseUrl}}/health`) || !strings.Contains(out, `"warnings": []`) {
		t.Fatalf("stdin + json: code=%d out=%s", code, out)
	}
	if out, _, code = exec("", "import", "--curl", "curl -H 'a: b'"); code != 2 || out != "" {
		t.Errorf("no URL: code=%d out=%q", code, out)
	}
	if _, errOut, code = exec("", "import", "openapi.yaml", "--into", "x.http"); code != 2 || !strings.Contains(errOut, "--into and --name go with --curl") {
		t.Errorf("--into without --curl: code=%d err=%q", code, errOut)
	}
}

func TestImportCurlBodyThatSplitsTheBlockGoesToASideFile(t *testing.T) {
	dir := t.TempDir()
	app := New()
	var stdout, stderr bytes.Buffer
	app.Stdout, app.Stderr = &stdout, &stderr
	if code := app.Execute(context.Background(), []string{"-C", dir, "import", "--curl", "curl -d '### heading\ntext' https://x/notes", "--into", "notes.http"}); code != 0 {
		t.Fatalf("code=%d %s%s", code, stdout.String(), stderr.String())
	}
	got := mustReadFile(t, filepath.Join(dir, "notes.http"))
	if !strings.Contains(got, "\n< ./post-notes.body.txt\n") || strings.Contains(got, "### heading") {
		t.Errorf("file:\n%s", got)
	}
	if side := mustReadFile(t, filepath.Join(dir, "post-notes.body.txt")); side != "### heading\ntext" {
		t.Errorf("side file = %q", side)
	}
	p, err := project.Load(dir)
	if err != nil || len(p.Requests()) != 1 || len(p.Validate()) != 0 {
		t.Errorf("project: %v %d %v", err, len(p.Requests()), p.Validate())
	}
	app = New() // flags are per command tree
	stdout.Reset()
	stderr.Reset()
	app.Stdout, app.Stderr = &stdout, &stderr
	if code := app.Execute(context.Background(), []string{"-C", dir, "import", "--curl", "curl -d '< 5 items' https://x/notes"}); code != 0 || !strings.Contains(stderr.String(), "use --into") {
		t.Errorf("without --into: code=%d err=%s", code, stderr.String())
	}
}

// After apic init the default api.http exists, so importing a document
// whose operations have no tag writes nothing: the output says so and says
// what to do, and -o names the directory to list.
func TestImportExplainsCollisionAndSubdirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	mustWrite(t, dir+"/api.http", "### One\n# @name one\nGET http://example.com/\n")
	mustWrite(t, dir+"/spec.yaml", "openapi: 3.0.3\ninfo: {title: T, version: \"1\"}\nservers: [{url: http://localhost:9}]\npaths:\n  /pets:\n    get:\n      responses:\n        \"200\": {description: ok}\n")
	run := func(args ...string) string {
		a := New()
		var out bytes.Buffer
		a.Stdout, a.Stderr = &out, &out
		if code := a.Execute(context.Background(), args); code != 0 {
			t.Fatalf("%v: code=%d %s", args, code, out.String())
		}
		return out.String()
	}
	if out := run("import", "spec.yaml"); !strings.Contains(out, "nothing generated") || !strings.Contains(out, "--force") {
		t.Fatalf("collision: %s", out)
	}
	if out := run("import", "spec.yaml", "-o", "pets"); !strings.Contains(out, "apic list -C pets") || !strings.Contains(out, "note  ") {
		t.Fatalf("subdirectory: %s", out)
	}
}

// A response body can hold a token or personal data, so a new project keeps
// none until its owner asks: init offers the line, commented out.
func TestInitLeavesTheResponseHistoryOff(t *testing.T) {
	dir := t.TempDir()
	app := New()
	var stdout, stderr bytes.Buffer
	app.Stdout = &stdout
	app.Stderr = &stderr
	if code := app.Execute(context.Background(), []string{"init", dir}); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "apic.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\n# history: 10\n") {
		t.Fatalf("apic.yaml should offer the history line commented out:\n%s", data)
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Config.History != 0 {
		t.Fatalf("history = %d in a new project, want 0", p.Config.History)
	}
}

// TestInitDoesNotWriteThroughASymlink: a link left at a starter file's name
// must not lead init to a file outside the project. Without --force the
// link is an existing file and is left alone; with it the link is replaced,
// and what it pointed at is untouched either way.
func TestInitDoesNotWriteThroughASymlink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "api.http")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("this system does not allow symlinks: %v", err)
	}
	for _, args := range [][]string{{"init", dir, "--no-skill", "--no-mcp"}, {"init", dir, "--no-skill", "--no-mcp", "--force"}} {
		app := New()
		var stdout, stderr bytes.Buffer
		app.Stdout = &stdout
		app.Stderr = &stderr
		if code := app.Execute(context.Background(), args); code != 0 {
			t.Fatalf("%v: code=%d stderr=%s", args, code, stderr.String())
		}
		if got, err := os.ReadFile(outside); err != nil || string(got) != "mine\n" {
			t.Fatalf("%v wrote through the link: %q, %v", args, got, err)
		}
	}
	if info, err := os.Lstat(link); err != nil || !info.Mode().IsRegular() {
		t.Errorf("--force should replace the link with the starter file: %v, %v", info, err)
	}
}
