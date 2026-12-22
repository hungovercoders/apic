package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hungovercoders/apic/internal/project"
)

const todosAPI = `openapi: 3.0.3
info: {title: Todos, version: "1"}
paths:
  /todos/{id}:
    get:
      responses:
        "200":
          description: One todo
          content:
            application/json:
              schema:
                type: object
                required: [id, title]
                properties:
                  id: {type: integer}
                  title: {type: string}
        "404":
          description: Not there
`

// contractProject is a project whose requests go to a server that answers
// /todos/1 as documented, /todos/2 with the wrong type, /todos/3 with a
// status the document does not have, and /token outside the document.
func contractProject(t *testing.T, config string) *project.Project {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/todos/1":
			_, _ = w.Write([]byte(`{"id": 1, "title": "milk"}`))
		case "/todos/2":
			_, _ = w.Write([]byte(`{"id": "s3cret", "title": "milk"}`))
		case "/todos/3":
			w.WriteHeader(http.StatusInternalServerError)
		case "/moved":
			http.Redirect(w, r, "/todos/2", http.StatusFound)
		default:
			_, _ = w.Write([]byte(`{"token": "t"}`))
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	files := map[string]string{
		"openapi.yaml": todosAPI,
		"api.http": `
# @name good
# @assert status == 200
GET ` + srv.URL + `/todos/1

###
# @name wrong-type
GET ` + srv.URL + `/todos/2

###
# @name wrong-status
GET ` + srv.URL + `/todos/3

###
# @name moved
GET ` + srv.URL + `/moved

###
# @name token
GET ` + srv.URL + `/token
`,
	}
	if config != "" {
		files["apic.yaml"] = config
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func runNamed(t *testing.T, r *Runner, name string) *Result {
	t.Helper()
	req, err := r.Project.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// With `openapi:` in apic.yaml every response is checked against the
// document and reported beside the request's own assertions.
func TestResponsesAreCheckedAgainstTheOpenAPIDocument(t *testing.T) {
	p := contractProject(t, "openapi: openapi.yaml\n")
	r, err := New(p, Options{NoSession: true})
	if err != nil {
		t.Fatal(err)
	}

	good := runNamed(t, r, "good")
	if !good.OK || len(good.Asserts) != 2 || good.Asserts[1].Expr != "openapi GET /todos/{id}" || !good.Asserts[1].Pass {
		t.Fatalf("good: %+v", good.Asserts)
	}

	wrong := runNamed(t, r, "wrong-type")
	if wrong.OK || len(wrong.Asserts) != 1 {
		t.Fatalf("wrong-type: %+v", wrong)
	}
	if a := wrong.Asserts[0]; a.Pass || a.Error != "" || !strings.Contains(a.Actual, "id") {
		t.Errorf("wrong-type: %+v", a)
	}

	status := runNamed(t, r, "wrong-status")
	if a := status.Asserts[0]; status.OK || a.Error != "status 500 is not documented (documented: 200, 404)" {
		t.Errorf("wrong-status: %+v", a)
	}

	// A redirect is checked as the request that was answered.
	moved := runNamed(t, r, "moved")
	if moved.OK || moved.Asserts[0].Expr != "openapi GET /todos/{id}" {
		t.Errorf("moved: %+v", moved.Asserts)
	}

	// A path the document does not have is not its business.
	if token := runNamed(t, r, "token"); !token.OK || len(token.Asserts) != 0 {
		t.Errorf("token: %+v", token.Asserts)
	}
}

// What the body got wrong may quote the body, so --redact masks it; the
// operation and a status problem are not values and stay.
func TestRedactKeepsTheOperationAndHidesTheBody(t *testing.T) {
	p := contractProject(t, "openapi: openapi.yaml\n")
	r, err := New(p, Options{NoSession: true, Redact: true})
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(runNamed(t, r, "wrong-type"))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out); strings.Contains(s, "s3cret") || !strings.Contains(s, `"expr":"openapi GET /todos/{id}"`) {
		t.Errorf("redacted result: %s", s)
	}
	out, _ = json.Marshal(runNamed(t, r, "wrong-status"))
	if !strings.Contains(string(out), "status 500 is not documented") {
		t.Errorf("redacted status problem: %s", out)
	}
}

// The flag beats apic.yaml, --no-openapi beats both, and no document
// means no check.
func TestWhichOpenAPIDocumentIsUsed(t *testing.T) {
	p := contractProject(t, "")
	spec := filepath.Join(p.Root, "openapi.yaml")
	for name, tc := range map[string]struct {
		config  string
		opts    Options
		checked bool
	}{
		"none":           {},
		"the flag":       {opts: Options{OpenAPI: spec}, checked: true},
		"apic.yaml":      {config: "openapi.yaml", checked: true},
		"--no-openapi":   {config: "openapi.yaml", opts: Options{OpenAPI: spec, NoOpenAPI: true}},
		"flag over yaml": {config: "missing.yaml", opts: Options{OpenAPI: spec}, checked: true},
	} {
		p.Config.OpenAPI = tc.config
		tc.opts.NoSession = true
		r, err := New(p, tc.opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := len(runNamed(t, r, "good").Asserts) == 2; got != tc.checked {
			t.Errorf("%s: checked = %v, want %v", name, got, tc.checked)
		}
	}
}

// A document that cannot be used stops the run before anything is sent,
// with its own code.
func TestAnUnusableOpenAPIDocumentStopsTheRun(t *testing.T) {
	p := contractProject(t, "")
	if err := os.WriteFile(filepath.Join(p.Root, "bad.yaml"), []byte("swagger: \"2.0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, config := range []string{"missing.yaml", "bad.yaml", "../outside.yaml"} {
		p.Config.OpenAPI = config
		_, err := New(p, Options{NoSession: true})
		var ue *UsageError
		if !errors.As(err, &ue) || ue.Code != CodeOpenAPI {
			t.Errorf("%s: %v", config, err)
		}
	}
}

// prefixedProject is a project whose API is served under a prefix the
// document does not name, as a local emulator serves one, with a token
// endpoint outside it. {{base}} holds where the API is.
func prefixedProject(t *testing.T, config string) *project.Project {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_aws/execute-api/abc123/todos/1":
			_, _ = w.Write([]byte(`{"id": 1, "title": "milk"}`))
		case "/_aws/execute-api/abc123/todos/2":
			_, _ = w.Write([]byte(`{"id": "two", "title": "milk"}`))
		default:
			_, _ = w.Write([]byte(`{"token": "t"}`))
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	files := map[string]string{
		"openapi.yaml": todosAPI,
		"apic.yaml":    "openapi: openapi.yaml\n" + config,
		"api.http": `@base = ` + srv.URL + `/_aws/execute-api/abc123
@prefix = /_aws/execute-api/abc123

# @name good
GET {{base}}/todos/1

###
# @name wrong-type
GET {{base}}/todos/2

###
# @name token
GET ` + srv.URL + `/token
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// An API served under a prefix the document does not name matches none
// of its paths. That is said, on every result, for as long as nothing
// has been checked: a check that checked nothing is not a pass.
func TestAResponseUnderNoPathIsWarnedOfWhileNothingWasChecked(t *testing.T) {
	r, err := New(prefixedProject(t, ""), Options{NoSession: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"good", "wrong-type", "token"} {
		res := runNamed(t, r, name)
		if !res.OK || len(res.Asserts) != 0 || len(res.Warnings) != 1 {
			t.Fatalf("%s: %+v, warnings %q", name, res.Asserts, res.Warnings)
		}
		w := res.Warnings[0]
		if !strings.HasPrefix(w, UncheckedPrefix+"no path of the document matches GET /") || !strings.Contains(w, "--openapi-base") {
			t.Errorf("%s: %s", name, w)
		}
	}
	out, err := json.Marshal(runNamed(t, r, "good"))
	if err != nil || !strings.Contains(string(out), `"warnings":["openapi: not checked: no path of the document matches GET /_aws/execute-api/abc123/todos/1`) {
		t.Errorf("the JSON: %s %v", out, err)
	}
}

// Once a response has been checked, a path outside the document is what
// it usually is, a token endpoint, and is left alone; and a run with no
// document warns of nothing.
func TestAResponseUnderNoPathIsLeftAloneOnceOneWasChecked(t *testing.T) {
	r, err := New(prefixedProject(t, "openapiBase: '{{base}}'\n"), Options{NoSession: true})
	if err != nil {
		t.Fatal(err)
	}
	if res := runNamed(t, r, "token"); len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "is not under the base") {
		t.Errorf("token, before anything matched: %q", res.Warnings)
	}
	if res := runNamed(t, r, "good"); !res.OK || len(res.Asserts) != 1 || len(res.Warnings) != 0 {
		t.Errorf("good: %+v %q", res.Asserts, res.Warnings)
	}
	if res := runNamed(t, r, "token"); !res.OK || len(res.Asserts) != 0 || len(res.Warnings) != 0 {
		t.Errorf("token, after: %+v %q", res.Asserts, res.Warnings)
	}
	none, err := New(prefixedProject(t, ""), Options{NoSession: true, NoOpenAPI: true})
	if err != nil {
		t.Fatal(err)
	}
	if res := runNamed(t, none, "good"); len(res.Warnings) != 0 {
		t.Errorf("--no-openapi: %q", res.Warnings)
	}
}

// The base says where the document's paths sit: a URL or a path, from
// the flag or apic.yaml, with variables filled in for the request.
func TestTheOpenAPIBase(t *testing.T) {
	for name, tc := range map[string]struct{ config, flag string }{
		"a variable holding a URL, in apic.yaml": {config: "openapiBase: '{{base}}'\n"},
		"a variable holding a path, by flag":     {flag: "{{prefix}}"},
		"a path, by flag":                        {flag: "/_aws/execute-api/abc123/"},
		"a URL, by flag":                         {flag: "https://example.com/_aws/execute-api/abc123"},
		"the flag beats apic.yaml":               {config: "openapiBase: /elsewhere\n", flag: "{{base}}"},
	} {
		r, err := New(prefixedProject(t, tc.config), Options{NoSession: true, OpenAPIBase: tc.flag})
		if err != nil {
			t.Fatal(err)
		}
		good := runNamed(t, r, "good")
		if !good.OK || len(good.Asserts) != 1 || good.Asserts[0].Expr != "openapi GET /todos/{id}" || !good.Asserts[0].Pass || len(good.Warnings) != 0 {
			t.Errorf("%s: good: %+v %q", name, good.Asserts, good.Warnings)
		}
		if wrong := runNamed(t, r, "wrong-type"); wrong.OK || len(wrong.Asserts) != 1 || wrong.Asserts[0].Pass {
			t.Errorf("%s: wrong-type: %+v", name, wrong.Asserts)
		}
	}
}

// A base that cannot be used fails the request: left unsaid, the check
// would check nothing again.
func TestAnOpenAPIBaseThatCannotBeUsedFailsTheRequest(t *testing.T) {
	for flag, want := range map[string]string{
		"{{nope}}":    "the base {{nope}} cannot be used",
		"execute-api": "is not a URL or a path: a path starts with /",
		"http://[::1": "is not a URL or a path",
	} {
		r, err := New(prefixedProject(t, ""), Options{NoSession: true, OpenAPIBase: flag})
		if err != nil {
			t.Fatal(err)
		}
		res := runNamed(t, r, "good")
		if res.OK || len(res.Asserts) != 1 || res.Asserts[0].Pass || !strings.Contains(res.Asserts[0].Error, want) {
			t.Errorf("%s: %+v", flag, res.Asserts)
		}
	}
}

func TestUnderBase(t *testing.T) {
	for _, c := range [][3]string{
		{"/a/b/todos/1", "/a/b", "/todos/1"},
		{"/a/b", "/a/b", ""},
		{"/a/bee/todos", "/a/b", "/a/bee/todos"},
		{"/token", "/a/b", "/token"},
		{"/todos/1", "", "/todos/1"},
	} {
		if got := underBase(c[0], c[1]); got != c[2] {
			t.Errorf("underBase(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// The warning names the request's path, so --redact masks in it the
// secret it masks in the URL.
func TestRedactMasksASecretInTheUncheckedPath(t *testing.T) {
	p := prefixedProject(t, "")
	if err := os.WriteFile(filepath.Join(p.Root, "http-client.private.env.json"), []byte(`{"dev": {"key": "s3cr3t-key"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	api, err := os.ReadFile(filepath.Join(p.Root, "api.http"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Root, "api.http"), append(api, "\n###\n# @name keyed\nGET {{base}}/keys/{{key}}/todos\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err = project.Load(p.Root)
	if err != nil {
		t.Fatal(err)
	}
	for _, redact := range []bool{false, true} {
		r, err := New(p, Options{Env: "dev", NoSession: true, Redact: redact})
		if err != nil {
			t.Fatal(err)
		}
		res := runNamed(t, r, "keyed")
		if len(res.Warnings) != 1 || strings.Contains(res.Warnings[0], "s3cr3t-key") == redact || redact != strings.Contains(res.Warnings[0], "/keys/***/todos") {
			t.Errorf("redact %v: %q", redact, res.Warnings)
		}
	}
}
