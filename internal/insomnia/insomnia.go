// Package insomnia turns an Insomnia export into an apic project:
// folders become files, requests become named requests, the base
// environment becomes $shared and each sub-environment an environment.
// It reads the two formats Insomnia writes: the version 4 JSON export
// (a flat list of resources) and the version 5 YAML collection (a tree).
//
// Credentials written into a request, and variables named like one,
// go to http-client.private.env.json, never into a request file.
package insomnia

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/hungovercoders/apic/internal/scaffold"
)

// Options controls an import.
type Options struct {
	OutDir string
	Force  bool
}

// node is a request or a folder, in either format.
type node struct {
	ID       string `json:"_id" yaml:"-"`
	Type     string `json:"_type" yaml:"-"`
	ParentID string `json:"parentId" yaml:"-"`

	Name           string         `json:"name" yaml:"name"`
	Method         string         `json:"method" yaml:"method"`
	URL            string         `json:"url" yaml:"url"`
	Headers        []param        `json:"headers" yaml:"headers"`
	Parameters     []param        `json:"parameters" yaml:"parameters"`
	PathParameters []param        `json:"pathParameters" yaml:"pathParameters"`
	Body           *body          `json:"body" yaml:"body"`
	Authentication map[string]any `json:"authentication" yaml:"authentication"`
	Children       []*node        `json:"-" yaml:"children"`
	Scripts        *struct {
		PreRequest    string `yaml:"preRequest"`
		AfterResponse string `yaml:"afterResponse"`
	} `json:"-" yaml:"scripts"`
	PreRequestScript    string `json:"preRequestScript" yaml:"-"`
	AfterResponseScript string `json:"afterResponseScript" yaml:"-"`

	// A version 4 environment resource.
	Data map[string]any `json:"data" yaml:"-"`
}

type param struct {
	Name     string `json:"name" yaml:"name"`
	Value    string `json:"value" yaml:"value"`
	Disabled bool   `json:"disabled" yaml:"disabled"`
	Type     string `json:"type" yaml:"type"`
	FileName string `json:"fileName" yaml:"fileName"`
}

type body struct {
	MimeType string  `json:"mimeType" yaml:"mimeType"`
	Text     string  `json:"text" yaml:"text"`
	Params   []param `json:"params" yaml:"params"`
	FileName string  `json:"fileName" yaml:"fileName"`
}

// environment is a version 5 environment, with its sub-environments.
type environment struct {
	Name            string         `yaml:"name"`
	Data            map[string]any `yaml:"data"`
	SubEnvironments []environment  `yaml:"subEnvironments"`
}

type v5 struct {
	Type         string       `yaml:"type"`
	Name         string       `yaml:"name"`
	Collection   []*node      `yaml:"collection"`
	Environments *environment `yaml:"environments"`
}

type v4 struct {
	Type      string  `json:"_type"`
	Format    int     `json:"__export_format"`
	Resources []*node `json:"resources"`
}

const v5Collection = "collection.insomnia.rest/5.0"

// LooksLikeExport reports whether data is an Insomnia export in a
// format this package reads or can name.
func LooksLikeExport(data []byte) bool {
	if len(data) > scaffold.MaxSource {
		return false
	}
	var j v4
	if json.Unmarshal(data, &j) == nil {
		return j.Type == "export" && j.Resources != nil
	}
	var y struct {
		Type string `yaml:"type"`
	}
	return yaml.Unmarshal(data, &y) == nil && strings.Contains(y.Type, ".insomnia.rest/")
}

// Import writes a project from the export in data, read from source.
func Import(source string, data []byte, opts Options) (*scaffold.Result, error) {
	p, err := Read(source, data)
	if err != nil {
		return nil, err
	}
	return scaffold.Write(p, opts.OutDir, opts.Force)
}

// Read turns an export into a project without writing it.
func Read(source string, data []byte) (*scaffold.Project, error) {
	if len(data) > scaffold.MaxSource {
		return nil, fmt.Errorf("%s is larger than %d MB", source, scaffold.MaxSource>>20)
	}
	g := &generator{p: &scaffold.Project{Source: source}}
	g.secrets = scaffold.NewSecrets(g.p, "$shared")
	var j v4
	if json.Unmarshal(data, &j) == nil && j.Type == "export" {
		if j.Format != 4 {
			return nil, fmt.Errorf("%s: an Insomnia export in format %d is not supported: export it again as Insomnia v4 (JSON) or v5 (YAML)", source, j.Format)
		}
		g.readV4(j.Resources)
	} else {
		var y v5
		if err := yaml.Unmarshal(data, &y); err != nil {
			return nil, fmt.Errorf("%s: %w", source, err)
		}
		if y.Type != v5Collection {
			return nil, fmt.Errorf("%s: %q is not a request collection: export the collection itself (%s)", source, y.Type, v5Collection)
		}
		g.environments(y.Environments)
		g.walk(y.Collection, scaffold.Kebab(nonEmpty(y.Name, "requests")), 0)
	}
	if g.p.Count() == 0 {
		return nil, errors.New(source + ": no HTTP requests in it")
	}
	if g.over > 0 {
		g.p.Note("collection", fmt.Sprintf("%d requests", g.over), fmt.Sprintf("past the first %d; left out", scaffold.MaxRequests))
	}
	return g.p, nil
}

type generator struct {
	p       *scaffold.Project
	secrets *scaffold.Secrets
	over    int
}

// maxDepth is how deep folders are followed: far past any real
// collection, and short of what a crafted one could ask for.
const maxDepth = 50

// walk reads a version 5 tree. A top-level folder is a file; what is
// under it, however deep, lands in that file.
func (g *generator) walk(nodes []*node, file string, depth int) {
	if depth > maxDepth {
		g.p.Note("collection", "folders", fmt.Sprintf("nested more than %d deep; the rest left out", maxDepth))
		return
	}
	for _, n := range nodes {
		switch {
		case n == nil:
		case n.Children != nil:
			into := file
			if depth == 0 {
				into = scaffold.Kebab(nonEmpty(n.Name, file))
			}
			g.walk(n.Children, into, depth+1)
		default:
			g.request(n, file)
		}
	}
}

// readV4 reads the flat resource list of a version 4 export, in the
// order it was written.
func (g *generator) readV4(resources []*node) {
	byID := map[string]*node{}
	for _, r := range resources {
		if r != nil {
			byID[r.ID] = r
		}
	}
	workspace := "requests"
	var envs []*node
	for _, r := range resources {
		switch {
		case r == nil:
		case r.Type == "workspace":
			workspace = scaffold.Kebab(nonEmpty(r.Name, workspace))
		case r.Type == "environment":
			envs = append(envs, r)
		}
	}
	for _, e := range envs {
		// The base environment's parent is the workspace; a
		// sub-environment's is the base environment.
		env := "$shared"
		if parent := byID[e.ParentID]; parent != nil && parent.Type == "environment" {
			env = scaffold.Kebab(e.Name)
			g.defaultEnv(env)
		}
		g.variables(env, "", e.Data, 0)
	}
	for _, r := range resources {
		if r == nil {
			continue
		}
		switch r.Type {
		case "request":
			g.request(r, topFolder(r, byID, workspace))
		case "grpc_request", "websocket_request", "socketio_request":
			g.p.Note(scaffold.Kebab(r.Name), r.Type, "not an HTTP request; left out")
		}
	}
}

// topFolder is the file a version 4 request lands in: its outermost
// folder, or the workspace.
func topFolder(r *node, byID map[string]*node, workspace string) string {
	file := workspace
	for cur, hops := byID[r.ParentID], 0; cur != nil && cur.Type == "request_group" && hops < maxDepth; cur, hops = byID[cur.ParentID], hops+1 {
		file = scaffold.Kebab(nonEmpty(cur.Name, workspace))
	}
	return file
}

func (g *generator) environments(e *environment) {
	if e == nil {
		return
	}
	g.variables("$shared", "", e.Data, 0)
	for _, sub := range e.SubEnvironments {
		env := scaffold.Kebab(sub.Name)
		g.defaultEnv(env)
		g.variables(env, "", sub.Data, 0)
	}
}

// defaultEnv makes the first sub-environment the project's default and
// sees that an environment exists even when it holds nothing public.
func (g *generator) defaultEnv(env string) {
	if g.p.Env == "" {
		g.p.Env = env
	}
	if g.p.Public == nil {
		g.p.Public = map[string]map[string]string{}
	}
	if g.p.Public[env] == nil {
		g.p.Public[env] = map[string]string{}
	}
}

// variables stores an environment's data. A nested object is flattened,
// api.host becoming api_host, which is what a reference to it is
// rewritten to.
func (g *generator) variables(env, prefix string, data map[string]any, depth int) {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		name := scaffold.VarName(prefix + k)
		switch v := data[k].(type) {
		case map[string]any:
			if depth < maxDepth {
				g.variables(env, name+"_", v, depth+1)
			}
		case string:
			g.p.Set(env, name, g.template("collection", v), scaffold.Secret(name))
		case nil:
		default:
			raw, _ := json.Marshal(v)
			g.p.Set(env, name, string(raw), scaffold.Secret(name))
		}
	}
}

func (g *generator) request(n *node, file string) {
	name := scaffold.Kebab(nonEmpty(n.Name, n.Method+" "+n.URL))
	method := strings.ToUpper(strings.TrimSpace(n.Method))
	if !scaffold.ValidMethod(method) || strings.TrimSpace(n.URL) == "" {
		g.p.Note(name, "request", "no HTTP method or no URL (a gRPC, WebSocket or Socket.IO request, or an empty one); left out")
		return
	}
	r := &scaffold.Request{Name: name, Title: nonEmpty(n.Name, method+" "+n.URL), Method: method}
	r.URL = g.url(name, n)
	hasType := false
	for _, h := range n.Headers {
		if h.Disabled || strings.TrimSpace(h.Name) == "" {
			continue
		}
		if strings.EqualFold(h.Name, "Content-Type") {
			hasType = true
		}
		value := g.template(name, h.Value)
		if scaffold.Secret(h.Name) {
			value = g.secrets.Var(strings.ToLower(h.Name), value)
		}
		r.Headers = append(r.Headers, scaffold.Header{Name: strings.TrimSpace(h.Name), Value: value})
	}
	g.auth(name, r, n.Authentication)
	g.body(name, r, n.Body, hasType)
	if n.PreRequestScript != "" || n.AfterResponseScript != "" || (n.Scripts != nil && (n.Scripts.PreRequest != "" || n.Scripts.AfterResponse != "")) {
		g.p.Note(name, "scripts", "apic runs no scripts: what one checked is an `# @assert`, what one saved is a `# @capture`")
	}
	if !g.p.Add(file, r) {
		g.over++
	}
}

// url is the request's URL with its path parameters filled in and its
// query parameters appended.
func (g *generator) url(name string, n *node) string {
	u := g.template(name, strings.TrimSpace(n.URL))
	for _, pp := range n.PathParameters {
		if pp.Name != "" && pp.Value != "" {
			u = regexp.MustCompile(`:`+regexp.QuoteMeta(pp.Name)+`\b`).ReplaceAllLiteralString(u, escape(g.template(name, pp.Value)))
		}
	}
	var query []string
	for _, q := range n.Parameters {
		if q.Disabled || q.Name == "" {
			continue
		}
		value := g.template(name, q.Value)
		if scaffold.Secret(q.Name) {
			value = g.secrets.Var(q.Name, value)
		}
		query = append(query, escape(q.Name)+"="+escape(value))
	}
	if len(query) == 0 {
		return u
	}
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + strings.Join(query, "&")
}

// escape percent-encodes a value, leaving {{placeholders}} for the
// runner to fill in.
func escape(s string) string {
	return strings.NewReplacer("%7B%7B", "{{", "%7D%7D", "}}").Replace(url.QueryEscape(s))
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// auth turns the request's authentication into an # @auth line, or a
// header or query parameter for an API key. A credential written out in
// the export goes to the private env file.
func (g *generator) auth(name string, r *scaffold.Request, a map[string]any) {
	kind := strings.ToLower(str(a, "type"))
	if disabled, _ := a["disabled"].(bool); disabled || kind == "" || kind == "none" {
		return
	}
	val := func(key, variable string) string {
		return g.secrets.Var(variable, g.template(name, str(a, key)))
	}
	switch kind {
	case "bearer":
		if p := str(a, "prefix"); p != "" && !strings.EqualFold(p, "Bearer") {
			r.Headers = append(r.Headers, scaffold.Header{Name: "Authorization", Value: p + " " + val("token", "token")})
			return
		}
		r.Auth = "bearer " + authArg(val("token", "token"))
	case "basic":
		r.Auth = "basic " + authArg(g.template(name, str(a, "username"))) + " " + authArg(val("password", "password"))
	case "apikey":
		key, value := str(a, "key"), val("value", "api_key")
		if strings.EqualFold(str(a, "addTo"), "queryParams") {
			sep := "?"
			if strings.Contains(r.URL, "?") {
				sep = "&"
			}
			r.URL += sep + escape(key) + "=" + escape(value)
			return
		}
		r.Headers = append(r.Headers, scaffold.Header{Name: key, Value: value})
	default:
		g.p.Note(name, "auth "+kind, "not carried over: set it up with `# @auth`, see https://apic.sh/auth/")
	}
}

func authArg(s string) string {
	s = scaffold.OneLine(s)
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}

func (g *generator) body(name string, r *scaffold.Request, b *body, hasType bool) {
	if b == nil {
		return
	}
	mime := strings.ToLower(b.MimeType)
	contentType := b.MimeType
	switch {
	case b.FileName != "":
		g.p.Note(name, "file body", "sends a file from the machine it was exported on: copy the file into the project and send it with `< ./file`")
		return
	case mime == "application/x-www-form-urlencoded":
		var fields []string
		for _, f := range b.Params {
			if !f.Disabled && f.Name != "" {
				fields = append(fields, escape(f.Name)+"="+escape(g.template(name, f.Value)))
			}
		}
		r.Body = strings.Join(fields, "&")
	case mime == "multipart/form-data":
		r.Body = g.multipart(name, b.Params)
		contentType = "multipart/form-data; boundary=WebAppBoundary"
		hasType = dropContentType(r)
	case mime == "application/graphql":
		// Insomnia keeps a GraphQL request as the JSON it sends.
		r.Body = g.template(name, b.Text)
		contentType = "application/json"
		hasType = dropContentType(r)
	default:
		r.Body = g.template(name, b.Text)
	}
	if r.Body != "" && !hasType && contentType != "" {
		r.Headers = append(r.Headers, scaffold.Header{Name: "Content-Type", Value: contentType})
	}
}

// dropContentType removes the request's own Content-Type, for a body
// whose type the importer decides. It returns false: there is none now.
func dropContentType(r *scaffold.Request) bool {
	kept := r.Headers[:0]
	for _, h := range r.Headers {
		if !strings.EqualFold(h.Name, "Content-Type") {
			kept = append(kept, h)
		}
	}
	r.Headers = kept
	return false
}

func (g *generator) multipart(name string, fields []param) string {
	var b strings.Builder
	for _, f := range fields {
		if f.Disabled || f.Name == "" {
			continue
		}
		if f.Type == "file" || f.FileName != "" {
			g.p.Note(name, "file part "+f.Name, "sends a file from the machine it was exported on: copy it into the project and add the part with `< ./file`")
			continue
		}
		fmt.Fprintf(&b, "--WebAppBoundary\nContent-Disposition: form-data; name=\"%s\"\n\n%s\n",
			strings.NewReplacer(`"`, "%22", "\n", " ", "\r", " ").Replace(f.Name), scaffold.OneLine(g.template(name, f.Value)))
	}
	if b.Len() == 0 {
		return ""
	}
	return b.String() + "--WebAppBoundary--"
}

var (
	// {{ _.name }}, {{ name }}, {{ _.api.host }} and {{ _['name'] }}.
	reVariable = regexp.MustCompile(`\{\{\s*(?:_\.)?([A-Za-z0-9_.$-]+|_\[['"][^'"\]]+['"]\])\s*\}\}`)
	reTag      = regexp.MustCompile(`\{%.*?%\}`)
	reBracket  = regexp.MustCompile(`^_\[['"](.+)['"]\]$`)
)

// template rewrites Insomnia's variable references as apic's. A
// template tag, which computes a value, has no equivalent and is noted.
func (g *generator) template(request, s string) string {
	if !strings.Contains(s, "{") {
		return s
	}
	if tag := reTag.FindString(s); tag != "" {
		g.p.Note(request, tag, "an Insomnia template tag: replace it with a variable, a built-in such as {{$uuid}}, or a `# @capture` on the request it reads")
	}
	return reVariable.ReplaceAllStringFunc(s, func(m string) string {
		name := reVariable.FindStringSubmatch(m)[1]
		if b := reBracket.FindStringSubmatch(name); b != nil {
			name = b[1]
		}
		if strings.HasPrefix(name, "$") {
			return "{{" + name + "}}"
		}
		return "{{" + scaffold.VarName(strings.ReplaceAll(name, ".", "_")) + "}}"
	})
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
