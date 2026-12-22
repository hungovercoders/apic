package openapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const beers = `openapi: 3.0.3
info: {title: Beers, version: "1"}
servers: [{url: https://api.example.com/api}]
security: [{bearer: []}]
paths:
  /v0/beers:
    parameters:
      - {name: X-Trace, in: header, schema: {type: string, minLength: 4}}
    get:
      security: []
      parameters:
        - {name: limit, in: query, schema: {type: integer, minimum: 1, maximum: 50}}
        - {name: style, in: query, schema: {type: array, items: {type: string, enum: [ipa, stout]}}}
        - {name: after, in: query, required: true, schema: {type: string, format: date}}
      responses:
        "200": {description: ok}
    post:
      requestBody:
        required: true
        content:
          application/json:
            schema: {$ref: "#/components/schemas/NewBeer"}
      responses:
        "201": {description: made}
        "400": {description: bad}
    put:
      security: [{key: []}, {bearer: [], session: []}]
      requestBody:
        content:
          application/json: {schema: {type: object}}
          text/*: {}
      responses:
        "204": {description: done}
        "422": {description: unprocessable}
  /v0/beers/{beer_id}:
    get:
      parameters:
        - {name: beer_id, in: path, required: true, schema: {type: string, format: uuid}}
      responses:
        "200": {description: ok}
components:
  securitySchemes:
    bearer: {type: http, scheme: bearer}
    key: {type: apiKey, in: header, name: X-Api-Key}
    session: {type: apiKey, in: cookie, name: sid}
  schemas:
    NewBeer:
      type: object
      required: [id, name, style, abv]
      properties:
        id: {type: string, readOnly: true}
        name: {type: string}
        style: {type: string}
        abv: {type: number}
        brewed: {type: string, format: date-time}
`

// ask sends one request to a validating mock of the beers document.
func ask(t *testing.T, validate bool, method, target, body string, headers ...string) (int, string, []problem) {
	t.Helper()
	m, err := NewMock([]byte(beers))
	if err != nil {
		t.Fatal(err)
	}
	m.Validate = validate
	var reader *strings.Reader
	req := httptest.NewRequest(method, target, nil)
	if body != "" {
		reader = strings.NewReader(body)
		req = httptest.NewRequest(method, target, reader)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	var out struct {
		Error    string
		Problems []problem
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Error, out.Problems
}

func TestMockAnswersAnythingUnlessToldToValidate(t *testing.T) {
	if code, _, _ := ask(t, false, "POST", "/v0/beers", "{}"); code != http.StatusCreated {
		t.Errorf("a bad request without Validate: %d, want 201", code)
	}
	if code, _, _ := ask(t, false, "GET", "/v0/beers/123", ""); code != http.StatusOK {
		t.Errorf("a path that is no uuid without Validate: %d, want 200", code)
	}
}

func TestMockValidateRefusesWhatTheDocumentDoesNotAllow(t *testing.T) {
	const good = `{"name":"Citra","style":"ipa","abv":5.2,"brewed":"2026-12-01T10:00:00Z"}`
	json := []string{"Content-Type", "application/json"}
	bearer := []string{"Authorization", "Bearer abc"}
	both := append(append([]string{}, json...), bearer...)
	for _, c := range []struct {
		name, method, target, body string
		headers                    []string
		status                     int
		want                       []string // each is in the error
	}{
		{"a good request", "POST", "/v0/beers", good, both, 201, nil},
		{"under the server's path", "POST", "/api/v0/beers", good, both, 201, nil},
		{"no credentials and an empty object", "POST", "/v0/beers", "{}", json, 401,
			[]string{"security: the operation requires a bearer token in the Authorization header", `body: `, `"name"`, `"style"`, `"abv"`}},
		{"the read-only property is not required", "POST", "/v0/beers", `{"name":"a","style":"b"}`, both, 400, []string{`"abv"`}},
		{"no body", "POST", "/v0/beers", "", bearer, 400, []string{"body: is required"}},
		{"a body that is not JSON", "POST", "/v0/beers", "name=Citra", both, 400, []string{"body: is not JSON"}},
		{"an undocumented content type", "POST", "/v0/beers", good, append([]string{"Content-Type", "text/plain"}, bearer...), 400,
			[]string{"body: content type text/plain is not documented (documented: application/json)"}},
		{"a property of the wrong type", "POST", "/v0/beers", `{"name":"a","style":"b","abv":"strong"}`, both, 400, []string{"body: ", "abv"}},
		{"a date-time that is not one", "POST", "/v0/beers", `{"name":"a","style":"b","abv":1,"brewed":"yesterday"}`, both, 400, []string{"is not a date-time"}},
		{"basic where bearer is asked for", "POST", "/v0/beers", good, append([]string{"Authorization", "Basic abc"}, json...), 401, []string{"security: "}},

		{"a path parameter that is a uuid", "GET", "/v0/beers/3fa85f64-5717-4562-b3fc-2c963f66afa6", "", bearer, 200, nil},
		{"a path parameter that is not", "GET", "/v0/beers/123", "", bearer, 400, []string{`path parameter beer_id: "123" is not a uuid`}},
		{"under the server's path", "GET", "/api/v0/beers/123", "", bearer, 400, []string{"path parameter beer_id"}},

		{"an operation that asks for no credentials", "GET", "/v0/beers?after=2026-01-01", "", nil, 200, nil},
		{"a required query parameter left out", "GET", "/v0/beers", "", nil, 400, []string{"query parameter after: is required"}},
		{"a query parameter of the wrong type", "GET", "/v0/beers?after=2026-01-01&limit=many", "", nil, 400, []string{`query parameter limit: type: many has type "string", want "integer"`}},
		{"a query parameter out of range", "GET", "/v0/beers?after=2026-01-01&limit=51", "", nil, 400, []string{"query parameter limit: "}},
		{"a query parameter in range", "GET", "/v0/beers?after=2026-01-01&limit=50", "", nil, 200, nil},
		{"an array, repeated", "GET", "/v0/beers?after=2026-01-01&style=ipa&style=stout", "", nil, 200, nil},
		{"an array with a value outside its enum", "GET", "/v0/beers?after=2026-01-01&style=ipa&style=lager", "", nil, 400, []string{"query parameter style: "}},
		{"a date that is not one", "GET", "/v0/beers?after=soon", "", nil, 400, []string{`query parameter after: "soon" is not a date`}},
		{"a header parameter of the path item", "GET", "/v0/beers?after=2026-01-01", "", []string{"X-Trace", "abc"}, 400, []string{"header X-Trace: "}},

		{"either requirement: the key", "PUT", "/v0/beers", "", []string{"X-Api-Key", "k"}, 204, nil},
		{"either requirement: the token and the cookie", "PUT", "/v0/beers", "", append([]string{"Cookie", "sid=1"}, bearer...), 204, nil},
		{"half of a requirement", "PUT", "/v0/beers", "", bearer, 401,
			[]string{"the X-Api-Key header, or a bearer token in the Authorization header and the sid cookie"}},
		{"422 where 400 is not documented", "PUT", "/v0/beers", "[]", []string{"X-Api-Key", "k", "Content-Type", "application/json"}, 422, []string{"body: "}},
		{"a media range, which has no schema", "PUT", "/v0/beers", "anything", []string{"X-Api-Key", "k", "Content-Type", "text/csv"}, 204, nil},
	} {
		code, msg, problems := ask(t, true, c.method, c.target, c.body, c.headers...)
		if code != c.status {
			t.Errorf("%s: status %d, want %d: %s", c.name, code, c.status, msg)
			continue
		}
		if c.want == nil {
			continue
		}
		if !strings.HasPrefix(msg, c.method+" ") || !strings.Contains(msg, " does not match the document: ") || len(problems) == 0 {
			t.Errorf("%s: %q, %v", c.name, msg, problems)
		}
		for _, want := range c.want {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: the error lacks %q: %s", c.name, want, msg)
			}
		}
	}
}

// Prefer still picks a response once the request has passed, and a
// request that has not is refused whatever it prefers.
func TestMockValidateComesBeforePrefer(t *testing.T) {
	if code, _, _ := ask(t, true, "GET", "/v0/beers/123", "", "Authorization", "Bearer a", "Prefer", "code=200"); code != 400 {
		t.Errorf("a bad request that prefers 200: %d", code)
	}
	if code, _, _ := ask(t, true, "POST", "/v0/beers", `{"name":"a","style":"b","abv":1}`, "Authorization", "Bearer a", "Content-Type", "application/json", "Prefer", "code=400"); code != 400 {
		t.Errorf("a good request that prefers 400: %d", code)
	}
}

func TestMockValidateReportsASchemaItCannotUse(t *testing.T) {
	m, err := NewMock([]byte(`openapi: 3.0.3
info: {title: t, version: "1"}
paths:
  /a:
    post:
      requestBody:
        content:
          application/json:
            schema: {type: object, properties: {n: {pattern: "("}}}
      responses:
        "200": {description: ok}
`))
	if err != nil {
		t.Fatal(err)
	}
	m.Validate = true
	req := httptest.NewRequest("POST", "/a", strings.NewReader(`{"n":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "the schema of the request body cannot be used") {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
}

// The mock serves requests at once, and each schema is compiled the
// first time it is used: the race detector watches this one.
func TestMockValidateServesRequestsAtOnce(t *testing.T) {
	m, err := NewMock([]byte(beers))
	if err != nil {
		t.Fatal(err)
	}
	m.Validate = true
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("POST", "/v0/beers", strings.NewReader(`{"name":"a","style":"b","abv":1}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer a")
			rec := httptest.NewRecorder()
			m.ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated {
				t.Errorf("%d %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
}
