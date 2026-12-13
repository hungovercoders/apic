package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lintProject writes a project and returns what validate says of it, one
// line a diagnostic: path:line:col-end severity code.
func lintProject(t *testing.T, files map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range p.Validate() {
		if _, ok := httpfileCodes()[d.Code]; !ok {
			t.Errorf("code %q is not documented in httpfile.Codes", d.Code)
		}
		got = append(got, fmt.Sprintf("%s:%d:%d-%d %s %s", d.Path, d.Line, d.Column, d.EndColumn, d.Severity, d.Code))
	}
	return got
}

func sameLines(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("diagnostics:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

const untidy = `@baseUrl = https://api.example.com
@api_token = abc123
@tokenUrl = https://login.example.com/token

### Login
# @name Login_User
# @auth basic {{user}} hunter2
# @capture session_id = body.$.id
# @capture used = body.$.x
# @assert status == 200
POST {{baseUrl}}/login
Authorization: Bearer {{token}}

###
GET https://api.example.com/users/{{used}}
Authorization: Bearer abc.def
X-Api-Key: {{key}}
`

// A project with no lint section is told nothing new: the rules are
// opinions, and nobody asked.
func TestLintIsOffUntilAskedFor(t *testing.T) {
	sameLines(t, lintProject(t, map[string]string{"api.http": untidy}), nil)
}

// Each rule reports under its own code, at the text it is about, with
// the severity apic.yaml gave it.
func TestLintRules(t *testing.T) {
	got := lintProject(t, map[string]string{
		"api.http": untidy,
		"apic.yaml": `lint:
  rules:
    unnamed-request: warning
    no-assert: error
    literal-secret: error
    literal-host: warning
    unused-capture: warning
  names:
    request: kebab-case
    variable: camelCase
`,
	})
	sameLines(t, got, []string{
		"api.http:2:2-11 warning variable-name",
		"api.http:2:2-11 error literal-secret", // @api_token = abc123; @tokenUrl is not a secret
		"api.http:6:9-19 warning request-name",
		"api.http:7:24-31 error literal-secret", // the password of # @auth basic
		"api.http:8:12-22 warning variable-name",
		"api.http:8:12-22 warning unused-capture", // session_id; `used` is read by the second request
		"api.http:15:5-43 warning unnamed-request",
		"api.http:15:5-43 error no-assert",
		"api.http:15:13-28 warning literal-host",
		"api.http:16:16-30 error literal-secret", // Bearer abc.def; Bearer {{token}} and {{key}} are fine
	})
}

// A naming rule takes its severity from lint.rules when it is there, and
// a convention may be a regular expression.
func TestLintNamingSeverityAndPattern(t *testing.T) {
	http := "@Base = x\n\n### a\n# @name getUser\n# @assert status == 200\nGET {{Base}}/a\n\n### b\n# @name get-user\n# @assert status == 200\nGET {{Base}}/b\n"
	got := lintProject(t, map[string]string{
		"api.http":  http,
		"apic.yaml": "lint:\n  rules:\n    request-name: error\n    variable-name: off\n  names:\n    request: ^get[A-Z][a-z]+$\n    variable: snake_case\n",
	})
	sameLines(t, got, []string{"api.http:9:9-17 error request-name"})
}

// A capture read by a feature, or by a body file the request templates,
// is used.
func TestLintUnusedCaptureReadsFeaturesAndBodyFiles(t *testing.T) {
	got := lintProject(t, map[string]string{
		"apic.yaml":             "lint:\n  rules:\n    unused-capture: error\n",
		"api.http":              "### a\n# @name a\n# @capture inFeature = body.$.a\n# @capture inBody = body.$.b\n# @capture nowhere = body.$.c\nGET https://example.com\n\n### b\n# @name b\nPOST https://example.com\n\n<@ ./body.json\n",
		"body.json":             `{"b": "{{inBody}}"}`,
		"features/flow.feature": "Feature: f\n  Scenario: s\n    Then the id is \"{{inFeature}}\"\n",
	})
	sameLines(t, got, []string{"api.http:5:12-19 error unused-capture"})
}

// A lint section that cannot be acted on says so, on apic.yaml.
func TestLintConfigMistakes(t *testing.T) {
	got := lintProject(t, map[string]string{
		"api.http": "### a\n# @name a\nGET https://example.com\n",
		"apic.yaml": `lint:
  rules:
    nope: warning
    no-assert: loud
    request-name: error
  names:
    variable: "(["
`,
	})
	sameLines(t, got, []string{
		"apic.yaml:0:0-0 error bad-lint", // an unknown rule
		"apic.yaml:0:0-0 error bad-lint", // a level that is not one
		"apic.yaml:0:0-0 error bad-lint", // request-name with no convention
		"apic.yaml:0:0-0 error bad-lint", // a pattern that does not compile
	})
}

func TestLiteral(t *testing.T) {
	for value, want := range map[string]bool{
		"abc123":                    true,
		"Bearer abc.def":            true,
		"Bearer {{token}}":          false,
		"Basic {{user}}:{{pass}}":   false,
		"{{$dotenv API_TOKEN}}":     false,
		"":                          false,
		"sid={{session}}; theme=x":  true,
		"{{ token }}":               false,
		"Token {{a}}{{b}}":          false,
		"prefix-{{token}}":          true,
		"{{login.response.body.$}}": false,
	} {
		if got := literal(value); got != want {
			t.Errorf("literal(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestSecretName(t *testing.T) {
	for name, want := range map[string]bool{
		"token": true, "apiKey": true, "api_key": true, "clientSecret": true, "PASSWORD": true, "X-Auth-Token": true,
		"tokenUrl": false, "apiKeyHeader": false, "baseUrl": false, "tokenType": false, "userId": false,
	} {
		if got := secretName(name); got != want {
			t.Errorf("secretName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestLiteralHost(t *testing.T) {
	for url, want := range map[string]string{
		"https://api.example.com/users":   "api.example.com",
		"http://localhost:8080":           "localhost:8080",
		"{{baseUrl}}/users":               "",
		"https://{{host}}/users":          "",
		"https://api.{{env}}.example.com": "",
		"/users":                          "",
	} {
		if got := literalHost(url); got != want {
			t.Errorf("literalHost(%q) = %q, want %q", url, got, want)
		}
	}
}
