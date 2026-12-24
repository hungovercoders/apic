// Package runner executes parsed requests: it resolves variables, sends the
// request, evaluates captures and assertions, and persists captured values
// to the session.
package runner

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hungovercoders/apic/internal/assert"
	"github.com/hungovercoders/apic/internal/auth"
	"github.com/hungovercoders/apic/internal/env"
	"github.com/hungovercoders/apic/internal/history"
	"github.com/hungovercoders/apic/internal/httpfile"
	"github.com/hungovercoders/apic/internal/openapi"
	"github.com/hungovercoders/apic/internal/project"
	"github.com/hungovercoders/apic/internal/selector"
	"github.com/hungovercoders/apic/internal/session"
	"github.com/hungovercoders/apic/internal/suggest"
	"github.com/hungovercoders/apic/internal/template"
)

// Version is stamped by the CLI for the User-Agent header.
var Version = "dev"

// Options controls a Runner.
type Options struct {
	Env       string            // environment name from http-client.env.json
	Vars      map[string]string // --var overrides
	NoSession bool              // do not read or write .apic/session.json
	Timeout   time.Duration     // default per-request timeout
	Insecure  bool              // skip TLS verification
	KeepGoing bool              // in a flow, continue after a failure
	// Delay is the pause before each request of a flow after the first
	// (--delay): for an API that limits how fast it may be asked.
	Delay  time.Duration
	Redact bool // mask every request value and capture in output (for CI logs)
	// Asserts and Captures are added to each request Run is called for,
	// not to the dependencies it pulls in through `# @ref`: `apic run
	// --assert` and `--capture`, which the caller has checked.
	Asserts  []httpfile.Assert
	Captures []httpfile.Capture
	// Output saves the response body of the request Run is called for to
	// this path (relative to the working directory, overwriting), as a
	// `>>! file` in the request would; `apic run --output`. Dependencies
	// the request pulls in through `# @ref` keep their own `>>` lines.
	Output string
	// MaxBodyBytes caps the response body read into memory; zero means
	// apic.yaml's maxBodyBytes, then DefaultMaxBodyBytes.
	MaxBodyBytes int64
	Session      *session.Store // use this store instead of opening .apic/session.json (tests use session.NewMemory())
	// Cookies switches the cookie jar on (--cookies); apic.yaml's `cookies:
	// true` does the same. CookieJar is the jar to use instead of opening
	// .apic/cookies.json (tests and `apic test` scenarios pass their own).
	Cookies   bool
	CookieJar *session.Jar
	// Retry is the default retry policy ("<n> [interval]", see ParseRetry)
	// for requests without `# @retry`; empty means apic.yaml's retry, then
	// none. NoRetry switches every retry off.
	Retry   string
	NoRetry bool
	// CACert, Cert and Key are the --cacert, --cert and --key flags: a PEM
	// bundle to trust and a client certificate to present. They override
	// apic.yaml's tls section and the environment's SSLConfiguration.
	CACert string
	Cert   string
	Key    string
	// Proxy is the --proxy flag, an http, https or socks5 URL that beats
	// apic.yaml's proxy and the environment; NoProxy (--no-proxy) sends
	// every request directly, whatever is configured.
	Proxy   string
	NoProxy bool
	// Resolve is --resolve: "host:port:address" values naming where the
	// connections for a host and port are made instead.
	Resolve []string
	// OpenAPI is the --openapi flag: an OpenAPI 3 document every response
	// is checked against, which beats apic.yaml's openapi; NoOpenAPI
	// (--no-openapi) checks against none, whatever is configured.
	OpenAPI   string
	NoOpenAPI bool
	// OpenAPIBase is the --openapi-base flag: where the document's paths
	// sit when the API is served under a prefix the document does not
	// name, as a URL or a path, with {{variables}} allowed. It beats
	// apic.yaml's openapiBase.
	OpenAPIBase string
	// NoHistory records no responses whatever apic.yaml's history says:
	// `apic test` and the iterations of `apic run --data` set it, so a
	// test suite or a data file does not push a request's history out.
	NoHistory bool
	// CheckHost, when set, is asked before anything is sent to a URL: a
	// request, or an auth token endpoint. Its error stops the request. A
	// server that sends requests for someone else (apic mcp) sets it; the
	// command line does not. A redirect is not asked about: one that
	// leaves the host has already lost its credentials.
	CheckHost func(*url.URL) error
}

// hostCheck is a transport that asks Options.CheckHost about every request
// that is not a redirect being followed.
type hostCheck struct {
	base  http.RoundTripper
	check func(*url.URL) error
}

func (h hostCheck) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Response == nil {
		if err := h.check(req.URL); err != nil {
			return nil, err
		}
	}
	return h.base.RoundTrip(req)
}

// Progress reports one failed attempt of a request that is being retried,
// before the runner waits and sends it again.
type Progress struct {
	Req     *httpfile.Request
	Attempt int    // the attempt that just failed, from 1
	Max     int    // attempts the policy allows
	Failure string // why it failed: the first failed assertion, or the error
}

// Runner executes requests for one project.
type Runner struct {
	Project *project.Project
	Envs    *env.Environments
	Session *session.Store
	// Jar is the cookie jar, nil unless cookies are switched on. It is
	// in-memory under --no-session and persisted to .apic/cookies.json
	// otherwise.
	Jar *session.Jar
	// History records each named request's response when apic.yaml sets
	// `history: N`; nil when it does not, under --no-session, or with
	// Options.NoHistory.
	History *history.Store
	Opts    Options
	Stderr  io.Writer // interactive prompts such as device-code sign-in; nil means os.Stderr
	// Interactive says a person is at the terminal: an OAuth2 grant that
	// needs a browser may open one. The CLI sets it when stdin and stderr
	// are terminals and --json is off; MCP and apic test leave it off.
	Interactive bool
	// Progress, when set, is called after each failed attempt of a request
	// that will be retried.
	Progress func(Progress)
	// OnResult, when set, is called by RunAll as each request finishes,
	// with its result (never nil) and the error, if any, that stopped it.
	OnResult func(*Result, error)

	sleep   func(ctx context.Context, d time.Duration) error // between attempts and for @sleep; tests replace it
	resolve map[string]string                                // --resolve: the address to dial for a host:port
	paced   bool                                             // a flow has sent a request, so the next waits Opts.Delay
	// named are the requests a target named directly (get-user,
	// users.http#3): RunAll sends them even when they are # @disabled.
	named map[*httpfile.Request]bool
	// Now is the clock the time built-ins read; nil means time.Now.
	// Tests set it to pin `$timestamp` and friends.
	Now      func() time.Time
	proxy    *proxySettings    // --proxy or apic.yaml's proxy; nil means the environment
	contract *openapi.Contract // --openapi or apic.yaml's openapi; nil checks nothing
	// conformed counts the responses checked against the contract in
	// this run: while it is none, a response the document has no path
	// for is worth a warning.
	conformed int
	digest    *auth.DigestState // Digest challenges seen this invocation, per server
	results   map[string]*Result
	captured  map[string]string
	tlsMu     sync.Mutex
	tlsCache  map[string]*tls.Config
	// transports are shared across the requests of one invocation, keyed
	// by their TLS settings, so a flow reuses its connections.
	transports map[string]*http.Transport
}

// New builds a Runner, loading env files and the session.
func New(p *project.Project, opts Options) (*Runner, error) {
	for _, d := range p.Diagnostics {
		if d.Severity == "error" {
			return nil, usagef(CodeInvalidFile, "%s:%d: %s (run `apic validate`)", d.Path, d.Line, d.Message)
		}
	}
	if opts.Env == "" {
		opts.Env = p.Config.Env
	}
	if opts.Timeout == 0 {
		opts.Timeout = 30 * time.Second
		if p.Config.Timeout != "" {
			d, err := time.ParseDuration(p.Config.Timeout)
			if err != nil {
				return nil, usagef(CodeProject, "apic.yaml: bad timeout %q", p.Config.Timeout)
			}
			opts.Timeout = d
		}
	}
	envs, err := env.Load(p.Root)
	if err != nil {
		return nil, usagef(CodeProject, "%v", err)
	}
	if opts.Env != "" && !envs.Has(opts.Env) {
		if names := envs.Names(); len(names) > 0 {
			if closest := suggest.Closest(opts.Env, names); len(closest) > 0 {
				ue := Usagef(CodeEnvironment, "environment %q not found in %s; %s (have: %s)", opts.Env, env.PublicFile, suggest.Phrase(closest), strings.Join(names, ", "))
				ue.Suggestions = closest
				return nil, ue
			}
			return nil, usagef(CodeEnvironment, "environment %q not found in %s (have: %s)", opts.Env, env.PublicFile, strings.Join(names, ", "))
		}
		return nil, usagef(CodeEnvironment, "environment %q requested but no %s found in %s", opts.Env, env.PublicFile, p.Root)
	}
	resolve, err := parseResolve(opts.Resolve)
	if err != nil {
		return nil, err
	}
	absFlagPaths(&opts)
	r := &Runner{resolve: resolve, Project: p, Envs: envs, Opts: opts, Stderr: os.Stderr, results: map[string]*Result{}, captured: map[string]string{}, sleep: sleepCtx, digest: auth.NewDigestState()}
	if raw, fromFlag := opts.Proxy, opts.Proxy != ""; raw != "" || p.Config.Proxy != "" {
		if raw == "" {
			raw = p.Config.Proxy
		}
		u, err := parseProxy(raw, proxySource(fromFlag))
		if err != nil {
			return nil, err
		}
		r.proxy = &proxySettings{url: u, source: proxySource(fromFlag), noProxy: p.Config.NoProxy}
	}
	if r.contract, err = loadContract(p, opts); err != nil {
		return nil, err
	}
	switch {
	case opts.Session != nil:
		r.Session = opts.Session
	case !opts.NoSession:
		if r.Session, err = session.Open(p.Root); err != nil {
			return nil, usagef(CodeSession, "session: %v", err)
		}
	}
	if p.Config.History > 0 && !opts.NoSession && !opts.NoHistory {
		r.History = history.New(p.Root, p.Config.History)
	}
	if opts.Cookies || p.Config.Cookies {
		switch {
		case opts.CookieJar != nil:
			r.Jar = opts.CookieJar
		case opts.NoSession:
			r.Jar = session.NewMemoryJar()
		default:
			if r.Jar, err = session.OpenJar(p.Root); err != nil {
				return nil, usagef(CodeSession, "cookies: %v", err)
			}
		}
	}
	return r, nil
}

// absFlagPaths makes the paths that came from flags absolute. They are
// the user's own, relative to where they typed them, which absolute paths
// tell apart from the project's confined ones.
func absFlagPaths(opts *Options) {
	for _, p := range []*string{&opts.CACert, &opts.Cert, &opts.Key, &opts.OpenAPI} {
		if *p != "" {
			if abs, err := filepath.Abs(*p); err == nil {
				*p = abs
			}
		}
	}
}

// Resolved is a request with every placeholder substituted.
type Resolved struct {
	Name    string            `json:"name,omitempty"`
	File    string            `json:"file"`
	Line    int               `json:"line"`
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers []httpfile.Header `json:"-"`
	Body    string            `json:"-"`
	Auth    string            `json:"auth,omitempty"` // auth type applied, e.g. "aws"
	// HTTPVersion is the version the request line asks for, HTTP/1.1 or
	// HTTP/2; empty when it names none and the protocol is negotiated.
	HTTPVersion string `json:"http_version,omitempty"`
	// TLS is the non-default TLS setup for this request's host: a private
	// CA, a client certificate or no verification.
	TLS *TLSInfo `json:"tls,omitempty"`
	// Proxy is the proxy the request goes through, when one is configured
	// by flag, apic.yaml or the environment.
	Proxy    *ProxyInfo `json:"proxy,omitempty"`
	AuthSpec *auth.Spec `json:"-"` // rendered spec (contains secrets)
	// SecretHeaders names headers whose value came from a secret source
	// (private env file, .env, session or a capture).
	SecretHeaders map[string]bool `json:"-"`
	urlSecrets    []string        // secret values substituted into the URL, for DisplayURL
	// Parts are the parts of a multipart/form-data body, for renderers and
	// the curl exporter; Body then holds a one-line summary of them.
	Parts   []FormPart `json:"-"`
	rawBody []byte     // the assembled multipart body, sent as is
	missing []string
	// secret says a value from a secret source (private env file, .env,
	// the session, a capture, --var) or a credential went into the
	// request, so a file its response is saved to is created 0600.
	secret bool
}

// FormPart is one part of a resolved multipart/form-data body. Value is
// the rendered text of a text part; File is the path of a file part,
// relative to the project root, as `apic curl` needs it.
type FormPart struct {
	Name        string
	Filename    string
	ContentType string
	Value       string
	File        string
	Size        int
}

// BodyBytes returns the bytes the request sends: the assembled multipart
// body when there is one, else the rendered body.
func (r Resolved) BodyBytes() []byte {
	if r.rawBody != nil {
		return r.rawBody
	}
	return []byte(r.Body)
}

// MarshalJSON renders headers as an object (sensitive values masked) and the
// body as a string. Result.MarshalJSON applies --redact on top.
func (r Resolved) MarshalJSON() ([]byte, error) {
	return r.marshal(false)
}

func (r Resolved) marshal(redact bool) ([]byte, error) {
	type alias Resolved
	return json.Marshal(struct {
		alias
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body,omitempty"`
	}{alias(r.view(redact)), headerMap(r.DisplayHeaders(redact)), r.DisplayBody(redact)})
}

// Masked is what a hidden value is replaced with in output.
const Masked = "***"

// sensitiveHeaders are masked in every output regardless of where their
// value came from.
var sensitiveHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true,
	"x-api-key": true, "x-auth-token": true, "api-key": true, "x-amz-security-token": true,
}

// DisplayHeaders returns the request headers with sensitive values masked;
// with redact set every value is masked.
func (r Resolved) DisplayHeaders(redact bool) []httpfile.Header {
	out := make([]httpfile.Header, len(r.Headers))
	for i, h := range r.Headers {
		out[i] = h
		if redact || sensitiveHeaders[strings.ToLower(h.Name)] || r.SecretHeaders[h.Name] {
			out[i].Value = Masked
		}
	}
	return out
}

// DisplayBody returns the body, or the mask when redacting.
func (r Resolved) DisplayBody(redact bool) string {
	if redact && r.Body != "" {
		return Masked
	}
	return r.Body
}

// DisplayURL returns the URL as written, or when redacting with its
// credentials masked: the userinfo, every query value, and any secret
// value that was substituted into the path.
func (r Resolved) DisplayURL(redact bool) string {
	if !redact {
		return r.URL
	}
	base, query, hasQuery := strings.Cut(r.URL, "?")
	if scheme, rest, ok := strings.Cut(base, "://"); ok {
		authority, _, _ := strings.Cut(rest, "/")
		if i := strings.LastIndex(authority, "@"); i >= 0 {
			base = scheme + "://" + Masked + authority[i:] + base[len(scheme)+3+len(authority):]
		}
	}
	for _, v := range r.urlSecrets {
		for _, form := range []string{v, url.PathEscape(v), url.QueryEscape(v)} {
			base = strings.ReplaceAll(base, form, Masked)
		}
	}
	if !hasQuery {
		return base
	}
	parts := strings.Split(query, "&")
	for i, p := range parts {
		if k, _, has := strings.Cut(p, "="); has {
			parts[i] = k + "=" + Masked
		}
	}
	return base + "?" + strings.Join(parts, "&")
}

func (r Resolved) view(redact bool) Resolved {
	out := r
	out.URL = r.DisplayURL(redact)
	return out
}

func headerMap(hs []httpfile.Header) map[string]string {
	m := map[string]string{}
	for _, h := range hs {
		m[h.Name] = h.Value
	}
	return m
}

// Base64 is Response.BodyEncoding for a body that is not text.
const Base64 = "base64"

// Response is the JSON-friendly view of a response.
type Response struct {
	Status     int               `json:"status"`
	StatusText string            `json:"status_text"`
	Headers    map[string]string `json:"headers"`
	Body       any               `json:"body"` // parsed JSON when the body is JSON, else a string
	// BodyEncoding is Base64 when the body is not text (not valid UTF-8),
	// in which case Body is the base64 of the bytes; empty otherwise.
	// Renderers read it to show a size instead of the bytes.
	BodyEncoding string `json:"body_encoding,omitempty"`
	// BodyTruncated says Body is the first Result.BodyLimit bytes of the
	// response, as text, because the caller asked for a bounded body
	// (`apic run --body-limit`); Size is still the whole body's.
	BodyTruncated bool  `json:"body_truncated,omitempty"`
	DurationMs    int64 `json:"duration_ms"`
	Size          int   `json:"size"`
	// Proto is the protocol the response came over: "HTTP/1.1", "HTTP/2.0".
	Proto string `json:"proto,omitempty"`
	// Timings is where the round trip went, from net/http/httptrace.
	Timings *Timings `json:"timings,omitempty"`
}

// Timings breaks a round trip down: name resolution, the TCP connection,
// the TLS handshake, the wait for the first response byte, and the total
// including the body. A reused connection has no DNS, connect or TLS
// time. Redirects and a digest challenge add their hops' times together.
type Timings struct {
	DNSMs     int64 `json:"dns_ms"`
	ConnectMs int64 `json:"connect_ms"`
	TLSMs     int64 `json:"tls_ms"`
	TTFBMs    int64 `json:"ttfb_ms"`
	TotalMs   int64 `json:"total_ms"`
	Reused    bool  `json:"reused"`
}

// traceTimes collects httptrace callbacks for one request. The hooks may
// run on several goroutines at once (a dual-stack host is dialled in
// parallel) and after the request has returned, so every field sits
// behind the mutex and the connection time is that of the dial that won:
// from the first ConnectStart to the first successful ConnectDone.
type traceTimes struct {
	mu                         sync.Mutex
	start                      time.Time
	dnsStart, connStart, tlsAt time.Time
	dns, connect, tls          time.Duration
	firstByte                  time.Time
	reused                     bool
}

func (t *traceTimes) trace() *httptrace.ClientTrace {
	locked := func(f func()) func() {
		return func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			f()
		}
	}
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { locked(func() { t.dnsStart = time.Now() })() },
		DNSDone: func(httptrace.DNSDoneInfo) {
			locked(func() {
				if !t.dnsStart.IsZero() {
					t.dns += time.Since(t.dnsStart)
					t.dnsStart = time.Time{}
				}
			})()
		},
		ConnectStart: func(string, string) {
			locked(func() {
				if t.connStart.IsZero() {
					t.connStart = time.Now()
				}
			})()
		},
		ConnectDone: func(_, _ string, err error) {
			locked(func() {
				if err == nil && !t.connStart.IsZero() && t.connect == 0 {
					t.connect = time.Since(t.connStart)
				}
			})()
		},
		TLSHandshakeStart: func() { locked(func() { t.tlsAt = time.Now() })() },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			locked(func() {
				if err == nil && !t.tlsAt.IsZero() {
					t.tls += time.Since(t.tlsAt)
					t.tlsAt = time.Time{}
				}
			})()
		},
		GotConn:              func(info httptrace.GotConnInfo) { locked(func() { t.reused = info.Reused })() },
		GotFirstResponseByte: func() { locked(func() { t.firstByte = time.Now() })() },
	}
}

// timings snapshots the collected times; a hook that fires later (a
// losing dial finishing after the response) cannot change the report.
func (t *traceTimes) timings(total time.Duration) *Timings {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := &Timings{DNSMs: t.dns.Milliseconds(), ConnectMs: t.connect.Milliseconds(), TLSMs: t.tls.Milliseconds(), TotalMs: total.Milliseconds(), Reused: t.reused}
	if !t.firstByte.IsZero() {
		out.TTFBMs = t.firstByte.Sub(t.start).Milliseconds()
	} else {
		out.TTFBMs = out.TotalMs
	}
	return out
}

// Result is the outcome of running one request.
type Result struct {
	OK       bool              `json:"ok"`
	Request  Resolved          `json:"request"`
	Response *Response         `json:"response,omitempty"`
	Captures map[string]string `json:"captures,omitempty"`
	Asserts  []assert.Result   `json:"asserts,omitempty"`
	Errors   []string          `json:"errors,omitempty"`
	// Warnings are problems that did not fail the request, such as a
	// response history that could not be written.
	Warnings []string `json:"warnings,omitempty"`
	// Error is the error that stopped the request, with its catalogue
	// code, when one did; Errors keeps the message too.
	Error *ErrorInfo `json:"error,omitempty"`
	// DryRun marks a result from DryRun: the request as it would be sent,
	// with no response because nothing was.
	DryRun bool `json:"dry_run,omitempty"`
	// Recorded says the response history took this response, under
	// RecordKey (see HistoryKey), so `apic select` can read it; otherwise
	// Unrecorded says why not. Set by record, read by the renderers.
	Recorded   bool   `json:"-"`
	RecordKey  string `json:"-"`
	Unrecorded string `json:"-"`
	// BodyLimit, when set, bounds the body the displays show (the JSON,
	// --body-only and the report) to that many bytes, marking the
	// response BodyTruncated. It is for a caller whose context the body
	// goes into, an agent above all; the response history keeps the
	// whole body, which `apic select` reads.
	BodyLimit int `json:"-"`
	// Attempts is how many times the request was sent under a `# @retry`
	// policy (or --retry, or retry in apic.yaml); zero when none applied.
	Attempts int `json:"attempts,omitempty"`
	// SavedTo is where the response body was written, for a request with a
	// `>> file` line or a run with --output: relative to the project root
	// when inside it, else as given.
	SavedTo string `json:"saved_to,omitempty"`
	// Deps are the results of the requests `# @ref` and `# @forceRef` ran
	// first, in run order; a dependency's own dependencies nest under it.
	Deps []*Result `json:"ran_first,omitempty"`
	// Skipped says why a flow did not send the request: "disabled" for
	// `# @disabled`. A skipped result is OK and has no response.
	Skipped string `json:"skipped,omitempty"`
	// Iteration is the row of `apic run --data` this result belongs to.
	Iteration *Iteration `json:"iteration,omitempty"`
	Redact    bool       `json:"-"` // set from Options.Redact
	// unmatched is the request whose response fell under no path of the
	// OpenAPI document, as "GET /path"; see Runner.unchecked.
	unmatched string
	raw       *selector.Response
	req       *httpfile.Request
	// authNote says what the auth did on the wire beyond setting a header:
	// for digest, whether a challenge was answered. Shown by run -v.
	authNote string
}

// AuthNote reports what the request's auth did on the wire, for verbose
// output: "digest: 401 challenge answered (2 requests)" and the like.
// Empty for the header-setting types.
func (r *Result) AuthNote() string { return r.authNote }

// Req returns the request this result is for, so a caller holding results
// of dependencies (Deps) can map them back to the requests that produced
// them. It is nil for results built by hand.
func (r *Result) Req() *httpfile.Request { return r.req }

// fail records a problem found after the response came back, such as a
// save that could not be written; the request then counts as failed.
func (r *Result) fail(msg string) {
	r.Errors = append(r.Errors, msg)
	r.OK = false
}

// MarshalJSON masks sensitive request and response headers always, and
// everything (headers, bodies, query values, captures and assertion values)
// when Redact is set.
//
// The shadowing fields sit at a shallower depth than the embedded alias, so
// encoding/json picks them over the originals.
func (r Result) MarshalJSON() ([]byte, error) {
	type alias Result
	out := struct {
		alias
		Request   json.RawMessage   `json:"request"`
		Captures  map[string]string `json:"captures,omitempty"`
		Response  *Response         `json:"response,omitempty"`
		Asserts   []assert.Result   `json:"asserts,omitempty"`
		Iteration *Iteration        `json:"iteration,omitempty"`
	}{alias: alias(r), Captures: r.DisplayCaptures(), Response: r.DisplayResponse(), Asserts: r.DisplayAsserts(), Iteration: r.Iteration}
	if it := r.Iteration; it != nil && r.Redact {
		// A row is data the caller supplied, which may hold secrets.
		masked := *it
		masked.Row = map[string]string{}
		for k := range it.Row {
			masked.Row[k] = Masked
		}
		out.Iteration = &masked
	}
	req, err := r.Request.marshal(r.Redact)
	if err != nil {
		return nil, err
	}
	out.Request = req
	return json.Marshal(out)
}

// Iteration places a result in a data-driven run: which row of how many,
// and the row's values (the variables it supplied).
type Iteration struct {
	Index int               `json:"index"` // 1-based
	Total int               `json:"total"`
	Row   map[string]string `json:"row"`
}

// DisplayCaptures returns captures, masked when redacting.
func (r Result) DisplayCaptures() map[string]string {
	if !r.Redact || len(r.Captures) == 0 {
		return r.Captures
	}
	out := map[string]string{}
	for k := range r.Captures {
		out[k] = Masked
	}
	return out
}

// Raw returns the underlying response for renderers.
func (r *Result) Raw() *selector.Response { return r.raw }

// DryRun resolves a request as Run would and stops there: no dependency
// runs, no auth is applied, nothing is sent and nothing is captured. A
// variable a `# @ref` dependency would capture is left as its placeholder
// with a warning saying so, since the run would supply it; any other
// missing variable is the error the run would give. The result carries
// the request and DryRun set, for an agent (or a person) to look at
// before a call that changes something.
func (r *Runner) DryRun(req *httpfile.Request) (*Result, error) {
	resolved, err := r.Resolve(req)
	if err != nil {
		return nil, err
	}
	result := &Result{Request: *resolved, OK: true, Redact: r.Opts.Redact, DryRun: true, req: req}
	if len(resolved.missing) == 0 {
		return result, nil
	}
	supplied := map[string]string{}
	for _, v := range r.Describe(req).Variables {
		if v.RefRuns {
			supplied[v.Name] = v.CapturedBy
		}
	}
	var missing []string
	for _, e := range resolved.missing {
		by, ok := supplied[e]
		if !ok {
			missing = append(missing, e)
			continue
		}
		if by == "" { // a `login.response.body.$.token` reference
			by, _, _ = strings.Cut(e, ".response.")
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("{{%s}} is not set; a run would send %s first (# @ref) and capture it", e, by))
	}
	if len(missing) > 0 {
		return nil, r.MissingError(req, missing)
	}
	return result, nil
}

// Resolve substitutes variables in a request without sending it.
func (r *Runner) Resolve(req *httpfile.Request) (*Resolved, error) {
	res := &Resolved{Name: req.Name, File: req.File.Path, Line: req.Line, Method: req.Method}
	res.HTTPVersion, _ = req.Protocol() // an unsupported version is refused when sending
	var missing []string
	render := func(s string) (string, error) {
		out, err := template.Render(s, func(e string) (string, bool, error) { return r.resolveExpr(req, e) })
		var me *template.MissingError
		if errors.As(err, &me) {
			missing = append(missing, me.Exprs...)
			return out, nil
		}
		return out, err
	}
	var err error
	if res.URL, err = render(strings.TrimSpace(req.URL)); err != nil {
		return nil, usagef(CodeBuild, "%s:%d: %v", req.File.Path, req.Line, err)
	}
	res.TLS = r.tlsInfoForURL(res.URL)
	res.Proxy = r.ProxyInfo(res.URL)
	res.SecretHeaders = map[string]bool{}
	usesSecret := func(text string) bool {
		for _, e := range template.Exprs(text) {
			if _, _, secret, _ := r.resolveExprMeta(req, e, &expansion{}); secret {
				return true
			}
		}
		return false
	}
	res.secret = usesSecret(req.URL)
	for _, e := range template.Exprs(req.URL) {
		// A base URL is where the request goes, not a credential, however
		// it was passed in; anything else secret in the URL is masked by
		// --redact wherever it sits.
		if v, _, secret, _ := r.resolveExprMeta(req, e, &expansion{}); secret && v != "" && !strings.Contains(v, "://") {
			res.urlSecrets = append(res.urlSecrets, v)
		}
	}
	graphql := req.IsGraphQL()
	for _, h := range req.Headers {
		if graphql && strings.EqualFold(h.Name, httpfile.GraphQLHeader) {
			continue // an editor marker, never sent
		}
		v, err := render(h.Value)
		if err != nil {
			return nil, usagef(CodeBuild, "%s:%d: header %s: %v", req.File.Path, req.Line, h.Name, err)
		}
		res.Headers = append(res.Headers, httpfile.Header{Name: h.Name, Value: v})
		if usesSecret(h.Value) {
			res.SecretHeaders[h.Name] = true
			res.secret = true
		}
	}
	body := req.Body
	templated := true
	if req.BodyFile != "" {
		data, err := r.readBodyFile(req, req.BodyFile, "body file")
		if err != nil {
			return nil, err
		}
		body, templated = string(data), req.BodyFileTemplated
	}
	if templated && usesSecret(body) {
		res.secret = true // a password in a login body, a token in a multipart part
	}
	if graphql {
		// The query and the variables become the JSON envelope a GraphQL
		// server reads, sent as a POST whatever the request line said.
		if res.Body, err = r.graphqlBody(req, body, templated, render); err != nil {
			return nil, err
		}
		res.Method = "POST"
		if _, has := req.Header("Content-Type"); !has {
			res.Headers = append(res.Headers, httpfile.Header{Name: "Content-Type", Value: "application/json"})
		}
		body = ""
	} else if req.BodyFile != "" && !templated {
		res.Body = body
		body = ""
	}
	if m, err := req.Multipart(); err != nil {
		return nil, usagef(CodeInvalidFile, "%s:%d: %v", req.File.Path, req.Line, err)
	} else if m != nil {
		if res.rawBody, res.Parts, err = r.multipartBody(req, m, render); err != nil {
			return nil, err
		}
		res.Body = fmt.Sprintf("<multipart: %d part%s, %d file%s>", len(m.Parts), plural(len(m.Parts)), m.Files(), plural(m.Files()))
		body = ""
	}
	if body != "" {
		if res.Body, err = render(body); err != nil {
			return nil, usagef(CodeBuild, "%s:%d: body: %v", req.File.Path, req.Line, err)
		}
	}
	if spec, err := r.authSpec(req); err != nil {
		return nil, err
	} else if spec != nil {
		rendered, err := spec.Render(render)
		if err != nil {
			return nil, usagef(CodeAuth, "%s:%d: @auth: %v", req.File.Path, req.Line, err)
		}
		res.Auth, res.AuthSpec = spec.Type, rendered
		res.secret = true
	}
	res.missing = dedupe(missing)
	return res, nil
}

// graphqlBody builds the `{"query", "variables"}` body of a GraphQL
// request from the text of its body (inline or from a file), rendering
// the placeholders in both halves when templated.
func (r *Runner) graphqlBody(req *httpfile.Request, body string, templated bool, render func(string) (string, error)) (string, error) {
	query, variables := httpfile.SplitGraphQL(body)
	if query == "" {
		return "", usagef(CodeInvalidFile, "%s:%d: a GraphQL request needs a query in its body", req.File.Path, req.Line)
	}
	if templated {
		var err error
		if query, err = render(query); err != nil {
			return "", usagef(CodeBuild, "%s:%d: body: %v", req.File.Path, req.Line, err)
		}
		if variables, err = render(variables); err != nil {
			return "", usagef(CodeBuild, "%s:%d: variables: %v", req.File.Path, req.Line, err)
		}
	}
	out, err := httpfile.GraphQLEnvelope(query, variables)
	if err != nil {
		return "", usagef(CodeBuild, "%s:%d: %v", req.File.Path, req.Line, err)
	}
	return out, nil
}

// authSpec returns the parsed auth spec for a request: its own `# @auth`
// directive, else auth.default from apic.yaml, else nil.
func (r *Runner) authSpec(req *httpfile.Request) (*auth.Spec, error) {
	raw, ok := req.Directive("auth")
	where := fmt.Sprintf("%s:%d", req.File.Path, req.Line)
	if !ok {
		raw = r.Project.Config.Auth.Default
		where = project.ConfigFile + " auth.default"
		if strings.TrimSpace(raw) == "" {
			return nil, nil
		}
	}
	spec, err := auth.Parse(raw)
	if err != nil {
		return nil, usagef(CodeAuth, "%s: %v", where, err)
	}
	if spec.Type == "none" {
		return nil, nil
	}
	return spec, nil
}

// AuthSource reports the auth spec template for describe: the raw text and
// where it was declared.
func (r *Runner) AuthSource(req *httpfile.Request) (raw, source string) {
	if v, ok := req.Directive("auth"); ok {
		return v, "request"
	}
	if r.Project.Config.Auth.Default != "" {
		return r.Project.Config.Auth.Default, project.ConfigFile
	}
	return "", ""
}

// sessionCache adapts the session store to auth.Cache, scoped to the
// current environment.
type sessionCache struct {
	r *Runner
}

func (c sessionCache) Get(key string) (string, bool) {
	if c.r.Session == nil {
		return "", false
	}
	return c.r.Session.Get(c.r.Opts.Env, key)
}

func (c sessionCache) Set(key, value string) error {
	if c.r.Session == nil {
		return nil
	}
	c.r.Session.Set(c.r.Opts.Env, map[string]string{key: value})
	return c.r.Session.Save()
}

func (r *Runner) authEnv() (*auth.Env, error) {
	// Token endpoints get the project-wide settings, not a host override.
	tr, err := r.transport("", protoAny)
	if err != nil {
		return nil, err
	}
	e := &auth.Env{
		AllowExec:   r.Project.Config.Auth.AllowExec,
		ExecTrusted: project.ExecTrusted(r.Project.Root),
		Stderr:      r.Stderr,
		Interactive: r.Interactive,
		Client:      &http.Client{Timeout: r.Opts.Timeout, Transport: tr},
	}
	if r.Opts.CheckHost != nil {
		e.Client.Transport = hostCheck{base: tr, check: r.Opts.CheckHost}
	}
	if r.Session != nil {
		e.Cache = sessionCache{r}
	}
	return e, nil
}

// Render substitutes {{placeholders}} in arbitrary text using the runner's
// variables (no file-level @vars, since no request is in scope).
func (r *Runner) Render(s string) (string, error) {
	return template.Render(s, func(e string) (string, bool, error) { return r.resolveExpr(nil, e) })
}

// Capture stores a value in the capture layer, below --var and shell
// overrides and above the environment files, exactly like `# @capture`.
func (r *Runner) Capture(name, value string) {
	if r.captured == nil {
		r.captured = map[string]string{}
	}
	r.captured[name] = value
}

// Results returns the named responses of this run, for
// `{{name.response...}}` references.
func (r *Runner) Results() map[string]*Result {
	out := make(map[string]*Result, len(r.results))
	for k, v := range r.results {
		out[k] = v
	}
	return out
}

// SetResult registers a named response, e.g. one carried over from
// another runner.
func (r *Runner) SetResult(name string, res *Result) {
	if r.results == nil {
		r.results = map[string]*Result{}
	}
	r.results[name] = res
}

// Captured returns a copy of the values captured during this run.
func (r *Runner) Captured() map[string]string {
	out := make(map[string]string, len(r.captured))
	for k, v := range r.captured {
		out[k] = v
	}
	return out
}

// SetVar adds or overrides a variable at --var precedence.
func (r *Runner) SetVar(name, value string) {
	if r.Opts.Vars == nil {
		r.Opts.Vars = map[string]string{}
	}
	r.Opts.Vars[name] = value
}

// MissingError explains unresolved variables with a hint on how to provide them.
func (r *Runner) MissingError(req *httpfile.Request, missing []string) error {
	var parts []string
	for _, m := range missing {
		info, _, _ := r.lookup(req, m, &expansion{})
		hint := fmt.Sprintf("pass --var %s=... or add it to %s", m, env.PublicFile)
		if info.CapturedBy != "" {
			hint = fmt.Sprintf("it is captured by request %q; run `apic run %s` first, or pass --var %s=...", info.CapturedBy, info.CapturedBy, m)
		} else if name, sel, ok := strings.Cut(m, ".response."); ok {
			if res, ran := r.results[name]; ran && res.raw != nil {
				hint = fmt.Sprintf("the response of %q has nothing at %s", name, sel)
			} else {
				hint = fmt.Sprintf("request %q has not run in this invocation; add `# @ref %s`, run the whole file as a flow, or capture the value with # @capture", name, name)
			}
		} else if strings.HasPrefix(m, "$") {
			hint = "built-in could not be resolved"
		}
		parts = append(parts, fmt.Sprintf("{{%s}}: %s", m, hint))
	}
	return usagef(CodeMissingVariable, "%s:%d: missing variable%s\n  %s", req.File.Path, req.Line, plural(len(missing)), strings.Join(parts, "\n  "))
}

func refKey(ref httpfile.Ref) string {
	if ref.Force {
		return "@forceRef"
	}
	return "@ref"
}

// cycleError names a `# @ref` chain that leads back to a request already
// on it, as "a -> b -> a".
func (r *Runner) cycleError(req *httpfile.Request, ref httpfile.Ref, chain []*httpfile.Request, target *httpfile.Request) error {
	var ids []string
	for _, c := range chain {
		if c == target || len(ids) > 0 {
			ids = append(ids, c.ID())
		}
	}
	ids = append(ids, target.ID())
	return usagef(CodeRef, "%s:%d: %s %s is a cycle: %s", req.File.Path, ref.Line, refKey(ref), ref.ID, strings.Join(ids, " -> "))
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// Run resolves, sends and evaluates a single request. A non-nil error is a
// usage or transport problem; assertion failures are reported in Result.OK.
//
// Requests the request declares with `# @forceRef` run first every time;
// those declared with `# @ref` run first only when a variable is missing,
// and once per Runner. Their results ride in Result.Deps. A dependency
// that fails stops the request: the result is not OK and names it.
func (r *Runner) Run(ctx context.Context, req *httpfile.Request) (*Result, error) {
	res, err := r.run(ctx, req, nil, map[*httpfile.Request]bool{})
	r.unchecked(res)
	if err == nil && r.Opts.Output != "" && res != nil && res.raw != nil {
		// --output names a path from the working directory, not the file.
		if serr := r.saveBody(req, r.Opts.Output, true, true, &res.Request, res); serr != nil {
			res.Errors = append(res.Errors, serr.Error())
			res.OK = false
		}
	}
	if err == nil && res != nil {
		// Recorded once the result is final, --output included, so the
		// history holds what `apic run --json` prints.
		r.record(req, res)
	}
	return res, err
}

// saveBody writes the response body of result to path: a `>> file` path
// relative to the request's file and confined to the project, or an
// --output path relative to the working directory. The file is created
// 0600 when a secret went into the request (its response may carry one
// back), else 0644; without overwrite an existing file is refused.
func (r *Runner) saveBody(req *httpfile.Request, path string, overwrite, fromCwd bool, resolved *Resolved, result *Result) error {
	var target string
	if fromCwd {
		abs, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("save to %s: %w", path, err)
		}
		target = abs
	} else {
		real, err := r.filePath(req, path, ">> file")
		if err != nil {
			return err
		}
		if what := project.ProtectedSaveTarget(r.Project.Root, real); what != "" {
			return usagef(CodeBodyFile, "%s:%d: >> file %q is %s; a response cannot be saved over it", req.File.Path, req.Line, path, what)
		}
		target = real
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // directories the user asked for, under the project
		return fmt.Errorf("save to %s: %w", path, err)
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if overwrite {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	mode := os.FileMode(0o644)
	if resolved.secret {
		mode = 0o600
	}
	f, err := os.OpenFile(target, flags, mode) //nolint:gosec // the path the request named, confined to the project
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("save to %s: the file exists; use >>! to overwrite it", path)
		}
		return fmt.Errorf("save to %s: %w", path, err)
	}
	_, werr := f.Write(result.raw.Body)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("save to %s: %w", path, werr)
	}
	if resolved.secret {
		// An overwritten file keeps the mode it had; a response to a
		// request that carried a secret is tightened whatever it was.
		_ = os.Chmod(target, mode)
	}
	// Reported relative to the project when inside it; the root may be
	// reached through a symlink while target is the real path.
	result.SavedTo = target
	for _, root := range []string{r.Project.Root, project.RealPrefix(r.Project.Root)} {
		if rel, ok := project.Within(root, target); ok {
			result.SavedTo = filepath.ToSlash(rel)
			break
		}
	}
	return nil
}

// refTarget resolves the target of a `# @ref` to exactly one request.
func (r *Runner) refTarget(req *httpfile.Request, ref httpfile.Ref) (*httpfile.Request, error) {
	key := "@ref"
	if ref.Force {
		key = "@forceRef"
	}
	targets, err := r.Project.Resolve(ref.ID)
	if err != nil {
		return nil, usagef(CodeRef, "%s:%d: %s %s: %v", req.File.Path, ref.Line, key, ref.ID, err)
	}
	if len(targets) != 1 {
		return nil, usagef(CodeRef, "%s:%d: %s %s names %d requests; refer to one request by name or file#name", req.File.Path, ref.Line, key, ref.ID, len(targets))
	}
	return targets[0], nil
}

// run is Run with the chain of requests whose refs led here, for cycle
// detection and the error that names the cycle, and the `# @ref` targets
// this invocation has already run, so a dependency reached twice runs
// once. Both are per invocation: the next Run starts afresh.
func (r *Runner) run(ctx context.Context, req *httpfile.Request, chain []*httpfile.Request, ran map[*httpfile.Request]bool) (*Result, error) {
	d := &depRun{r: r, ctx: ctx, req: req, chain: chain, ran: ran}
	resolved, res, err := d.resolve()
	if res != nil || err != nil {
		return res, err
	}
	top := len(chain) == 0
	result := &Result{Request: *resolved, OK: true, Redact: r.Opts.Redact, Deps: d.deps, req: req}
	asserts, captures := req.Asserts, req.Captures
	if top {
		// The ad hoc checks apply to the request that was asked for, not
		// to what it pulled in.
		asserts = append(append([]httpfile.Assert(nil), asserts...), r.Opts.Asserts...)
		captures = append(append([]httpfile.Capture(nil), captures...), r.Opts.Captures...)
	}
	preparedAsserts, err := r.prepareAsserts(req, asserts)
	if err != nil {
		return nil, err
	}
	timeout, policy, err := r.pacing(ctx, req)
	if err != nil {
		return nil, err
	}
	// Each schema is read and resolved once for all the attempts.
	schemas := assert.Options{Schema: assert.Schemas(func(path string) ([]byte, error) { return r.readBodyFile(req, path, "schema") })}
	err = r.retry(ctx, req, policy, result, func() (*Result, error) {
		return r.attempt(ctx, req, resolved, preparedAsserts, captures, schemas, timeout)
	})
	if err != nil {
		return nil, err
	}
	r.keep(req, resolved, result, top)
	return result, nil
}

// depRun pulls in the requests one request's `# @ref`s name: the forced
// ones always, the rest only when the request is missing a variable.
type depRun struct {
	r     *Runner
	ctx   context.Context
	req   *httpfile.Request
	chain []*httpfile.Request
	ran   map[*httpfile.Request]bool
	deps  []*Result
}

// resolve runs the dependencies the request needs and resolves it. A
// non-nil result is the request's own, failed because a dependency did.
func (d *depRun) resolve() (*Resolved, *Result, error) {
	refs := d.req.Refs()
	for _, ref := range refs {
		if !ref.Force {
			continue
		}
		if res, err := d.run(ref); res != nil || err != nil {
			return nil, res, err
		}
	}
	resolved, err := d.r.Resolve(d.req)
	if err != nil {
		return nil, nil, err
	}
	if len(resolved.missing) > 0 {
		pulled, res, err := d.pull(refs)
		if res != nil || err != nil {
			return nil, res, err
		}
		if pulled {
			if resolved, err = d.r.Resolve(d.req); err != nil {
				return nil, nil, err
			}
		}
	}
	if len(resolved.missing) > 0 {
		return nil, nil, d.r.MissingError(d.req, resolved.missing)
	}
	return resolved, nil, nil
}

// pull runs the plain `# @ref`s this invocation has not run yet.
func (d *depRun) pull(refs []httpfile.Ref) (bool, *Result, error) {
	pulled := false
	for _, ref := range refs {
		if ref.Force {
			continue
		}
		if target, err := d.r.refTarget(d.req, ref); err == nil && d.ran[target] {
			continue
		}
		if res, err := d.run(ref); res != nil || err != nil {
			return false, res, err
		}
		pulled = true
	}
	return pulled, nil, nil
}

// run runs one dependency. A non-nil result means it failed and the
// request will not go out.
func (d *depRun) run(ref httpfile.Ref) (*Result, error) {
	target, err := d.r.refTarget(d.req, ref)
	if err != nil {
		return d.failed(err.Error(), err), err
	}
	next := make([]*httpfile.Request, len(d.chain)+1)
	copy(next, d.chain)
	next[len(d.chain)] = d.req
	for _, c := range next {
		if c == target {
			return nil, d.r.cycleError(d.req, ref, next, target)
		}
	}
	d.ran[target] = true
	dep, err := d.r.run(d.ctx, target, next, d.ran)
	if dep != nil {
		d.deps = append(d.deps, dep)
	}
	if err != nil {
		return d.failed(fmt.Sprintf("%s %s: %v", refKey(ref), ref.ID, err), err), err
	}
	if !dep.OK {
		return d.failed(fmt.Sprintf("%s %s failed", refKey(ref), ref.ID), nil), nil
	}
	return nil, nil
}

// failed builds the result of a request that never went out because a
// dependency failed, keeping what the dependency produced.
// err is the error behind msg, if any; a dependency that failed its
// assertions is not an error and has none.
func (d *depRun) failed(msg string, err error) *Result {
	req := d.req
	res := &Result{Request: Resolved{Name: req.Name, File: req.File.Path, Line: req.Line, Method: req.Method, URL: req.URL},
		Errors: []string{msg}, Deps: d.deps, Redact: d.r.Opts.Redact, req: req}
	if err != nil {
		res.Error = Info(err)
		res.Error.Message = msg
	}
	return res
}

// prepareAsserts parses each assertion and renders its expected value
// once, before the first attempt.
func (r *Runner) prepareAsserts(req *httpfile.Request, asserts []httpfile.Assert) ([]preparedAssert, error) {
	prepared := make([]preparedAssert, 0, len(asserts))
	for _, a := range asserts {
		expr, err := assert.Parse(a.Expr)
		if err != nil {
			return nil, usagef(CodeDirective, "%s:%d: %v", req.File.Path, a.Line, err)
		}
		expected := expr.Value
		if !expr.Unary() {
			expected, err = template.Render(expr.Value, func(e string) (string, bool, error) { return r.resolveExpr(req, e) })
			if err != nil {
				var me *template.MissingError
				if errors.As(err, &me) {
					return nil, r.MissingError(req, dedupe(me.Exprs))
				}
				return nil, usagef(CodeDirective, "%s:%d: assert %q: %v", req.File.Path, a.Line, a.Expr, err)
			}
		}
		prepared = append(prepared, preparedAssert{expr: expr, expected: expected, raw: a.Expr})
	}
	return prepared, nil
}

// pacing reads the request's @timeout and @retry, and waits out its
// @sleep.
func (r *Runner) pacing(ctx context.Context, req *httpfile.Request) (time.Duration, retryPolicy, error) {
	timeout := r.Opts.Timeout
	if t, ok := req.Directive("timeout"); ok {
		d, err := time.ParseDuration(t)
		if err != nil {
			return 0, retryPolicy{}, usagef(CodeDirective, "%s:%d: bad @timeout %q", req.File.Path, req.Line, t)
		}
		timeout = d
	}
	policy, err := r.retryPolicy(req)
	if err != nil {
		return 0, retryPolicy{}, err
	}
	pause, err := req.Sleep()
	if err != nil {
		return 0, retryPolicy{}, usagef(CodeDirective, "%s:%d: @sleep: %v", req.File.Path, req.Line, err)
	}
	if pause > 0 {
		if err := r.sleep(ctx, pause); err != nil {
			return 0, retryPolicy{}, &TransportError{Err: err}
		}
	}
	return timeout, policy, nil
}

// retry makes attempts until one passes or the policy runs out, and folds
// the attempt that counts into result.
func (r *Runner) retry(ctx context.Context, req *httpfile.Request, policy retryPolicy, result *Result, attempt func() (*Result, error)) error {
	for n := 1; ; n++ {
		res, err := attempt()
		if err != nil {
			var ue *UsageError
			if errors.As(err, &ue) || n >= policy.n {
				return err
			}
			r.report(Progress{Req: req, Attempt: n, Max: policy.n, Failure: err.Error()})
		} else {
			if policy.n > 1 {
				res.Attempts = n
			}
			if res.OK || n >= policy.n {
				result.Response, result.raw = res.Response, res.raw
				result.Captures, result.Asserts, result.Attempts = res.Captures, res.Asserts, res.Attempts
				result.authNote, result.unmatched = res.authNote, res.unmatched
				result.Errors = append(result.Errors, res.Errors...)
				result.OK = result.OK && res.OK
				return nil
			}
			r.report(Progress{Req: req, Attempt: n, Max: policy.n, Failure: res.Problem()})
		}
		if err := r.sleep(ctx, policy.interval); err != nil {
			return &TransportError{Err: err}
		}
	}
}

// keep stores what the attempt that counts produced: its body, its
// captures (for this run and later ones), the cookie jar and, for a
// dependency, its history. top is the request Run was called for.
func (r *Runner) keep(req *httpfile.Request, resolved *Resolved, result *Result, top bool) {
	// --output replaces the request's own `>>` line for the request it was
	// given (the top of the chain), as `>>!` would.
	replaced := r.Opts.Output != "" && top
	if req.SaveTo != nil && result.raw != nil && !replaced {
		if err := r.saveBody(req, req.SaveTo.Path, req.SaveTo.Overwrite, false, resolved, result); err != nil {
			result.fail(err.Error())
		}
	}
	for k, v := range result.Captures {
		r.captured[k] = v
	}
	if req.Name != "" {
		r.results[req.Name] = result
	}
	if _, off := req.Directive("no-session"); len(result.Captures) > 0 && r.Session != nil && !off {
		r.Session.Set(r.Opts.Env, result.Captures)
		if err := r.Session.Save(); err != nil {
			result.fail("session: " + err.Error())
		}
	}
	if r.Jar != nil {
		if err := r.Jar.Save(); err != nil {
			result.fail("cookies: " + err.Error())
		}
	}
	if !top {
		// A dependency is final here; the request Run was called for is
		// recorded by Run.
		r.record(req, result)
	}
}

// record adds a named request's response to its history, in the form
// `apic run --json` prints: sensitive headers masked, and every value
// under --redact. The requests it ran first have histories of their own.
// History is a convenience: a write that fails (a read-only checkout, a
// full disk) is a warning on the result, never a failed request.
func (r *Runner) record(req *httpfile.Request, result *Result) {
	if result.Response == nil {
		return
	}
	switch {
	case req.Name == "":
		result.Unrecorded = "the request has no # @name, and the history keeps named requests only"
		return
	case r.History == nil && r.Opts.NoHistory:
		result.Unrecorded = "a data run keeps no history"
		return
	case r.History == nil && r.Opts.NoSession:
		result.Unrecorded = "--no-session keeps no history"
		return
	case r.History == nil:
		result.Unrecorded = "set history: N in apic.yaml before the run for apic select to read it"
		return
	}
	entry := *result
	entry.Deps, entry.Iteration, entry.Warnings = nil, nil, nil
	data, err := json.Marshal(entry)
	if err == nil {
		err = r.History.Record(r.Opts.Env, HistoryKey(r.Project, req), r.clock(), data)
	}
	if err != nil {
		result.Warnings = append(result.Warnings, "history: "+err.Error())
		result.Unrecorded = "the history could not be written"
		return
	}
	result.Recorded, result.RecordKey = true, HistoryKey(r.Project, req)
}

// HistoryKey is what a request's history is kept under: its name, or
// file#name when the name is used in more than one file, so two requests
// that share a name never share a history.
func HistoryKey(p *project.Project, req *httpfile.Request) string {
	if _, err := p.Lookup(req.Name); err != nil {
		return req.File.Path + "#" + req.Name
	}
	return req.Name
}

// attempt sends a resolved request once and evaluates its captures and
// assertions into a fresh Result, without committing anything to the
// runner or the session. It has its own timeout, so a retry loop gives
// every attempt the full time.
func (r *Runner) attempt(ctx context.Context, req *httpfile.Request, resolved *Resolved, asserts []preparedAssert, captures []httpfile.Capture, schemas assert.Options, timeout time.Duration) (*Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var trace traceTimes
	ctx = httptrace.WithClientTrace(ctx, trace.trace())

	httpReq, err := r.buildRequest(ctx, req, resolved)
	if err != nil {
		return nil, err
	}
	want, err := wantFor(req)
	if err != nil {
		return nil, usagef(CodeDirective, "%s:%d: %v", req.File.Path, req.Line, err)
	}
	if want == protoHTTP2 && httpReq.URL.Scheme != "https" {
		return nil, usagef(CodeDirective, "%s:%d: HTTP/2 needs an https:// URL; apic does not send cleartext HTTP/2 (h2c). Write HTTP/1.1 or leave the version out", req.File.Path, req.Line)
	}
	if r.Opts.CheckHost != nil {
		if err := r.Opts.CheckHost(httpReq.URL); err != nil {
			return nil, err
		}
	}
	client, err := r.client(req, httpReq.URL.Host, want)
	if err != nil {
		return nil, err
	}
	if _, off := req.Directive("no-redirect"); !off {
		client.CheckRedirect = crossHostRedirectPolicy(credentialHeaders(resolved, httpReq), resolved.secret || resolved.AuthSpec != nil)
	}
	var digest *auth.DigestTransport
	if s := resolved.AuthSpec; s != nil && s.Type == "digest" {
		digest = &auth.DigestTransport{Base: client.Transport, User: s.Args[0], Pass: s.Args[1], State: r.digest, Host: httpReq.URL.Scheme + "://" + httpReq.URL.Host}
		client.Transport = digest
	}
	if info := r.proxyInfo(httpReq.URL); info != nil && info.Error != "" {
		return nil, usagef(CodeProxy, "%s:%d: %s", req.File.Path, req.Line, info.Error)
	}
	start := time.Now()
	trace.mu.Lock()
	trace.start = start
	trace.mu.Unlock()
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return nil, r.sendError(err, want)
	}
	defer func() { _ = httpResp.Body.Close() }()
	if want == protoHTTP2 && httpResp.ProtoMajor != 2 {
		return nil, &TransportError{Code: CodeProtocol, Err: fmt.Errorf("the request line asks for HTTP/2, but %s answered with %s", httpReq.URL.Host, httpResp.Proto)}
	}
	// Bounded: an unbounded ReadAll lets one hostile or oversized response take
	// the process down, and the body is held more than once while it is parsed
	// and rendered.
	data, err := readBody(httpResp.Body, r.maxBodyBytes())
	if err != nil {
		te := r.transportError(err)
		if errors.Is(err, errBodyTooLarge) {
			te.Code = CodeProtocol
		}
		return nil, te
	}
	dur := time.Since(start)

	raw := &selector.Response{Status: httpResp.StatusCode, StatusText: statusText(httpResp.Status), Headers: httpResp.Header, Body: data, Duration: dur}
	if httpResp.TLS != nil && len(httpResp.TLS.PeerCertificates) > 0 {
		raw.Cert = httpResp.TLS.PeerCertificates[0]
	}
	result := &Result{OK: true, Redact: r.Opts.Redact, raw: raw, req: req}
	if digest != nil {
		result.authNote = digestNote(digest)
	}
	view, encoding := jsonOrString(data)
	result.Response = &Response{Status: raw.Status, StatusText: raw.StatusText, Headers: flatHeaders(httpResp.Header), Body: view, BodyEncoding: encoding, DurationMs: dur.Milliseconds(), Size: len(data), Proto: httpResp.Proto, Timings: trace.timings(dur)}
	result.evaluate(captures, asserts, schemas)
	r.conform(result, req, httpResp, data)
	return result, nil
}

// buildRequest builds the outgoing request from the resolved one, with
// its headers and its auth applied.
func (r *Runner) buildRequest(ctx context.Context, req *httpfile.Request, resolved *Resolved) (*http.Request, error) {
	var body io.Reader
	if b := resolved.BodyBytes(); len(b) > 0 {
		body = bytes.NewReader(b)
	}
	httpReq, err := http.NewRequestWithContext(ctx, resolved.Method, resolved.URL, body)
	if err != nil {
		return nil, usagef(CodeBuild, "%s:%d: %v", req.File.Path, req.Line, err)
	}
	httpReq.Header.Set("User-Agent", "apic/"+Version)
	for _, h := range resolved.Headers {
		if strings.EqualFold(h.Name, "Host") {
			httpReq.Host = h.Value
			continue
		}
		httpReq.Header.Add(h.Name, h.Value)
	}
	if resolved.AuthSpec == nil {
		return httpReq, nil
	}
	env, err := r.authEnv()
	if err != nil {
		return nil, err
	}
	if err := auth.Apply(ctx, resolved.AuthSpec, httpReq, resolved.BodyBytes(), env); err != nil {
		return nil, usagef(CodeAuth, "%s:%d: auth: %v", req.File.Path, req.Line, err)
	}
	return httpReq, nil
}

// sendError is the error for a request that got no response.
func (r *Runner) sendError(err error, want protoWant) *TransportError {
	te := r.transportError(err)
	if want == protoHTTP2 && te.ErrorCode() == CodeTransport {
		// Refused ALPN reads as a plain failure; say what it was.
		te.Code = CodeProtocol
	}
	if want == protoHTTP2 {
		te.Err = fmt.Errorf("%w (the request line asks for HTTP/2; the server may not offer it)", te.Err)
	}
	return te
}

// digestNote says how digest auth went for the result.
func digestNote(digest *auth.DigestTransport) string {
	switch {
	case digest.Challenged:
		return fmt.Sprintf("digest: 401 challenge answered (%d requests)", digest.Rounds)
	case digest.Answered:
		return "digest: answered from an earlier challenge"
	default:
		return "digest: the server sent no challenge"
	}
}

// evaluate runs the captures and the assertions against the response.
func (r *Result) evaluate(captures []httpfile.Capture, asserts []preparedAssert, schemas assert.Options) {
	raw := r.raw
	for _, c := range captures {
		v, ok, err := selector.Select(raw, c.Selector)
		if err != nil {
			r.Errors = append(r.Errors, fmt.Sprintf("capture %s: %v", c.Name, err))
			r.OK = false
			continue
		}
		if !ok {
			r.Errors = append(r.Errors, fmt.Sprintf("capture %s: nothing at %s", c.Name, c.Selector))
			r.OK = false
			continue
		}
		if r.Captures == nil {
			r.Captures = map[string]string{}
		}
		r.Captures[c.Name] = v
	}
	for _, a := range asserts {
		ar := assert.EvalWith(a.expr, a.expected, raw, schemas)
		if !ar.Pass {
			r.OK = false
		}
		r.Asserts = append(r.Asserts, ar)
	}
}

type preparedAssert struct {
	expr     assert.Expr
	expected string
	raw      string
}

// Problem is the one-line reason a result is not OK: the first failed
// assertion with what it got, else the first error, else "".
func (r *Result) Problem() string {
	for _, a := range r.DisplayAsserts() {
		if a.Error != "" {
			return a.Expr + ": " + a.Error
		}
		if !a.Pass {
			return fmt.Sprintf("%s: got %q", a.Expr, truncate(a.Actual, 40))
		}
	}
	if len(r.Errors) > 0 {
		return r.Errors[0]
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// transportError wraps a network failure. Go's URL errors quote the full
// URL, query values included, so under Redact the URL is masked the way
// the rest of the output masks it.
func (r *Runner) transportError(err error) *TransportError {
	var ue *url.Error
	if r.Opts.Redact && errors.As(err, &ue) {
		return &TransportError{Err: fmt.Errorf("%s %s: %w", ue.Op, Masked, ue.Err)}
	}
	return &TransportError{Err: err}
}

func (r *Runner) report(p Progress) {
	if r.Progress != nil {
		r.Progress(p)
	}
}

// Pause waits for d unless ctx ends first, as the pause between the
// requests of a flow does: for a caller that runs several flows.
func Pause(ctx context.Context, d time.Duration) error {
	if err := sleepCtx(ctx, d); err != nil {
		return &TransportError{Err: err}
	}
	return nil
}

// sleepCtx waits for d unless ctx ends first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retryPolicy is how many times a request may be sent and the wait
// between attempts.
type retryPolicy struct {
	n        int
	interval time.Duration
}

// retryPolicy picks the policy for a request: `# @retry` on the request,
// else Options.Retry (--retry), else retry in apic.yaml, else one attempt;
// Options.NoRetry makes it one attempt regardless.
func (r *Runner) retryPolicy(req *httpfile.Request) (retryPolicy, error) {
	one := retryPolicy{n: 1}
	if r.Opts.NoRetry {
		return one, nil
	}
	if v, ok := req.Directive("retry"); ok {
		n, d, err := httpfile.ParseRetry(v)
		if err != nil {
			return one, usagef(CodeDirective, "%s:%d: bad @retry %q: %v", req.File.Path, req.Line, v, err)
		}
		return retryPolicy{n, d}, nil
	}
	if r.Opts.Retry != "" {
		n, d, err := httpfile.ParseRetry(r.Opts.Retry)
		if err != nil {
			return one, usagef(CodeFlag, "--retry %q: %v", r.Opts.Retry, err)
		}
		return retryPolicy{n, d}, nil
	}
	if v := r.Project.Config.Retry; v != "" {
		n, d, err := httpfile.ParseRetry(v)
		if err != nil {
			return one, usagef(CodeProject, "apic.yaml: bad retry %q: %v", v, err)
		}
		return retryPolicy{n, d}, nil
	}
	return one, nil
}

// Target resolves a command-line target as Project.Resolve does. A target
// that names one request (get-user, users.http#get-user, users.http#3)
// is remembered, so RunAll sends it even when it is # @disabled: that
// directive only keeps a request out of a file's flow.
func (r *Runner) Target(target string) ([]*httpfile.Request, error) {
	reqs, err := r.Project.Resolve(target)
	if err != nil {
		return nil, err
	}
	if r.Project.File(target) == nil {
		if r.named == nil {
			r.named = map[*httpfile.Request]bool{}
		}
		for _, req := range reqs {
			r.named[req] = true
		}
	}
	return reqs, nil
}

// RunAll runs requests in order as a flow, stopping at the first failure
// unless KeepGoing is set. Results for requests that ran are always
// returned. A `# @disabled` request is skipped, with a result that says
// so, unless Target resolved it by name.
func (r *Runner) RunAll(ctx context.Context, reqs []*httpfile.Request) ([]*Result, error) {
	var out []*Result
	var firstErr error
	for _, req := range reqs {
		if req.Disabled() && !r.named[req] {
			res := &Result{Request: Resolved{Name: req.Name, File: req.File.Path, Line: req.Line, Method: req.Method, URL: req.URL},
				OK: true, Skipped: "disabled", Redact: r.Opts.Redact, req: req}
			out = append(out, res)
			if r.OnResult != nil {
				r.OnResult(res, nil)
			}
			continue
		}
		if r.paced {
			if err := r.sleep(ctx, r.Opts.Delay); err != nil {
				return out, &TransportError{Err: err}
			}
		}
		r.paced = true
		res, err := r.Run(ctx, req)
		if err != nil && res == nil {
			res = &Result{Request: Resolved{Name: req.Name, File: req.File.Path, Line: req.Line, Method: req.Method, URL: req.URL}, Errors: []string{err.Error()}, Error: Info(err), Redact: r.Opts.Redact, req: req}
			// A request that resolved and then could not be sent reports
			// the URL it tried, not its template: that is what to check.
			var te *TransportError
			if errors.As(err, &te) {
				if resolved, rerr := r.Resolve(req); rerr == nil && len(resolved.missing) == 0 {
					res.Request = *resolved
				}
			}
		}
		out = append(out, res)
		if r.OnResult != nil {
			r.OnResult(res, err)
		}
		if err != nil {
			// --keep-going means past a failure, not past Ctrl-C: once the
			// context is cancelled every remaining request would fail the
			// same way, so stop here with what completed.
			if !r.Opts.KeepGoing || ctx.Err() != nil {
				return out, err
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !res.OK && !r.Opts.KeepGoing {
			return out, nil
		}
	}
	return out, firstErr
}

// Description is what `apic describe` shows.
type Description struct {
	Name        string            `json:"name,omitempty"`
	ID          string            `json:"id"`
	File        string            `json:"file"`
	Line        int               `json:"line"`
	Description string            `json:"description,omitempty"`
	Method      string            `json:"method"`
	URLTemplate string            `json:"url_template"`
	URL         string            `json:"url"` // resolved as far as possible
	Headers     map[string]string `json:"headers"`
	Body        string            `json:"body,omitempty"`
	BodyFile    string            `json:"body_file,omitempty"`
	SaveTo      string            `json:"save_to,omitempty"` // `>> file` after the body, relative to the .http file
	Variables   []VarInfo         `json:"variables"`
	Captures    []string          `json:"captures,omitempty"`
	Asserts     []string          `json:"asserts,omitempty"`
	Steps       []string          `json:"steps,omitempty"`        // # @step phrases
	Refs        []string          `json:"refs,omitempty"`         // # @ref and # @forceRef targets
	Sleep       string            `json:"sleep,omitempty"`        // # @sleep: the wait before sending
	Disabled    bool              `json:"disabled,omitempty"`     // # @disabled: skipped by flows
	HTTPVersion string            `json:"http_version,omitempty"` // HTTP/1.1 or HTTP/2 from the request line
	Auth        string            `json:"auth,omitempty"`         // auth spec template
	AuthSource  string            `json:"auth_source,omitempty"`  // "request" or "apic.yaml"
	TLS         *TLSInfo          `json:"tls,omitempty"`          // non-default TLS setup for the request's host
	Proxy       *ProxyInfo        `json:"proxy,omitempty"`        // the proxy in effect, when one is configured
	Ready       bool              `json:"ready"`                  // every variable resolves, or a # @ref supplies it
}

// Describe reports a request's variables and where each comes from.
func (r *Runner) Describe(req *httpfile.Request) *Description {
	d := &Description{Name: req.Name, ID: req.ID(), File: req.File.Path, Line: req.Line, Description: req.Description,
		Method: req.Method, URLTemplate: req.URL, Headers: headerMap(req.Headers), Body: req.Body, BodyFile: req.BodyFile, Ready: true,
		Disabled: req.Disabled()}
	d.HTTPVersion, _ = req.Protocol()
	if v, ok := req.Directive("sleep"); ok {
		d.Sleep = strings.TrimSpace(v)
	}
	if req.SaveTo != nil {
		d.SaveTo = req.SaveTo.Path
		if req.SaveTo.Overwrite {
			d.SaveTo += " (overwrite)"
		}
	}
	if req.IsGraphQL() {
		describeGraphQL(d, req)
	}
	texts := []string{req.URL}
	for _, h := range req.Headers {
		texts = append(texts, h.Value)
	}
	texts = append(texts, req.Body)
	for _, a := range req.Asserts {
		d.Asserts = append(d.Asserts, a.Expr)
		texts = append(texts, a.Expr)
	}
	for _, c := range req.Captures {
		d.Captures = append(d.Captures, c.Name+" = "+c.Selector)
	}
	d.Steps = req.Steps()
	refRuns := map[string]bool{}
	for _, ref := range req.Refs() {
		d.Refs = append(d.Refs, ref.ID)
		if targets, err := r.Project.Resolve(ref.ID); err == nil && len(targets) == 1 {
			refRuns[targets[0].ID()] = true
		}
	}
	if raw, src := r.AuthSource(req); raw != "" {
		d.Auth, d.AuthSource = raw, src
		if spec, err := auth.Parse(raw); err == nil {
			texts = append(texts, spec.Texts()...)
		}
	}
	seen := map[string]bool{}
	for _, t := range texts {
		for _, e := range template.Exprs(t) {
			if seen[e] {
				continue
			}
			seen[e] = true
			info, ready := r.describeVar(req, e, refRuns)
			d.Ready = d.Ready && ready
			d.Variables = append(d.Variables, info)
		}
	}
	sort.SliceStable(d.Variables, func(i, j int) bool { return d.Variables[i].Missing && !d.Variables[j].Missing })
	d.URL = req.URL
	// Only the host decides the TLS settings, so render the URL alone (as
	// far as it resolves) rather than the whole request.
	rendered, _ := template.Render(strings.TrimSpace(req.URL), func(e string) (string, bool, error) { return r.resolveExpr(req, e) })
	d.TLS = r.tlsInfoForURL(rendered)
	d.Proxy = r.ProxyInfo(rendered)
	return d
}

// describeGraphQL shows what goes on the wire for a GraphQL request: a
// POST with the JSON envelope, the placeholders still to be filled in.
func describeGraphQL(d *Description, req *httpfile.Request) {
	d.Method = "POST"
	for k := range d.Headers {
		if strings.EqualFold(k, httpfile.GraphQLHeader) {
			delete(d.Headers, k)
		}
	}
	if _, has := req.Header("Content-Type"); !has {
		d.Headers["Content-Type"] = "application/json"
	}
	if req.BodyFile != "" {
		return
	}
	if q, v, err := req.GraphQL(); err == nil {
		quoted, _ := json.Marshal(q)
		d.Body = `{"query": ` + string(quoted)
		if v != "" {
			d.Body += `, "variables": ` + v
		}
		d.Body += "}"
	}
}

// describeVar says where one placeholder's value comes from, and whether
// the request is ready as far as it goes. refRuns holds the ids of the
// requests a `# @ref` runs first.
func (r *Runner) describeVar(req *httpfile.Request, e string, refRuns map[string]bool) (VarInfo, bool) {
	if strings.HasPrefix(e, "$auth.") {
		// Say which configuration runs; fetching a token is for
		// sending, not describing.
		info := r.describeAuth(e)
		return info, !info.Missing
	}
	if strings.HasPrefix(e, "$") || strings.Contains(e, ".response.") {
		return r.describeBuiltin(req, e, refRuns)
	}
	info, ok, err := r.lookup(req, e, &expansion{})
	if err != nil {
		info.Source = info.Source + ": " + err.Error()
		info.Missing = true
	}
	if info.Missing && err == nil && refRuns[info.CapturedBy] {
		// A `# @ref` supplies it before the request goes out, so
		// it does not make the request unready.
		info.RefRuns = true
		return info, true
	}
	return info, ok && err == nil
}

// describeBuiltin describes a built-in ($uuid, $env, …) or a response
// reference.
func (r *Runner) describeBuiltin(req *httpfile.Request, e string, refRuns map[string]bool) (VarInfo, bool) {
	v, ok, secret, err := r.resolveExprMeta(req, e, &expansion{})
	info := VarInfo{Name: e, Source: "built-in", Value: v, Secret: secret, Missing: !ok || err != nil}
	if name, _, isRef := strings.Cut(e, ".response."); isRef {
		info.Source = "response reference (flow only)"
		if !ok && err == nil && refRuns[name] {
			// `# @ref` runs the request first, as for a
			// captured variable.
			info.RefRuns, info.CapturedBy = true, name
		}
	}
	if err != nil {
		info.Source += ": " + err.Error()
	}
	return info, (ok && err == nil) || info.RefRuns
}

// tlsInfoForURL reports the non-default TLS setup for a request URL's host.
func (r *Runner) tlsInfoForURL(rawURL string) *TLSInfo {
	u, err := url.Parse(rawURL)
	if err != nil {
		return r.tlsFor("").info()
	}
	return r.tlsFor(u.Host).info()
}

// EnvVar lists the effective variables for the current environment, for `apic env`.
func (r *Runner) EnvVars() []VarInfo {
	names := map[string]bool{}
	for k := range r.Envs.PublicVars(r.Opts.Env) {
		names[k] = true
	}
	for k := range r.Envs.PrivateVars(r.Opts.Env) {
		names[k] = true
	}
	for k := range r.Envs.DotEnv {
		names[k] = true
	}
	if r.Session != nil {
		for k := range r.Session.Vars(r.Opts.Env) {
			if !strings.HasPrefix(k, "$") {
				names[k] = true
			}
		}
	}
	for k := range r.Opts.Vars {
		names[k] = true
	}
	var out []VarInfo
	for n := range names {
		info, _, _ := r.lookup(nil, n, &expansion{})
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// client builds the HTTP client for one request to host.
func (r *Runner) client(req *httpfile.Request, host string, want protoWant) (*http.Client, error) {
	tr, err := r.transport(host, want)
	if err != nil {
		return nil, err
	}
	c := &http.Client{Transport: tr}
	if _, off := req.Directive("no-cookies"); r.Jar != nil && !off {
		c.Jar = r.Jar.HTTP(r.Opts.Env)
	}
	if _, noRedirect := req.Directive("no-redirect"); noRedirect {
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c, nil
	}
	c.CheckRedirect = stripSensitiveOnCrossHostRedirect
	return c, nil
}

// stripSensitiveOnCrossHostRedirect drops apic's own credential headers when a
// redirect leaves the host that was originally addressed.
//
// net/http already does this for Authorization, Cookie and
// Proxy-Authorization, but its list is fixed and ours is not: the SigV4 signer
// sets X-Amz-Security-Token, "# @auth exec header=..." sets whatever the
// project asks for, and a file can write X-Api-Key: {{secret}} by hand. Those
// would otherwise follow a redirect to any host that answers.
func stripSensitiveOnCrossHostRedirect(req *http.Request, via []*http.Request) error {
	return crossHostRedirectPolicy(nil, false)(req, via)
}

// reCredentialHeader is a header name that reads as carrying a credential
// whatever put it there.
var reCredentialHeader = regexp.MustCompile(`(?i)token|secret|passw|credential|session|api-?key|auth`)

// credentialHeaders names the headers of a built request that must not
// follow it to another host: those whose value came from a secret source,
// and those the request file did not write, which is what `# @auth` adds.
func credentialHeaders(resolved *Resolved, built *http.Request) map[string]bool {
	written := map[string]bool{}
	for _, h := range resolved.Headers {
		written[http.CanonicalHeaderKey(h.Name)] = true
	}
	out := map[string]bool{}
	for name := range resolved.SecretHeaders {
		out[http.CanonicalHeaderKey(name)] = true
	}
	for name := range built.Header {
		if !written[name] && name != "Content-Type" && name != "Content-Length" && name != "User-Agent" && name != "Accept" {
			out[name] = true
		}
	}
	return out
}

// crossHostRedirectPolicy follows redirects, and when one leaves the host
// that was addressed it drops what should not travel: the well-known
// credential headers, the ones named in drop, any header whose name reads
// as a credential, and the Referer (the first URL may carry an API key in
// its query). With secret set, a redirect that would send the request's
// body to the new host (307 or 308) is not followed: the 3xx is the
// response, as with `# @no-redirect`.
func crossHostRedirectPolicy(drop map[string]bool, secret bool) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if len(via) == 0 || strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return nil
		}
		if secret && req.GetBody != nil && req.ContentLength != 0 {
			return http.ErrUseLastResponse
		}
		for name := range req.Header {
			if sensitiveHeaders[strings.ToLower(name)] || drop[name] || reCredentialHeader.MatchString(name) {
				req.Header.Del(name)
			}
		}
		req.Header.Del("Referer")
		return nil
	}
}

func cloneDefaultTransport() *http.Transport {
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		return tr.Clone()
	}
	return &http.Transport{Proxy: http.ProxyFromEnvironment}
}

func statusText(s string) string {
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[i+1:]
	}
	return s
}

func flatHeaders(h http.Header) map[string]string {
	m := map[string]string{}
	for k, v := range h {
		m[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return m
}

// jsonOrString is the JSON view of a response body: the JSON itself when
// it is JSON, the text when it is text, and base64 (with the encoding
// named) when it is neither, so a binary body survives `--json` intact.
func jsonOrString(data []byte) (any, string) {
	t := bytes.TrimSpace(data)
	if len(t) > 0 && json.Valid(t) {
		return json.RawMessage(t), ""
	}
	if !utf8.Valid(data) {
		return base64.StdEncoding.EncodeToString(data), Base64
	}
	return string(data), ""
}

// readBodyFile reads a `< file` the request refers to (the whole body, or
// one part of a multipart body); what names it in errors.
func (r *Runner) readBodyFile(req *httpfile.Request, rel, what string) ([]byte, error) {
	path, err := r.filePath(req, rel, what)
	if err != nil {
		return nil, err
	}
	// path is resolved and confined to the project root by filePath.
	data, err := os.ReadFile(path) //nolint:gosec // confined to the project root
	if err != nil {
		return nil, usagef(CodeBodyFile, "%s:%d: %s: %v", req.File.Path, req.Line, what, err)
	}
	return data, nil
}

// multipartBody assembles a multipart/form-data body from its parts: text
// parts are rendered as templates, `< file` parts read the file (rendered
// too for `<@`). The result is binary-safe and uses the boundary the file
// declares, so the Content-Type header written in the file is right.
func (r *Runner) multipartBody(req *httpfile.Request, m *httpfile.Multipart, render func(string) (string, error)) ([]byte, []FormPart, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.SetBoundary(m.Boundary); err != nil {
		return nil, nil, usagef(CodeInvalidFile, "%s:%d: multipart boundary %q: %v", req.File.Path, req.Line, m.Boundary, err)
	}
	parts := make([]FormPart, 0, len(m.Parts))
	for _, p := range m.Parts {
		hdr := textproto.MIMEHeader{}
		fp := FormPart{Name: p.Name, Filename: p.Filename, ContentType: p.ContentType}
		for _, h := range p.Headers {
			v, err := render(h.Value)
			if err != nil {
				return nil, nil, usagef(CodeBuild, "%s:%d: part header %s: %v", req.File.Path, p.Line, h.Name, err)
			}
			hdr.Add(h.Name, v)
			switch {
			case strings.EqualFold(h.Name, "Content-Disposition"):
				if _, params, err := mime.ParseMediaType(v); err == nil {
					fp.Name, fp.Filename = params["name"], params["filename"]
				}
			case strings.EqualFold(h.Name, "Content-Type"):
				fp.ContentType = v
			}
		}
		var data []byte
		if p.File != "" {
			var err error
			if data, err = r.readBodyFile(req, p.File, "part file"); err != nil {
				return nil, nil, err
			}
			if p.FileTemplated {
				s, err := render(string(data))
				if err != nil {
					return nil, nil, usagef(CodeBodyFile, "%s:%d: part file %s: %v", req.File.Path, p.FileLine, p.File, err)
				}
				data = []byte(s)
			}
			fp.File = filepath.ToSlash(filepath.Join(filepath.Dir(req.File.Path), p.File))
		} else {
			s, err := render(p.Body)
			if err != nil {
				return nil, nil, usagef(CodeBuild, "%s:%d: part %s: %v", req.File.Path, p.Line, p.Name, err)
			}
			data, fp.Value = []byte(s), s
		}
		fp.Size = len(data)
		pw, err := w.CreatePart(hdr)
		if err != nil {
			return nil, nil, usagef(CodeBuild, "%s:%d: part %s: %v", req.File.Path, p.Line, p.Name, err)
		}
		if _, err := pw.Write(data); err != nil {
			return nil, nil, usagef(CodeBuild, "%s:%d: part %s: %v", req.File.Path, p.Line, p.Name, err)
		}
		parts = append(parts, fp)
	}
	if err := w.Close(); err != nil {
		return nil, nil, usagef(CodeBuild, "%s:%d: multipart body: %v", req.File.Path, req.Line, err)
	}
	return buf.Bytes(), parts, nil
}

// ProjectFile reads a file named relative to the project root, confined to
// it: a schema a feature step names, which has no .http file to be
// relative to.
func (r *Runner) ProjectFile(rel string) ([]byte, error) {
	real, err := project.Confine(r.Project.Root, r.Project.Root, rel)
	if errors.Is(err, project.ErrOutsideRoot) {
		return nil, usagef(CodeBodyFile, "%q resolves outside project root", rel)
	}
	if err != nil {
		return nil, usagef(CodeBodyFile, "%s: %v", rel, err)
	}
	data, err := os.ReadFile(real) //nolint:gosec // a project file, confined above
	if err != nil {
		return nil, usagef(CodeBodyFile, "%s: %v", rel, err)
	}
	return data, nil
}

// filePath resolves a `< file` reference relative to the request's file and
// confines it to the project root.
func (r *Runner) filePath(req *httpfile.Request, rel, what string) (string, error) {
	real, err := project.Confine(r.Project.Root, filepath.Join(r.Project.Root, filepath.Dir(req.File.Path)), rel)
	if errors.Is(err, project.ErrOutsideRoot) {
		return "", usagef(CodeBodyFile, "%s:%d: %s %q resolves outside project root", req.File.Path, req.Line, what, rel)
	}
	if err != nil {
		return "", usagef(CodeBodyFile, "%s:%d: %s: %v", req.File.Path, req.Line, what, err)
	}
	return real, nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
