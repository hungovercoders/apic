// Checking a response against the OpenAPI 3 document that describes it,
// for `openapi:` in apic.yaml and `--openapi`.

package openapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"
)

// Contract is an OpenAPI 3 document read for checking responses: each
// operation's documented statuses, their media types and the schemas of
// their JSON bodies.
type Contract struct {
	d     *document
	paths []*contractPath
	defs  map[string]any // components/schemas as JSON Schema, shared by every body schema
}

// contractPath is one path template with the operations under it.
type contractPath struct {
	template string
	match    *regexp.Regexp
	params   int // the fewer, the more specific
	ops      map[string]*contractOp
}

type contractOp struct {
	responses []*contractResponse
}

type contractResponse struct {
	key   string // "200", "4XX" or "default"
	media []*contractMedia
}

// contractMedia is one content type of a response. Its schema is compiled
// the first time a body is checked against it.
type contractMedia struct {
	name     string // the media type alone, lower-case
	schema   *yaml.Node
	compiled bool
	resolved *jsonschema.Resolved
	err      error
}

// Finding is what checking one response found.
type Finding struct {
	// Operation is the documented operation the response was checked
	// against, as "GET /todos/{id}".
	Operation string
	// Problem says how the response's status or content type departs from
	// the document; it holds nothing from the response body.
	Problem string
	// Body says how the response body departs from its schema. It may
	// quote values from the body.
	Body string
}

// OK reports a response that is as the document describes it.
func (f Finding) OK() bool { return f.Problem == "" && f.Body == "" }

// NewContract reads an OpenAPI 3 document (YAML or JSON) for checking
// responses against it.
func NewContract(data []byte) (*Contract, error) {
	d, err := parseDocument(data)
	if err != nil {
		return nil, err
	}
	c := &Contract{d: d, defs: map[string]any{}}
	prefixes := d.serverPaths()
	for _, p := range d.entries(d.get(d.root, "paths")) {
		if !strings.HasPrefix(strings.TrimSpace(p.key), "/") {
			continue // an extension key, not a path
		}
		cp := &contractPath{template: cleanPath(p.key), match: contractRegexp(prefixes, p.key), params: strings.Count(p.key, "{"), ops: map[string]*contractOp{}}
		for _, e := range d.entries(p.value) {
			if httpMethods[e.key] {
				cp.ops[strings.ToUpper(e.key)] = d.contractOp(d.resolve(e.value))
			}
		}
		if len(cp.ops) > 0 {
			c.paths = append(c.paths, cp)
		}
	}
	if d.err != nil {
		return nil, d.err
	}
	if len(c.paths) == 0 {
		return nil, errors.New("the document declares no operations under paths")
	}
	// The most literal template wins, as the specification asks: /todos/mine
	// before /todos/{id}.
	sort.SliceStable(c.paths, func(i, j int) bool { return c.paths[i].params < c.paths[j].params })
	conv := &converter{d: d}
	for _, s := range d.entries(d.get(d.get(d.root, "components"), "schemas")) {
		c.defs[s.key] = conv.schema(s.value, 0)
	}
	if conv.err != nil {
		return nil, conv.err
	}
	return c, nil
}

// serverPaths are the paths of the document's server URLs ("/v1" for
// https://api.example.com/v1), which a request's path may start with.
func (d *document) serverPaths() []string {
	var out []string
	seen := map[string]bool{}
	for _, srv := range d.items(d.get(d.root, "servers")) {
		raw, err := d.resolveServerURL(srv)
		if err != nil || raw == "" {
			continue
		}
		// A relative server URL is a path already.
		path := raw
		if i := strings.Index(raw, "://"); i >= 0 {
			path = ""
			if j := strings.IndexByte(raw[i+3:], '/'); j >= 0 {
				path = raw[i+3+j:]
			}
		}
		path = strings.TrimRight(path, "/")
		if path != "" && !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	return out
}

// contractRegexp matches the paths a template describes, with any of the
// server prefixes optional.
func contractRegexp(prefixes []string, path string) *regexp.Regexp {
	bare := strings.TrimPrefix(templateRegexp("", path).String(), "^")
	if len(prefixes) == 0 {
		return regexp.MustCompile("^" + bare)
	}
	quoted := make([]string, len(prefixes))
	for i, p := range prefixes {
		quoted[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile("^(?:" + strings.Join(quoted, "|") + ")?" + bare)
}

func (d *document) contractOp(op *yaml.Node) *contractOp {
	out := &contractOp{}
	for _, r := range d.entries(d.get(op, "responses")) {
		if r.key != "default" && !reStatusKey.MatchString(r.key) {
			continue
		}
		res := &contractResponse{key: r.key}
		for _, ct := range d.entries(d.get(r.value, "content")) {
			res.media = append(res.media, &contractMedia{name: mediaTypeName(ct.key), schema: d.getRaw(ct.value, "schema")})
		}
		out.responses = append(out.responses, res)
	}
	return out
}

// Check compares a response with what the document says the operation
// answers. checked is false when the document has nothing to say: the
// path is not one of its paths (a token endpoint, another API), or the
// request is a HEAD or OPTIONS the document does not describe.
func (c *Contract) Check(method, path string, status int, header http.Header, body []byte) (f Finding, checked bool) {
	method = strings.ToUpper(method)
	cp := c.path(path)
	if cp == nil {
		return Finding{}, false
	}
	f.Operation = method + " " + cp.template
	op := cp.ops[method]
	if op == nil {
		if method == http.MethodHead || method == http.MethodOptions {
			return Finding{}, false
		}
		f.Problem = fmt.Sprintf("%s is not documented for %s (documented: %s)", method, cp.template, strings.Join(cp.methods(), ", "))
		return f, true
	}
	res := op.response(status)
	if res == nil {
		f.Problem = fmt.Sprintf("status %d is not documented (documented: %s)", status, strings.Join(op.keys(), ", "))
		return f, true
	}
	// A response that documents no content says nothing about the body,
	// and a HEAD, a 204 and a 304 carry none whatever is documented.
	if len(res.media) == 0 || method == http.MethodHead || status == http.StatusNoContent || status == http.StatusNotModified {
		return f, true
	}
	f.Problem, f.Body = c.content(res, header.Get("Content-Type"), body)
	return f, true
}

// path is the documented path a request path falls under, or nil.
func (c *Contract) path(path string) *contractPath {
	if path == "" {
		path = "/"
	}
	for _, p := range c.paths {
		if p.match.MatchString(path) {
			return p
		}
	}
	return nil
}

// content checks a body against a response that documents content: its
// content type must be one of the documented ones, and a JSON body must
// validate against that one's schema. problem is about the content type,
// inBody about the body.
func (c *Contract) content(res *contractResponse, contentType string, body []byte) (problem, inBody string) {
	if len(body) == 0 && contentType == "" {
		return fmt.Sprintf("no body, where %s documents %s", res.key, res.types()), ""
	}
	media := res.pick(contentType)
	if media == nil {
		got := mediaTypeName(contentType)
		if got == "" {
			got = "none"
		}
		return fmt.Sprintf("content type %s is not documented for %s (documented: %s)", got, res.key, res.types()), ""
	}
	if media.schema == nil || !isJSON(media.name) {
		return "", ""
	}
	resolved, err := c.compile(media)
	if err != nil {
		return "the schema cannot be used: " + err.Error(), ""
	}
	var instance any
	if err := json.Unmarshal(body, &instance); err != nil {
		return "the body is not JSON, where the document gives it a schema", ""
	}
	if err := resolved.Validate(instance); err != nil {
		return "", schemaProblem(err)
	}
	return "", ""
}

// schemaProblem is a validation error as the place in the document and
// what is wrong there. The validator reports its whole way down
// ("validating root: validating /$defs/Pet: validating …"); the last step
// is the one that failed, and $defs is components/schemas again.
func schemaProblem(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, "validating "); i >= 0 {
		msg = msg[i+len("validating "):]
	}
	if rest, ok := strings.CutPrefix(msg, "/$defs/"); ok {
		msg = schemasRef + rest
	}
	return msg
}

func (p *contractPath) methods() []string {
	out := make([]string, 0, len(p.ops))
	for m := range p.ops {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// response is the documented response for a status: its code, then its
// class (4XX), then default.
func (o *contractOp) response(status int) *contractResponse {
	code := strconv.Itoa(status)
	for _, want := range []string{code, code[:1] + "XX", "default"} {
		for _, r := range o.responses {
			if strings.EqualFold(r.key, want) {
				return r
			}
		}
	}
	return nil
}

func (o *contractOp) keys() []string {
	if len(o.responses) == 0 {
		return []string{"none"}
	}
	out := make([]string, len(o.responses))
	for i, r := range o.responses {
		out[i] = r.key
	}
	return out
}

func (r *contractResponse) types() string {
	out := make([]string, len(r.media))
	for i, m := range r.media {
		out[i] = m.name
	}
	return strings.Join(out, ", ")
}

// pick is the documented media type a Content-Type falls under: the type
// itself, then its range (application/*), then */*.
func (r *contractResponse) pick(contentType string) *contractMedia {
	name := mediaTypeName(contentType)
	if parsed, _, err := mime.ParseMediaType(contentType); err == nil {
		name = parsed
	}
	major, _, _ := strings.Cut(name, "/")
	for _, want := range []string{name, major + "/*", "*/*"} {
		for _, m := range r.media {
			if m.name == want {
				return m
			}
		}
	}
	return nil
}

// compile turns a media type's schema into a resolved JSON Schema, once.
func (c *Contract) compile(m *contractMedia) (*jsonschema.Resolved, error) {
	if m.compiled {
		return m.resolved, m.err
	}
	m.compiled = true
	m.resolved, m.err = resolveSchema(&converter{d: c.d}, m.schema, c.defs)
	return m.resolved, m.err
}

// resolveSchema turns a schema of the document into a resolved JSON
// Schema, with components/schemas beside it as $defs.
func resolveSchema(conv *converter, node *yaml.Node, defs map[string]any) (*jsonschema.Resolved, error) {
	root, ok := conv.schema(node, 0).(map[string]any)
	if conv.err != nil {
		return nil, conv.err
	}
	if !ok {
		root = map[string]any{} // a boolean schema: `true` allows anything
	}
	if len(defs) > 0 {
		root["$defs"] = defs
	}
	data, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return nil, err
	}
	return schema.Resolve(nil)
}

// converter rewrites an OpenAPI schema as JSON Schema 2020-12. OpenAPI 3.1
// schemas are JSON Schema already; 3.0 spells a few things its own way
// (nullable, a boolean exclusiveMinimum), and both point at
// #/components/schemas, which becomes #/$defs so one document holds them.
type converter struct {
	d   *document
	err error
	// request converts for a request rather than a response: read-only
	// properties, not write-only ones, may be left out, and the formats
	// in requestFormats are held to.
	request bool
}

const (
	schemasRef     = "#/components/schemas/"
	maxSchemaDepth = 64 // nesting, and $refs followed outside components/schemas
)

// Where a schema's keywords hold schemas, lists of them or maps of them;
// every other keyword is data.
var (
	schemaKeys     = map[string]bool{"items": true, "additionalProperties": true, "not": true, "contains": true, "propertyNames": true, "if": true, "then": true, "else": true, "unevaluatedItems": true, "unevaluatedProperties": true, "additionalItems": true}
	schemaListKeys = map[string]bool{"allOf": true, "anyOf": true, "oneOf": true, "prefixItems": true}
	schemaMapKeys  = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true}
	// Keywords OpenAPI adds that JSON Schema does not have.
	schemaDropped = map[string]bool{"nullable": true, "discriminator": true, "xml": true, "externalDocs": true, "example": true}
)

func (c *converter) fail(format string, args ...any) {
	if c.err == nil {
		c.err = fmt.Errorf(format, args...)
	}
}

// schema converts one schema node. It returns a map, or a bool for a
// boolean schema.
func (c *converter) schema(n *yaml.Node, depth int) any {
	if depth > maxSchemaDepth {
		c.fail("the schema nests more than %d levels, or refers to itself outside components/schemas", maxSchemaDepth)
		return map[string]any{}
	}
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	switch {
	case n == nil:
		return map[string]any{}
	case n.Kind == yaml.ScalarNode:
		return boolean(n) // `additionalProperties: false`
	case n.Kind != yaml.MappingNode:
		c.fail("a schema at line %d is neither an object nor a boolean", n.Line)
		return map[string]any{}
	}
	out := map[string]any{}
	if !c.d.v31 {
		// OpenAPI 3.0 ignores the keys beside a $ref: it is the whole schema.
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "$ref" && n.Content[i+1].Kind == yaml.ScalarNode {
				c.ref(out, n.Content[i+1], depth)
				return out
			}
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		c.keyword(out, n.Content[i].Value, n.Content[i+1], depth)
	}
	if !c.d.v31 {
		c.draft4(out, n)
	}
	if c.request {
		c.dropMarked(out, n, "readOnly")
		requireFormat(out)
	} else {
		c.dropMarked(out, n, "writeOnly")
	}
	return out
}

// keyword writes one keyword of a schema: a schema, a list or a map of
// them converted in turn, anything else as the data it is.
func (c *converter) keyword(out map[string]any, key string, value *yaml.Node, depth int) {
	switch {
	case key == "$ref" && value.Kind == yaml.ScalarNode:
		c.ref(out, value, depth)
	case schemaDropped[key] || strings.HasPrefix(key, "x-"):
	case schemaKeys[key]:
		out[key] = c.schema(value, depth+1)
	case schemaListKeys[key]:
		list := []any{}
		for _, item := range value.Content {
			list = append(list, c.schema(item, depth+1))
		}
		out[key] = list
	case schemaMapKeys[key]:
		props := map[string]any{}
		for j := 0; j+1 < len(value.Content); j += 2 {
			props[value.Content[j].Value] = c.schema(value.Content[j+1], depth+1)
		}
		out[key] = props
	default:
		out[key] = decode(value)
	}
}

// ref writes a `$ref`. One into components/schemas points at $defs; any
// other local pointer is followed and its schema written in place.
func (c *converter) ref(out map[string]any, value *yaml.Node, depth int) {
	ref := value.Value
	if rest, ok := strings.CutPrefix(ref, schemasRef); ok {
		out["$ref"] = "#/$defs/" + rest
		return
	}
	if !strings.HasPrefix(ref, "#/") {
		c.fail("unsupported external $ref %q at line %d: only local #/ references are resolved", ref, value.Line)
		return
	}
	target := c.d.pointer(strings.TrimPrefix(ref, "#/"))
	if target == nil {
		c.fail("unresolvable %s at line %d", ref, value.Line)
		return
	}
	if inner, ok := c.schema(target, depth+1).(map[string]any); ok {
		for k, v := range inner {
			out[k] = v
		}
	}
}

// draft4 rewrites what OpenAPI 3.0 spells its own way: `nullable: true`
// allows null beside the type, and a boolean exclusiveMinimum or
// exclusiveMaximum moves its bound from minimum or maximum.
func (c *converter) draft4(out map[string]any, n *yaml.Node) {
	for _, pair := range [][2]string{{"exclusiveMinimum", "minimum"}, {"exclusiveMaximum", "maximum"}} {
		exclusive, isBool := out[pair[0]].(bool)
		if !isBool {
			continue
		}
		delete(out, pair[0])
		if bound, ok := out[pair[1]]; ok && exclusive {
			out[pair[0]] = bound
			delete(out, pair[1])
		}
	}
	if !boolean(c.d.getRaw(n, "nullable")) {
		return
	}
	if t, ok := out["type"].(string); ok {
		out["type"] = []any{t, "null"}
		if enum, ok := out["enum"].([]any); ok {
			out["enum"] = append(enum, nil)
		}
		return
	}
	// No type of its own (a $ref, an allOf): either what it says, or null.
	inner := map[string]any{}
	for k, v := range out {
		inner[k] = v
		delete(out, k)
	}
	// Null first: a validator reports the last alternative that failed,
	// which should be the schema and not "want null".
	out["anyOf"] = []any{map[string]any{"type": "null"}, inner}
}

// dropMarked takes the properties a schema marks with a keyword out of
// its `required`. A response leaves the write-only ones out, as a
// password is left out of a user; a request leaves out the read-only
// ones, as an id the server gives is.
func (c *converter) dropMarked(out map[string]any, n *yaml.Node, mark string) {
	required, ok := out["required"].([]any)
	if !ok {
		return
	}
	writeOnly := map[any]bool{}
	for _, p := range c.d.entries(c.d.getRaw(n, "properties")) {
		if boolean(c.d.get(p.value, mark)) {
			writeOnly[p.key] = true
		}
	}
	kept := []any{}
	for _, name := range required {
		if !writeOnly[name] {
			kept = append(kept, name)
		}
	}
	out["required"] = kept
}
