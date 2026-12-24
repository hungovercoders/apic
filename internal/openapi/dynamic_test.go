package openapi

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// A document whose schemas use what dynamic mode reads. The two versions
// say the same in each version's spelling: 3.0's nullable and boolean
// exclusiveMinimum, 3.1's type list, numeric exclusiveMinimum, const and
// examples.
const dynamicCommon = `
info: {title: Shop, version: "1"}
paths:
  /orders:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: array
                maxItems: 2
                items: {$ref: "#/components/schemas/Order"}
              examples:
                one: {value: [{id: 0b6f2c1e-5f0a-4c53-9a5e-3f1d2b7c8a90, status: paid, total: 30, lines: []}]}
  /orders/{id}:
    get:
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Order"}
            text/plain:
              schema: {type: string}
              example: an order
        "404":
          description: missing
          content:
            application/json:
              schema:
                type: object
                required: [error]
                properties: {error: {type: string, minLength: 3, maxLength: 5}}
  /health:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              example: {status: ok}
  /codes:
    get:
      responses:
        "200":
          description: a code nothing here can write
          content:
            application/json:
              schema: {type: object, required: [code], properties: {code: {type: string, pattern: "^[A-Z]{3}$"}}}
              example: {code: ABC}
`

const dynamicSpec30 = "openapi: 3.0.3" + dynamicCommon + `
components:
  schemas:
    Order:
      type: object
      required: [id, status, total, lines]
      properties:
        id: {type: string, format: uuid}
        status: {type: string, enum: [pending, paid, shipped]}
        total: {type: number, minimum: 0, maximum: 500, multipleOf: 0.01}
        weight: {type: number, minimum: 0, exclusiveMinimum: true, maximum: 2}
        placedAt: {type: string, format: date-time}
        note: {type: string, nullable: true, minLength: 0, maxLength: 8}
        reference: {type: string, pattern: "^ORD-[0-9]{6}$", example: ORD-004821}
        secret: {type: string, writeOnly: true}
        lines:
          type: array
          items:
            type: object
            required: [sku, quantity]
            properties:
              sku: {type: string, minLength: 4, maxLength: 6}
              quantity: {type: integer, minimum: 1, maximum: 3}
              gift: {type: boolean}
        payment:
          oneOf:
            - {type: object, required: [card], properties: {card: {type: string, enum: [visa, mastercard]}}, additionalProperties: false}
            - {type: object, required: [iban], properties: {iban: {type: string, minLength: 15, maxLength: 34}}, additionalProperties: false}
        customer:
          allOf:
            - {type: object, required: [name], properties: {name: {type: string}}}
            - {type: object, properties: {email: {type: string, format: email}}}
`

const dynamicSpec31 = "openapi: 3.1.0" + dynamicCommon + `
components:
  schemas:
    Order:
      type: object
      required: [id, status, total, lines]
      properties:
        id: {type: string, format: uuid}
        status: {type: string, enum: [pending, paid, shipped]}
        total: {type: number, minimum: 0, maximum: 500, multipleOf: 0.01}
        weight: {type: number, exclusiveMinimum: 0, maximum: 2}
        placedAt: {type: string, format: date-time}
        note: {type: [string, "null"], minLength: 0, maxLength: 8}
        reference: {type: string, pattern: "^ORD-[0-9]{6}$", examples: [ORD-004821]}
        secret: {type: string, writeOnly: true}
        currency: {type: string, examples: [GBP, EUR, USD]}
        kind: {const: order}
        lines:
          type: array
          items:
            type: object
            required: [sku, quantity]
            properties:
              sku: {type: string, minLength: 4, maxLength: 6}
              quantity: {type: integer, minimum: 1, maximum: 3}
              gift: {type: boolean}
        payment:
          oneOf:
            - {type: object, required: [card], properties: {card: {type: string, enum: [visa, mastercard]}}, additionalProperties: false}
            - {type: object, required: [iban], properties: {iban: {type: string, minLength: 15, maxLength: 34}}, additionalProperties: false}
        customer:
          allOf:
            - {type: object, required: [name], properties: {name: {type: string}}}
            - {type: object, properties: {email: {type: string, format: email}}}
`

func dynamicMock(t *testing.T, spec string, seed uint64) (*Mock, *httptest.Server) {
	t.Helper()
	m, err := NewMock([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	m.Dynamic, m.Seed = true, seed
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return m, srv
}

func fetch(t *testing.T, url string, header ...string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(body)
}

// Every dynamic body is one the document allows, as `apic run --openapi`
// checks it, and over a few hundred of them every shape the schema
// allows turns up: each property with and without, each enum value, each
// oneOf branch, null, and each bound a schema states.
func TestDynamicBodiesAreValidAndVaried(t *testing.T) {
	for _, spec := range []string{dynamicSpec30, dynamicSpec31} {
		version := strings.SplitN(spec, "\n", 2)[0]
		t.Run(version, func(t *testing.T) {
			contract, err := NewContract([]byte(spec))
			if err != nil {
				t.Fatal(err)
			}
			_, srv := dynamicMock(t, spec, 1)
			var all strings.Builder
			for range 300 {
				for _, path := range []string{"/orders", "/orders/o-1"} {
					status, header, body := fetch(t, srv.URL+path)
					if f, checked := contract.Check(http.MethodGet, path, status, header, []byte(body)); !checked || !f.OK() {
						t.Fatalf("GET %s: the document refuses the body (%s %s):\n%s", path, f.Problem, f.Body, body)
					}
					all.WriteString(body)
				}
			}
			seen := all.String()
			want := []string{
				`"status": "pending"`, `"status": "paid"`, `"status": "shipped"`, // each enum value
				`"card": "visa"`, `"card": "mastercard"`, `"iban": "`, // each oneOf branch
				`"note": null`, `"note": ""`, `"note": "`, // null, and the shortest a string may be
				`"quantity": 1,`, `"quantity": 3,`, `"quantity": 1` + "\n", // each bound, and a line with and without gift
				`"total": 0,`, `"total": 500,`,
				`"weight": 2`, `"lines": []`, "[]\n", // a bound that is allowed, and empty lists
				`"reference": "ORD-004821"`,    // a pattern keeps its example
				`"name": "`, `"email": "user-`, // both allOf branches
			}
			if strings.HasPrefix(version, "openapi: 3.1") {
				want = append(want, `"currency": "GBP"`, `"currency": "EUR"`, `"currency": "USD"`, `"kind": "order"`)
			}
			for _, w := range want {
				if !strings.Contains(seen, w) {
					t.Errorf("no body had %s", w)
				}
			}
			for _, never := range []string{`"weight": 0,`, `"weight": 0` + "\n", `"secret"`, `"quantity": 0`, `"quantity": 4`} {
				if strings.Contains(seen, never) {
					t.Errorf("a body had %s", never)
				}
			}
			if !regexp.MustCompile(`"id": "[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"`).MatchString(seen) {
				t.Error("no id is a version 4 uuid")
			}
			if !regexp.MustCompile(`"placedAt": "20\d\d-\d\d-\d\dT\d\d:\d\d:\d\dZ"`).MatchString(seen) {
				t.Error("no placedAt is a date-time")
			}
			// Every order has its required properties; an optional one comes and goes.
			orders := strings.Count(seen, `"id": "`)
			if n := strings.Count(seen, `"placedAt": "`); n == 0 || n == orders {
				t.Errorf("placedAt is in %d of %d orders: an optional property should come and go", n, orders)
			}
			if n := strings.Count(seen, `"total": `); n != orders {
				t.Errorf("total is in %d of %d orders: a required property is always there", n, orders)
			}
		})
	}
}

// The same seed gives a route's nth dynamic request the same body,
// whatever was asked of other routes in between; another seed, other
// bodies.
func TestDynamicSeedRepeatsARun(t *testing.T) {
	run := func(seed uint64, between bool) []string {
		_, srv := dynamicMock(t, dynamicSpec30, seed)
		var bodies []string
		for range 5 {
			_, _, body := fetch(t, srv.URL+"/orders/o-1")
			bodies = append(bodies, body)
			if between {
				fetch(t, srv.URL+"/orders")
				fetch(t, srv.URL+"/health")
			}
		}
		return bodies
	}
	first, again, other := run(42, false), run(42, true), run(43, false)
	for i := range first {
		if first[i] != again[i] {
			t.Errorf("request %d differs between two runs with seed 42:\n%s\n%s", i+1, first[i], again[i])
		}
	}
	if strings.Join(first, "") == strings.Join(other, "") {
		t.Error("seeds 42 and 43 gave the same bodies")
	}
	if first[0] == first[1] && first[1] == first[2] {
		t.Errorf("three requests gave one body:\n%s", first[0])
	}
}

// Prefer: dynamic asks for one request what the mock does or does not do
// for them all; a named example is served as it is; and where nothing
// can be made from a schema the example is the answer.
func TestDynamicPreferAndFallBack(t *testing.T) {
	static, err := NewMock([]byte(dynamicSpec30))
	if err != nil {
		t.Fatal(err)
	}
	plain := httptest.NewServer(static)
	defer plain.Close()
	_, dyn := dynamicMock(t, dynamicSpec30, 7)

	const example = `"id": "0b6f2c1e-5f0a-4c53-9a5e-3f1d2b7c8a90"`
	cases := []struct {
		name   string
		url    string
		header []string
		status int
		has    string
		hasNot string
	}{
		{"a mock that is not dynamic serves the example", plain.URL + "/orders", nil, 200, example, ""},
		{"dynamic=true on it makes a body", plain.URL + "/orders", []string{"Prefer", "dynamic=true"}, 200, "", example},
		{"and so does a bare dynamic", plain.URL + "/orders", []string{"Prefer", "dynamic"}, 200, "", example},
		{"a dynamic mock makes a body", dyn.URL + "/orders", nil, 200, "", example},
		{"dynamic=false on it serves the example", dyn.URL + "/orders", []string{"Prefer", "dynamic=false"}, 200, example, ""},
		{"a named example is served as it is", dyn.URL + "/orders", []string{"Prefer", "example=one"}, 200, example, ""},
		{"another code's body is made from its schema", dyn.URL + "/orders/o-1", []string{"Prefer", "code=404"}, 404, `"error": "`, ""},
		{"a value that is neither is refused", dyn.URL + "/orders", []string{"Prefer", "dynamic=maybe"}, 406, "Prefer: dynamic=maybe is neither true nor false", ""},
		{"a response with no schema keeps its example", dyn.URL + "/health", nil, 200, `"status": "ok"`, ""},
		{"a body that is not JSON keeps its example", dyn.URL + "/orders/o-1", []string{"Accept", "text/plain"}, 200, "an order", ""},
		{"a schema nothing can be made for keeps its example", dyn.URL + "/codes", nil, 200, `"code": "ABC"`, ""},
	}
	for _, c := range cases {
		status, _, body := fetch(t, c.url, c.header...)
		if status != c.status || !strings.Contains(body, c.has) || (c.hasNot != "" && strings.Contains(body, c.hasNot)) {
			t.Errorf("%s: %d %s", c.name, status, body)
		}
	}
}

// Text in the shape of each format, under names and addresses kept for
// documentation.
func TestDynamicFormats(t *testing.T) {
	shapes := map[string]string{
		"uuid":      `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
		"date-time": `^20[23]\d-\d\d-\d\dT\d\d:\d\d:\d\dZ$`,
		"date":      `^20[23]\d-\d\d-\d\d$`,
		"time":      `^\d\d:\d\d:\d\dZ$`,
		"email":     `^user-\d+@example\.com$`,
		"uri":       `^https://example\.com/\d+$`,
		"url":       `^https://example\.com/\d+$`,
		"hostname":  `^host-\d+\.example\.com$`,
		"ipv4":      `^192\.0\.2\.\d{1,3}$`,
		"ipv6":      `^2001:db8::[0-9a-f]{1,4}$`,
		"byte":      `^[A-Za-z0-9+/]+=*$`,
	}
	for format, shape := range shapes {
		re := regexp.MustCompile(shape)
		for seed := range uint64(50) {
			g := &generator{r: newRNG(seed, "GET /", 1, 0)}
			if got, ok := g.formatted(format); !ok || !re.MatchString(got) {
				t.Errorf("%s: %q (ok=%v) is not %s", format, got, ok, shape)
			}
		}
	}
	if got, ok := (&generator{r: newRNG(1, "GET /", 1, 0)}).formatted("password"); ok {
		t.Errorf("password is not a shape to write, got %q", got)
	}
}

// Numbers keep to their range and their multipleOf in each spelling of
// an exclusive bound, with a side left open and with none.
func TestDynamicNumbers(t *testing.T) {
	cases := []struct {
		schema string
		ok     func(v float64) bool
	}{
		{`{type: integer}`, func(v float64) bool { return v >= 0 && v <= 1000 }},
		{`{type: integer, minimum: 10}`, func(v float64) bool { return v >= 10 && v <= 1010 }},
		{`{type: integer, maximum: -5}`, func(v float64) bool { return v >= -1005 && v <= -5 }},
		{`{type: integer, minimum: 1, maximum: 9, multipleOf: 3}`, func(v float64) bool { return v == 3 || v == 6 || v == 9 }},
		{`{type: integer, minimum: 0, exclusiveMinimum: true, maximum: 2, exclusiveMaximum: true}`, func(v float64) bool { return v == 1 }},
		{`{type: integer, exclusiveMinimum: 0, exclusiveMaximum: 2}`, func(v float64) bool { return v == 1 }},
		{`{type: integer, minimum: 7, maximum: 7}`, func(v float64) bool { return v == 7 }},
		{`{type: number}`, func(v float64) bool { return v >= 0 && v <= 1000 }},
		{`{type: number, minimum: 0.1, maximum: 0.3, multipleOf: 0.1}`, func(v float64) bool { return v == 0.1 || v == 0.2 || v == 0.3 }},
		{`{type: number, exclusiveMinimum: 0, exclusiveMaximum: 0.001}`, func(v float64) bool { return v > 0 && v < 0.001 }},
		{`{type: number, minimum: -1, maximum: 1}`, func(v float64) bool { return v >= -1 && v <= 1 }},
	}
	for _, c := range cases {
		d, err := parseDocument([]byte("openapi: 3.1.0\nx-schema: " + c.schema + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		schema := d.get(d.root, "x-schema")
		distinct := map[string]bool{}
		for seed := range uint64(200) {
			g := &generator{d: d, r: newRNG(seed, "GET /", 1, 0)}
			v, ok := g.value(schema, 0)
			var f float64
			switch n := v.(type) {
			case int64:
				f = float64(n)
			case float64:
				f = n
			default:
				ok = false
			}
			if !ok || !c.ok(f) {
				t.Errorf("%s: %v (ok=%v)", c.schema, v, ok)
				break
			}
			distinct[fmt.Sprint(v)] = true
		}
		if strings.Contains(c.schema, "multipleOf: 3") && len(distinct) != 3 {
			t.Errorf("%s: %d values, want all 3", c.schema, len(distinct))
		}
	}
}

// A list of unique items has no value twice, and as many as it must.
func TestDynamicUniqueItems(t *testing.T) {
	d, err := parseDocument([]byte("openapi: 3.1.0\nx-schema: {type: array, uniqueItems: true, minItems: 3, maxItems: 3, items: {type: string, enum: [a, b, c]}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for seed := range uint64(100) {
		g := &generator{d: d, r: newRNG(seed, "GET /", 1, 0)}
		v, _ := g.value(d.get(d.root, "x-schema"), 0)
		list, _ := v.([]any)
		seen := map[any]bool{}
		for _, item := range list {
			seen[item] = true
		}
		if len(list) != 3 || len(seen) != 3 {
			t.Fatalf("seed %d: %v", seed, list)
		}
	}
}

// A schema that holds itself ends, and requests made at once each get a
// body: the document is read by one of them at a time.
func TestDynamicRecursionAndConcurrency(t *testing.T) {
	_, srv := dynamicMock(t, `
openapi: 3.0.3
info: {title: Tree, version: "1"}
paths:
  /tree:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Node"}
components:
  schemas:
    Node:
      type: object
      required: [name]
      properties:
        name: {type: string}
        children: {type: array, items: {$ref: "#/components/schemas/Node"}}
`, 3)
	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, _, body := fetch(t, srv.URL+"/tree"); status != 200 || !strings.Contains(body, `"name": "`) {
				t.Errorf("%d %s", status, body)
			}
		}()
	}
	wg.Wait()
}
