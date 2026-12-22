package openapi

import (
	"net/http"
	"strings"
	"testing"
)

const contractDoc = `openapi: 3.0.3
info: {title: Todos, version: "1"}
servers:
  - url: https://api.example.com/v1
paths:
  /todos:
    get:
      responses:
        "200":
          description: The todos
          content:
            application/json:
              schema:
                type: array
                items: {$ref: "#/components/schemas/Todo"}
        "4XX":
          description: A problem
          content:
            application/problem+json:
              schema: {$ref: "#/components/schemas/Problem"}
    post:
      responses:
        "201":
          description: Created
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Todo"}
        default:
          description: Anything else
  /todos/mine:
    get:
      responses:
        "200":
          description: Mine
          content:
            text/plain: {}
  /todos/{id}:
    get:
      responses:
        "200":
          description: One todo
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Todo"}
        "404":
          description: Not there
    delete:
      responses:
        "204":
          description: Gone
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Todo"}
components:
  schemas:
    Todo:
      type: object
      required: [id, title, secret]
      properties:
        id: {type: integer, minimum: 0, exclusiveMinimum: true}
        title: {type: string}
        note: {type: string, nullable: true}
        secret: {type: string, writeOnly: true}
        parent:
          nullable: true
          allOf:
            - $ref: "#/components/schemas/Todo"
        tags:
          type: array
          items: {type: string, enum: [home, work], example: home}
    Problem:
      type: object
      required: [title]
      properties:
        title: {type: string}
`

func jsonHeader(contentType string) http.Header {
	h := http.Header{}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return h
}

func TestContractCheck(t *testing.T) {
	c, err := NewContract([]byte(contractDoc))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name        string
		method      string
		path        string
		status      int
		contentType string
		body        string
		operation   string // "" when the document has nothing to say
		problem     string // a part of Finding.Problem
		bodyProblem string // a part of Finding.Body
	}{
		{name: "a documented response", method: "GET", path: "/todos/7", status: 200, contentType: "application/json; charset=utf-8", body: `{"id":7,"title":"x"}`, operation: "GET /todos/{id}"},
		{name: "under the server's path", method: "GET", path: "/v1/todos/7", status: 200, contentType: "application/json", body: `{"id":7,"title":"x"}`, operation: "GET /todos/{id}"},
		{name: "a list", method: "get", path: "/todos", status: 200, contentType: "application/json", body: `[{"id":1,"title":"a","tags":["home"]}]`, operation: "GET /todos"},
		{name: "null where nullable", method: "GET", path: "/todos/7", status: 200, contentType: "application/json", body: `{"id":7,"title":"x","note":null,"parent":null}`, operation: "GET /todos/{id}"},
		{name: "a nested reference to itself", method: "GET", path: "/todos/7", status: 200, contentType: "application/json", body: `{"id":7,"title":"x","parent":{"id":1,"title":"p"}}`, operation: "GET /todos/{id}"},
		{name: "a status that is not documented", method: "GET", path: "/todos/7", status: 500, operation: "GET /todos/{id}", problem: "status 500 is not documented (documented: 200, 404)"},
		{name: "a status under its class", method: "GET", path: "/todos", status: 429, contentType: "application/problem+json", body: `{"title":"slow down"}`, operation: "GET /todos"},
		{name: "a status under default", method: "POST", path: "/todos", status: 503, contentType: "text/html", body: "<p>no</p>", operation: "POST /todos"},
		{name: "a content type that is not documented", method: "GET", path: "/todos/7", status: 200, contentType: "text/html", body: "<p>hi</p>", operation: "GET /todos/{id}", problem: "content type text/html is not documented for 200 (documented: application/json)"},
		{name: "no body where one is documented", method: "GET", path: "/todos/7", status: 200, operation: "GET /todos/{id}", problem: "no body, where 200 documents application/json"},
		{name: "a body that is not JSON", method: "GET", path: "/todos/7", status: 200, contentType: "application/json", body: "<p>hi</p>", operation: "GET /todos/{id}", problem: "the body is not JSON"},
		{name: "a missing property", method: "GET", path: "/todos/7", status: 200, contentType: "application/json", body: `{"id":7}`, operation: "GET /todos/{id}", bodyProblem: "title"},
		{name: "a wrong type", method: "GET", path: "/todos/7", status: 200, contentType: "application/json", body: `{"id":"7","title":"x"}`, operation: "GET /todos/{id}", bodyProblem: "id"},
		{name: "an exclusive minimum", method: "GET", path: "/todos/7", status: 200, contentType: "application/json", body: `{"id":0,"title":"x"}`, operation: "GET /todos/{id}", bodyProblem: "id"},
		{name: "a value outside the enum", method: "GET", path: "/todos", status: 200, contentType: "application/json", body: `[{"id":1,"title":"a","tags":["pub"]}]`, operation: "GET /todos", bodyProblem: "tags"},
		{name: "a wrong nested object", method: "GET", path: "/todos/7", status: 200, contentType: "application/json", body: `{"id":7,"title":"x","parent":{"id":1}}`, operation: "GET /todos/{id}", bodyProblem: "missing properties"},
		{name: "a method that is not documented", method: "PUT", path: "/todos/7", status: 200, operation: "PUT /todos/{id}", problem: "PUT is not documented for /todos/{id} (documented: DELETE, GET)"},
		{name: "a literal path before a template", method: "GET", path: "/todos/mine", status: 200, contentType: "text/plain", body: "three", operation: "GET /todos/mine"},
		{name: "a 204 carries nothing", method: "DELETE", path: "/todos/7", status: 204, operation: "DELETE /todos/{id}"},
		{name: "a response with no content documented", method: "GET", path: "/todos/7", status: 404, contentType: "text/html", body: "<p>no</p>", operation: "GET /todos/{id}"},
		{name: "a path that is not the document's", method: "POST", path: "/oauth/token", status: 200},
		{name: "an OPTIONS the document does not describe", method: "OPTIONS", path: "/todos", status: 204},
		{name: "a HEAD the document does not describe", method: "HEAD", path: "/todos/7", status: 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, checked := c.Check(tc.method, tc.path, tc.status, jsonHeader(tc.contentType), []byte(tc.body))
			if checked != (tc.operation != "") {
				t.Fatalf("checked = %v, finding %+v", checked, f)
			}
			if f.Operation != tc.operation {
				t.Errorf("operation = %q, want %q", f.Operation, tc.operation)
			}
			if tc.problem == "" && f.Problem != "" || !strings.Contains(f.Problem, tc.problem) {
				t.Errorf("problem = %q, want %q", f.Problem, tc.problem)
			}
			if tc.bodyProblem == "" && f.Body != "" || !strings.Contains(f.Body, tc.bodyProblem) {
				t.Errorf("body = %q, want %q", f.Body, tc.bodyProblem)
			}
			if f.OK() != (tc.problem == "" && tc.bodyProblem == "") {
				t.Errorf("OK = %v for %+v", f.OK(), f)
			}
		})
	}
}

// OpenAPI 3.1 schemas are JSON Schema: a type may be a list, a number
// bounds exclusively, and the keys beside a $ref count.
func TestContractReadsOpenAPI31(t *testing.T) {
	c, err := NewContract([]byte(`openapi: 3.1.0
info: {title: T, version: "1"}
paths:
  /things/{id}:
    get:
      responses:
        "200":
          description: A thing
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Thing"
                required: [name]
components:
  schemas:
    Thing:
      type: object
      properties:
        name: {type: [string, "null"]}
        size: {type: number, exclusiveMinimum: 0}
`))
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]bool{
		`{"name":null,"size":1}`: true,
		`{"name":"a"}`:           true,
		`{"size":1}`:             false, // required sits beside the $ref
		`{"name":"a","size":0}`:  false,
		`{"name":3}`:             false,
	} {
		f, checked := c.Check("GET", "/things/1", 200, jsonHeader("application/json"), []byte(body))
		if !checked || f.OK() != want {
			t.Errorf("%s: OK = %v, want %v (%+v)", body, f.OK(), want, f)
		}
	}
}

func TestContractRefusesWhatItCannotRead(t *testing.T) {
	for name, doc := range map[string]string{
		"not OpenAPI":   `{"swagger": "2.0"}`,
		"no operations": "openapi: 3.0.3\npaths: {}\n",
		"an external reference": `openapi: 3.0.3
paths:
  /a:
    get:
      responses:
        "200": {description: ok}
components:
  schemas:
    A: {$ref: "other.yaml#/A"}
`,
	} {
		if _, err := NewContract([]byte(doc)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
