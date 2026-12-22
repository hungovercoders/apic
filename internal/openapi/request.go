// Holding a request to the OpenAPI 3 document, for `apic mock --validate`.

package openapi

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"
)

// maxMockBody is the most of a request body the mock reads to check it.
const maxMockBody = 10 << 20

// requestFormats are the string formats a request is held to, each as
// the pattern that says it. JSON Schema leaves `format` an annotation,
// and so does the response check; a mock that took any text for a uuid
// would teach a consumer the wrong contract.
var requestFormats = map[string]string{
	"uuid":      `^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`,
	"date":      `^\d{4}-\d{2}-\d{2}$`,
	"date-time": `^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$`,
}

// requireFormat adds the pattern of a schema's format, beside any
// pattern of its own.
func requireFormat(out map[string]any) {
	format, _ := out["format"].(string)
	pattern, ok := requestFormats[format]
	if !ok {
		return
	}
	all, _ := out["allOf"].([]any)
	out["allOf"] = append(all, map[string]any{"pattern": pattern})
}

// requestRules are what the document asks of a request to one operation.
type requestRules struct {
	d        *document
	defs     map[string]any // components/schemas, converted for requests
	match    *regexp.Regexp // the path, one group to a {parameter}
	names    []string       // the parameters' names, in the path's order
	params   []*paramRule
	body     *bodyRule
	security [][]schemeRule // alternatives, each a set to meet; nil asks for nothing
}

// checked is a schema of the document, compiled the first time it is used.
type checked struct {
	node     *yaml.Node
	once     sync.Once // the mock serves requests at once
	resolved *jsonschema.Resolved
	err      error
}

type paramRule struct {
	name, in string // in is path, query, header or cookie
	required bool
	schema   *checked
	kind     string // the schema's type, which says how to read the text
	items    string // an array's items' type
	explode  bool
}

type bodyRule struct {
	required bool
	media    []*bodyMedia
}

type bodyMedia struct {
	name   string // the media type alone, lower-case
	schema *checked
}

// schemeRule is one security scheme of a requirement.
type schemeRule struct {
	what   string // what it asks for, in words
	header string // the header that carries it, if one does
	prefix string // what that header's value starts with, lower-case
	query  string
	cookie string
}

// problem is one way a request departs from the document.
type problem struct {
	In      string `json:"in"` // path, query, header, cookie, body or security
	Name    string `json:"name,omitempty"`
	Message string `json:"message"`
}

func (p problem) String() string {
	switch p.In {
	case "body", "security":
		return p.In + ": " + p.Message
	case "header":
		return "header " + p.Name + ": " + p.Message
	}
	return p.In + " parameter " + p.Name + ": " + p.Message
}

// reTemplateParam is a {parameter} of a path template.
var reTemplateParam = regexp.MustCompile(`\{([^{}/]+)\}`)

// requestRules reads what the document asks of a request to an
// operation: the parameters of its path item and its own, its body and
// the security it requires.
func (d *document) requestRules(prefix, path string, item, op *yaml.Node, defs map[string]any) *requestRules {
	rules := &requestRules{d: d, defs: defs}
	clean := cleanPath(path)
	var expr strings.Builder
	expr.WriteString("^")
	if prefix != "" {
		expr.WriteString("(?:" + regexp.QuoteMeta(prefix) + ")?")
	}
	last := 0
	for _, m := range reTemplateParam.FindAllStringSubmatchIndex(clean, -1) {
		expr.WriteString(regexp.QuoteMeta(clean[last:m[0]]) + "([^/]+)")
		rules.names = append(rules.names, clean[m[2]:m[3]])
		last = m[1]
	}
	expr.WriteString(regexp.QuoteMeta(clean[last:]) + "$")
	rules.match = regexp.MustCompile(expr.String())

	// An operation's parameter replaces the path item's of the same name
	// and place.
	seen := map[string]int{}
	for _, list := range []*yaml.Node{d.get(item, "parameters"), d.get(op, "parameters")} {
		for _, p := range d.items(list) {
			rule := d.paramRule(p)
			if rule == nil {
				continue
			}
			key := rule.in + " " + strings.ToLower(rule.name)
			if i, ok := seen[key]; ok {
				rules.params[i] = rule
				continue
			}
			seen[key] = len(rules.params)
			rules.params = append(rules.params, rule)
		}
	}
	if body := d.get(op, "requestBody"); body != nil {
		rules.body = &bodyRule{required: boolean(d.get(body, "required"))}
		for _, ct := range d.entries(d.get(body, "content")) {
			media := &bodyMedia{name: mediaTypeName(ct.key)}
			if schema := d.getRaw(ct.value, "schema"); schema != nil {
				media.schema = &checked{node: schema}
			}
			rules.body.media = append(rules.body.media, media)
		}
	}
	rules.security = d.securityRules(op)
	return rules
}

// paramRule reads one parameter object, or nil for one the mock does not
// check: a header the specification says to ignore, or a place it does
// not know.
func (d *document) paramRule(p *yaml.Node) *paramRule {
	rule := &paramRule{name: str(d.get(p, "name")), in: str(d.get(p, "in")), required: boolean(d.get(p, "required"))}
	switch rule.in {
	case "path":
		rule.required = true
	case "query", "cookie":
	case "header":
		switch strings.ToLower(rule.name) {
		case "accept", "content-type", "authorization":
			return nil
		}
	default:
		return nil
	}
	if rule.name == "" {
		return nil
	}
	rule.explode = rule.in == "query" || rule.in == "cookie" // the default of style: form
	if e := d.get(p, "explode"); e != nil {
		rule.explode = boolean(e)
	}
	if schema := d.getRaw(p, "schema"); schema != nil {
		rule.schema = &checked{node: schema}
		resolved := d.resolve(schema)
		rule.kind = schemaType(d, resolved)
		rule.items = schemaType(d, d.get(resolved, "items"))
	}
	return rule
}

// securityRules reads the security an operation requires: its own, or
// the document's when it names none. Nil asks for nothing, and so does a
// requirement with no schemes, which makes the others optional.
func (d *document) securityRules(op *yaml.Node) [][]schemeRule {
	list := d.getRaw(op, "security")
	if list == nil {
		list = d.getRaw(d.root, "security")
	}
	schemes := d.get(d.get(d.root, "components"), "securitySchemes")
	var out [][]schemeRule
	for _, requirement := range d.items(list) {
		names := d.entries(requirement)
		if len(names) == 0 {
			return nil
		}
		set := []schemeRule{}
		for _, name := range names {
			if rule, ok := d.schemeRule(d.get(schemes, name.key)); ok {
				set = append(set, rule)
			}
		}
		if len(set) == 0 {
			return nil // nothing the mock can look for, such as mutual TLS
		}
		out = append(out, set)
	}
	return out
}

// schemeRule says what a security scheme has a request carry. ok is
// false for one that is not carried in the request: mutual TLS, or a
// scheme the document does not define.
func (d *document) schemeRule(scheme *yaml.Node) (schemeRule, bool) {
	switch strings.ToLower(str(d.get(scheme, "type"))) {
	case "http":
		kind := strings.ToLower(str(d.get(scheme, "scheme")))
		if kind == "" {
			return schemeRule{}, false
		}
		what := "an Authorization header with the " + kind + " scheme"
		if kind == "bearer" {
			what = "a bearer token in the Authorization header"
		}
		return schemeRule{what: what, header: "Authorization", prefix: kind + " "}, true
	case "oauth2", "openidconnect":
		return schemeRule{what: "a bearer token in the Authorization header", header: "Authorization", prefix: "bearer "}, true
	case "apikey":
		name := str(d.get(scheme, "name"))
		if name == "" {
			return schemeRule{}, false
		}
		switch strings.ToLower(str(d.get(scheme, "in"))) {
		case "header":
			return schemeRule{what: "the " + name + " header", header: name}, true
		case "query":
			return schemeRule{what: "the " + name + " query parameter", query: name}, true
		case "cookie":
			return schemeRule{what: "the " + name + " cookie", cookie: name}, true
		}
	}
	return schemeRule{}, false
}

// met reports whether the request carries what the scheme asks for.
// Whether a credential is a good one is not the mock's to say.
func (s schemeRule) met(r *http.Request) bool {
	switch {
	case s.header != "":
		value := strings.TrimSpace(r.Header.Get(s.header))
		if s.prefix == "" {
			return value != ""
		}
		return len(value) > len(s.prefix) && strings.EqualFold(value[:len(s.prefix)], s.prefix)
	case s.query != "":
		return r.URL.Query().Get(s.query) != ""
	case s.cookie != "":
		c, err := r.Cookie(s.cookie)
		return err == nil && c.Value != ""
	}
	return true
}

// check lists how a request departs from what the document asks of it.
// fault is set, and nothing else, when a schema of the document cannot
// be used: that is the document's problem and not the request's.
func (rules *requestRules) check(r *http.Request) (problems []problem, fault string) {
	if p, ok := rules.unauthorised(r); ok {
		problems = append(problems, p)
	}
	values := map[string]string{}
	if m := rules.match.FindStringSubmatch(r.URL.Path); m != nil {
		for i, name := range rules.names {
			values[name] = m[i+1]
		}
	}
	query := r.URL.Query()
	for _, p := range rules.params {
		var given []string
		switch p.in {
		case "path":
			if v, ok := values[p.name]; ok {
				given = []string{v}
			}
		case "query":
			given = query[p.name]
		case "header":
			given = r.Header.Values(p.name)
		case "cookie":
			if c, err := r.Cookie(p.name); err == nil {
				given = []string{c.Value}
			}
		}
		msg, err := rules.param(p, given)
		if err != nil {
			return nil, fmt.Sprintf("the schema of the %s parameter %s cannot be used: %v", p.in, p.name, err)
		}
		if msg != "" {
			problems = append(problems, problem{In: p.in, Name: p.name, Message: msg})
		}
	}
	msg, err := rules.payload(r)
	if err != nil {
		return nil, fmt.Sprintf("the schema of the request body cannot be used: %v", err)
	}
	if msg != "" {
		problems = append(problems, problem{In: "body", Message: msg})
	}
	return problems, ""
}

// unauthorised reports a request that meets none of the security
// requirements, naming what each asks for.
func (rules *requestRules) unauthorised(r *http.Request) (problem, bool) {
	if len(rules.security) == 0 {
		return problem{}, false
	}
	var wants []string
	for _, set := range rules.security {
		met := true
		parts := make([]string, len(set))
		for i, scheme := range set {
			parts[i] = scheme.what
			met = met && scheme.met(r)
		}
		if met {
			return problem{}, false
		}
		wants = append(wants, strings.Join(parts, " and "))
	}
	return problem{In: "security", Message: "the operation requires " + strings.Join(wants, ", or ")}, true
}

// param checks one parameter's values against its rule.
func (rules *requestRules) param(p *paramRule, given []string) (string, error) {
	if len(given) == 0 {
		if p.required {
			return "is required", nil
		}
		return "", nil
	}
	if p.schema == nil {
		return "", nil
	}
	var instance any
	switch p.kind {
	case "object":
		return "", nil // deepObject and its relations: not read
	case "array":
		parts := given
		if !p.explode || p.in == "path" || p.in == "header" {
			parts = strings.Split(strings.Join(given, ","), ",")
		}
		list := make([]any, len(parts))
		for i, part := range parts {
			list[i] = coerce(strings.TrimSpace(part), p.items)
		}
		instance = list
	default:
		instance = coerce(given[0], p.kind)
	}
	return rules.validate(p.schema, instance)
}

// coerce reads a parameter's text as its schema's type says. Text that
// is not of that type stays text, and the schema says so.
func coerce(text, kind string) any {
	switch kind {
	case "integer", "number":
		if reJSONNumber.MatchString(text) {
			if f, err := strconv.ParseFloat(text, 64); err == nil {
				return f
			}
		}
	case "boolean":
		switch text {
		case "true":
			return true
		case "false":
			return false
		}
	}
	return text
}

// payload checks the request's body: that there is one where one is
// required, that its content type is documented, and that a JSON body
// fits its schema.
func (rules *requestRules) payload(r *http.Request) (string, error) {
	if rules.body == nil {
		return "", nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxMockBody+1))
	switch {
	case err != nil:
		return "could not be read: " + err.Error(), nil
	case len(data) > maxMockBody:
		return fmt.Sprintf("is larger than the %d MiB the mock reads", maxMockBody>>20), nil
	case len(data) == 0:
		if rules.body.required {
			return "is required", nil
		}
		return "", nil
	case len(rules.body.media) == 0:
		return "", nil
	}
	media := rules.body.pick(r.Header.Get("Content-Type"))
	if media == nil {
		got := mediaTypeName(r.Header.Get("Content-Type"))
		if got == "" {
			got = "none"
		}
		return fmt.Sprintf("content type %s is not documented (documented: %s)", got, rules.body.types()), nil
	}
	if media.schema == nil || !isJSON(media.name) {
		return "", nil
	}
	var instance any
	if err := json.Unmarshal(data, &instance); err != nil {
		return "is not JSON, where the document gives it a schema", nil
	}
	return rules.validate(media.schema, instance)
}

// validate checks a value against a schema of the document. The error
// is the schema's: it could not be compiled.
func (rules *requestRules) validate(s *checked, instance any) (string, error) {
	s.once.Do(func() {
		s.resolved, s.err = resolveSchema(&converter{d: rules.d, request: true}, s.node, rules.defs)
	})
	if s.err != nil {
		return "", s.err
	}
	if err := s.resolved.Validate(instance); err != nil {
		return strings.TrimPrefix(requestProblem(err), "root: "), nil
	}
	return "", nil
}

// reFormatStep is the step of a validation error at a format's pattern:
// where the value is, then the value.
var reFormatStep = regexp.MustCompile(`^(.*?)/?allOf/\d+: pattern: (.*) does not match regular expression `)

// requestProblem is a validation error for a request: schemaProblem's
// reading, with a format's pattern said as the format.
func requestProblem(err error) string {
	msg := schemaProblem(err)
	for format, pattern := range requestFormats {
		if !strings.HasSuffix(msg, strconv.Quote(pattern)) {
			continue
		}
		m := reFormatStep.FindStringSubmatch(msg)
		if m == nil {
			continue
		}
		said := m[2] + " is not a " + format
		if m[1] != "" {
			said = m[1] + ": " + said
		}
		return said
	}
	return msg
}

func (b *bodyRule) types() string {
	out := make([]string, len(b.media))
	for i, m := range b.media {
		out[i] = m.name
	}
	return strings.Join(out, ", ")
}

// pick is the documented media type a Content-Type falls under: the type
// itself, then its range (application/*), then */*.
func (b *bodyRule) pick(contentType string) *bodyMedia {
	name := mediaTypeName(contentType)
	if parsed, _, err := mime.ParseMediaType(contentType); err == nil {
		name = parsed
	}
	major, _, _ := strings.Cut(name, "/")
	for _, want := range []string{name, major + "/*", "*/*"} {
		for _, m := range b.media {
			if m.name == want {
				return m
			}
		}
	}
	return nil
}

// refuse answers a request that departs from the document: 401 when it
// lacks the credentials the operation requires, else the 400 or 422 the
// operation documents (400 when it documents neither), with what broke.
func (rt *mockRoute) refuse(w http.ResponseWriter, problems []problem) {
	status := http.StatusBadRequest
	if !rt.documents("400") && rt.documents("422") {
		status = http.StatusUnprocessableEntity
	}
	said := make([]string, len(problems))
	for i, p := range problems {
		said[i] = p.String()
		if p.In == "security" {
			status = http.StatusUnauthorized
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error    string    `json:"error"`
		Problems []problem `json:"problems"`
	}{fmt.Sprintf("%s %s does not match the document: %s", rt.method, rt.path, strings.Join(said, "; ")), problems})
}

// documents reports whether the operation has a response under a key,
// such as "400".
func (rt *mockRoute) documents(key string) bool {
	for _, res := range rt.responses {
		if res.key == key {
			return true
		}
	}
	return false
}
