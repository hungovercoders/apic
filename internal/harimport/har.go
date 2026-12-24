// Package harimport turns an HTTP Archive (HAR 1.2), as a browser's
// network panel or a proxy saves one, into an apic project: the API
// calls as named requests, one file per host, with the credentials the
// capture holds moved out of the request files.
//
// A HAR is a recording of a logged-in session, so it is full of live
// secrets. Authorization and Cookie headers, and any header or query
// parameter named like a credential, become variables whose values go
// to http-client.private.env.json, which is not for committing.
package harimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/hungovercoders/apic/internal/scaffold"
)

// Options controls an import.
type Options struct {
	OutDir  string
	EnvName string   // the environment the base URLs and secrets go under
	Hosts   []string // keep only requests to these hosts; empty keeps all
	Force   bool
}

type har struct {
	Log *struct {
		Entries []entry `json:"entries"`
	} `json:"log"`
}

type entry struct {
	ResourceType string `json:"_resourceType"`
	Request      struct {
		Method   string `json:"method"`
		URL      string `json:"url"`
		Headers  []pair `json:"headers"`
		PostData *struct {
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
			Params   []pair `json:"params"`
		} `json:"postData"`
	} `json:"request"`
	Response struct {
		Status  int `json:"status"`
		Content struct {
			MimeType string `json:"mimeType"`
		} `json:"content"`
	} `json:"response"`
}

type pair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// LooksLikeHAR reports whether data is an HTTP Archive: a JSON object
// with log.entries.
func LooksLikeHAR(data []byte) bool {
	var probe struct {
		Log *struct {
			Entries *json.RawMessage `json:"entries"`
		} `json:"log"`
	}
	return json.Unmarshal(data, &probe) == nil && probe.Log != nil && probe.Log.Entries != nil
}

// Import writes a project from the HAR in data, read from source.
func Import(source string, data []byte, opts Options) (*scaffold.Result, error) {
	p, err := Read(source, data, opts)
	if err != nil {
		return nil, err
	}
	return scaffold.Write(p, opts.OutDir, opts.Force)
}

// Read turns a HAR into a project without writing it.
func Read(source string, data []byte, opts Options) (*scaffold.Project, error) {
	if len(data) > scaffold.MaxSource {
		return nil, fmt.Errorf("%s is larger than %d MB: export a shorter capture, or filter it in the browser first", source, scaffold.MaxSource>>20)
	}
	var h har
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	if h.Log == nil {
		return nil, errors.New(source + ": not an HTTP Archive (no log.entries)")
	}
	if opts.EnvName == "" {
		opts.EnvName = "dev"
	}
	r := &reader{
		p:    &scaffold.Project{Source: source},
		env:  opts.EnvName,
		seen: map[string]bool{},
		keep: map[string]bool{},
	}
	r.secrets = scaffold.NewSecrets(r.p, r.env)
	for _, host := range opts.Hosts {
		r.keep[strings.ToLower(host)] = true
	}
	r.bases(h.Log.Entries)
	for i := range h.Log.Entries {
		r.entry(&h.Log.Entries[i])
	}
	r.summary()
	if r.p.Count() == 0 {
		return nil, errors.New(source + ": no API requests in it" + r.why())
	}
	return r.p, nil
}

type reader struct {
	p                             *scaffold.Project
	env                           string
	secrets                       *scaffold.Secrets
	keep                          map[string]bool   // --har-host
	base                          map[string]string // origin -> variable
	seen                          map[string]bool   // method, URL and body already written
	assets, repeats, others, over int
}

// bases gives every origin in the capture a variable, the one with the
// most API requests baseUrl, so a request line reads {{baseUrl}}/users
// and the host is changed in one place.
func (r *reader) bases(entries []entry) {
	count := map[string]int{}
	var order []string
	for i := range entries {
		e := &entries[i]
		u, ok := r.wanted(e)
		if !ok {
			continue
		}
		origin := u.Scheme + "://" + u.Host
		if count[origin] == 0 {
			order = append(order, origin)
		}
		count[origin]++
	}
	sort.SliceStable(order, func(i, j int) bool { return count[order[i]] > count[order[j]] })
	r.base = map[string]string{}
	for i, origin := range order {
		name := "baseUrl"
		if i > 0 {
			u, _ := url.Parse(origin)
			name = scaffold.VarName(u.Host) + "_url"
		}
		r.base[origin] = name
		r.p.Set(r.env, name, origin, false)
	}
}

// wanted reports whether an entry is an API call to keep, with its URL.
func (r *reader) wanted(e *entry) (*url.URL, bool) {
	u, err := url.Parse(e.Request.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, false
	}
	if len(r.keep) > 0 && !r.keep[strings.ToLower(u.Hostname())] && !r.keep[strings.ToLower(u.Host)] {
		return nil, false
	}
	if asset(e) || !scaffold.ValidMethod(strings.ToUpper(e.Request.Method)) {
		return nil, false
	}
	return u, true
}

var reAssetType = regexp.MustCompile(`(?i)^(image|font|video|audio)/|^text/css|javascript|ecmascript|^application/(wasm|font|x-font|vnd\.ms-fontobject)`)

// asset reports whether an entry is the page and not the API: a
// preflight, or something the browser's own type or the response's
// content type says is the page itself, an image, a font, a
// stylesheet, a script or media.
func asset(e *entry) bool {
	if strings.EqualFold(e.Request.Method, "OPTIONS") {
		return true
	}
	switch strings.ToLower(e.ResourceType) {
	case "xhr", "fetch":
		return false
	case "document", "image", "font", "stylesheet", "script", "media", "manifest", "texttrack", "websocket", "preflight", "ping", "eventsource":
		return true
	}
	return reAssetType.MatchString(e.Response.Content.MimeType)
}

func (r *reader) entry(e *entry) {
	u, ok := r.wanted(e)
	if !ok {
		if asset(e) {
			r.assets++
		} else {
			r.others++
		}
		return
	}
	method := strings.ToUpper(e.Request.Method)
	req := &scaffold.Request{
		Name:   method + " " + u.Path,
		Title:  method + " " + u.Path,
		Method: method,
		Status: e.Response.Status,
	}
	req.URL = "{{" + r.base[u.Scheme+"://"+u.Host] + "}}" + u.EscapedPath()
	if q := r.query(u.RawQuery); q != "" {
		req.URL += "?" + q
	}
	hasType := false
	for _, h := range e.Request.Headers {
		if dropped(h.Name) {
			continue
		}
		if strings.EqualFold(h.Name, "Content-Type") {
			hasType = true
		}
		value := h.Value
		if scaffold.Secret(h.Name) {
			value = r.secrets.Var(strings.ToLower(h.Name), value)
		}
		req.Headers = append(req.Headers, scaffold.Header{Name: h.Name, Value: value})
	}
	if pd := e.Request.PostData; pd != nil {
		req.Body = pd.Text
		if req.Body == "" && len(pd.Params) > 0 {
			req.Body = form(pd.Params)
		}
		if req.Body != "" && !hasType && pd.MimeType != "" {
			req.Headers = append(req.Headers, scaffold.Header{Name: "Content-Type", Value: pd.MimeType})
		}
	}
	key := method + " " + req.URL + "\n" + req.Body
	if r.seen[key] {
		r.repeats++
		return
	}
	r.seen[key] = true
	if !r.p.Add(u.Hostname(), req) {
		r.over++
		return
	}
	r.warn(req, e.Request.URL)
}

var reCredentialInBody = regexp.MustCompile(`(?i)(pass(word|wd)?|secret|token|api_?key|credential)"?\s*[:=]`)

// warn notes what a person should look at before committing the file.
func (r *reader) warn(req *scaffold.Request, raw string) {
	if reCredentialInBody.MatchString(req.Body) {
		r.p.Note(req.Name, "body", "looks like it holds a credential, as it was sent: move it to a variable in http-client.private.env.json before committing")
	}
	if strings.Contains(req.Body, "{{") || strings.Contains(raw, "{{") {
		r.p.Note(req.Name, "{{ }}", "the capture has literal {{ }} in it, which apic reads as a variable: check the request")
	}
}

// query is the URL's query with the value of every parameter named like
// a credential replaced by a variable. Everything else is kept as it
// was written, encoding included.
func (r *reader) query(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		name, value, found := strings.Cut(part, "=")
		if !found || value == "" {
			continue
		}
		plain, err := url.QueryUnescape(name)
		if err != nil {
			plain = name
		}
		if scaffold.Secret(plain) {
			parts[i] = name + "=" + r.secrets.Var(plain, value)
		}
	}
	return strings.Join(parts, "&")
}

func form(params []pair) string {
	fields := make([]string, len(params))
	for i, p := range params {
		fields[i] = url.QueryEscape(p.Name) + "=" + url.QueryEscape(p.Value)
	}
	return strings.Join(fields, "&")
}

// dropped reports whether a header is the browser's own and not the
// API's: what the HTTP client sets for itself, what says which page the
// request came from, and HTTP/2's pseudo-headers.
func dropped(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ":") || strings.HasPrefix(lower, "sec-") {
		return true
	}
	switch lower {
	case "host", "content-length", "connection", "accept-encoding", "user-agent", "referer", "origin",
		"cache-control", "pragma", "upgrade-insecure-requests", "accept-language", "dnt", "priority", "te",
		"if-none-match", "if-modified-since", "keep-alive", "transfer-encoding":
		return true
	}
	return false
}

// summary notes what was left out of the whole capture.
func (r *reader) summary() {
	note := func(n int, what, reason string) {
		if n > 0 {
			r.p.Note("collection", fmt.Sprintf("%d %s", n, what), reason)
		}
	}
	note(r.assets, "page assets and preflights", "the page itself, its images, fonts, stylesheets and scripts, and OPTIONS requests are not the API; left out")
	note(r.repeats, "repeated requests", "the same method, URL and body as an earlier request; written once")
	note(r.others, "other entries", "not http or https, or to a host --har-host does not name; left out")
	note(r.over, "requests", fmt.Sprintf("past the first %d; left out (filter the capture, or pass --har-host)", scaffold.MaxRequests))
}

func (r *reader) why() string {
	if len(r.keep) > 0 {
		return " to the hosts --har-host names"
	}
	if r.assets > 0 {
		return fmt.Sprintf(" (%d page assets and preflights were left out)", r.assets)
	}
	return ""
}
