// The lint rules: opinions about a project that parses and runs. They are
// off until apic.yaml switches them on under `lint:`, and are reported as
// validate's other diagnostics are, so the editor, --json, the GitHub
// annotations and SARIF all carry them.

package project

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/hungovercoders/apic/internal/auth"
	"github.com/hungovercoders/apic/internal/httpfile"
	"github.com/hungovercoders/apic/internal/template"
)

// LintConfig is the `lint:` section of apic.yaml.
type LintConfig struct {
	// Rules switches a rule on or off by its code: "warning", "error" or
	// "off". A rule that is not named is off, except the two naming rules,
	// which are warnings once Names gives them a convention.
	Rules map[string]string `yaml:"rules"`
	Names LintNames         `yaml:"names"`
}

// LintNames is the naming conventions: kebab-case, snake_case, camelCase,
// PascalCase or SCREAMING_SNAKE_CASE, or a regular expression a name must
// match in full.
type LintNames struct {
	Request  string `yaml:"request"`  // `# @name` values
	Variable string `yaml:"variable"` // file variables and capture names
}

// The lint rules. A rule's name is also the code its diagnostics carry.
const (
	LintUnnamedRequest = "unnamed-request"
	LintNoAssert       = "no-assert"
	LintLiteralSecret  = "literal-secret"
	LintLiteralHost    = "literal-host"
	LintUnusedCapture  = "unused-capture"
	LintRequestName    = "request-name"
	LintVariableName   = "variable-name"
)

// LintRules lists every rule, in the order the documentation gives them.
var LintRules = []string{
	LintUnnamedRequest, LintNoAssert, LintLiteralSecret, LintLiteralHost,
	LintUnusedCapture, LintRequestName, LintVariableName,
}

// NameCases are the conventions lint.names accepts by name.
var NameCases = map[string]string{
	"kebab-case":           `^[a-z][a-z0-9]*(-[a-z0-9]+)*$`,
	"snake_case":           `^[a-z][a-z0-9]*(_[a-z0-9]+)*$`,
	"camelCase":            `^[a-z][a-zA-Z0-9]*$`,
	"PascalCase":           `^[A-Z][a-zA-Z0-9]*$`,
	"SCREAMING_SNAKE_CASE": `^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`,
}

// linter runs the rules apic.yaml switched on.
type linter struct {
	v        *validator
	severity map[string]string // rule -> "warning" or "error", for the rules that are on
	request  *regexp.Regexp    // lint.names.request, compiled
	variable *regexp.Regexp    // lint.names.variable
	lines    map[string][]string
}

// lint reads the lint section, reports what is wrong with it, and runs
// the rules that are on.
func (v *validator) lint() {
	cfg := v.p.Config.Lint
	l := &linter{v: v, severity: map[string]string{}, lines: map[string][]string{}}
	known := map[string]bool{}
	for _, rule := range LintRules {
		known[rule] = true
	}
	names := make([]string, 0, len(cfg.Rules))
	for rule := range cfg.Rules {
		names = append(names, rule)
	}
	sort.Strings(names)
	off := map[string]bool{}
	for _, rule := range names {
		level := strings.ToLower(strings.TrimSpace(cfg.Rules[rule]))
		switch {
		case !known[rule]:
			v.add(ConfigFile, "error", "bad-lint", 0, 0, 0, fmt.Sprintf("lint.rules: unknown rule %q (one of %s)", rule, strings.Join(LintRules, ", ")))
		case level == "warning" || level == "error":
			l.severity[rule] = level
		case level == "off":
			off[rule] = true
		default:
			v.add(ConfigFile, "error", "bad-lint", 0, 0, 0, fmt.Sprintf("lint.rules.%s: %q is not warning, error or off", rule, cfg.Rules[rule]))
		}
	}
	l.request = l.convention(LintRequestName, "request", cfg.Names.Request, off)
	l.variable = l.convention(LintVariableName, "variable", cfg.Names.Variable, off)
	if len(l.severity) == 0 {
		return
	}
	for _, f := range v.p.Files {
		l.variables(f)
	}
	for _, r := range v.p.Requests() {
		l.shape(r)
		l.secrets(r)
		l.names(r)
	}
	l.unusedCaptures()
}

// convention compiles one of lint.names. A naming rule with a convention
// is a warning unless lint.rules says otherwise; one without is off, and
// says so when lint.rules asked for it.
func (l *linter) convention(rule, key, value string, off map[string]bool) *regexp.Regexp {
	if value == "" {
		if _, on := l.severity[rule]; on {
			l.v.add(ConfigFile, "error", "bad-lint", 0, 0, 0, fmt.Sprintf("lint.rules.%s needs lint.names.%s: the convention names are held to", rule, key))
			delete(l.severity, rule)
		}
		return nil
	}
	pattern, isCase := NameCases[value]
	if !isCase {
		pattern = value
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		l.v.add(ConfigFile, "error", "bad-lint", 0, 0, 0, fmt.Sprintf("lint.names.%s: %q is not kebab-case, snake_case, camelCase, PascalCase, SCREAMING_SNAKE_CASE or a regular expression (%v)", key, value, err))
		delete(l.severity, rule)
		return nil
	}
	if _, set := l.severity[rule]; !set && !off[rule] {
		l.severity[rule] = "warning"
	}
	return re
}

// report adds a diagnostic for a rule that is on.
func (l *linter) report(rule, path string, line, col, end int, msg string) {
	if severity, on := l.severity[rule]; on {
		l.v.add(path, severity, rule, line, col, end, msg)
	}
}

// source returns a file's lines, for the spans the parser does not keep.
func (l *linter) source(path string) []string {
	if lines, ok := l.lines[path]; ok {
		return lines
	}
	data, _ := os.ReadFile(filepath.Join(l.v.p.Root, filepath.FromSlash(path))) //nolint:gosec // the project's own request file
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(string(data), "\xef\xbb\xbf"), "\r\n", "\n"), "\n")
	l.lines[path] = lines
	return lines
}

// span finds text on a line of a file: its [col, end) columns, or zeros.
func (l *linter) span(path string, line int, text string) (col, end int) {
	lines := l.source(path)
	if line < 1 || line > len(lines) {
		return 0, 0
	}
	return httpfile.Span(lines[line-1], text, 0)
}

// shape is the rules about what a request has: a name, an assertion, and
// a host that comes from a variable.
func (l *linter) shape(r *httpfile.Request) {
	path := r.File.Path
	col, end := l.span(path, r.Line, r.URL)
	if r.Name == "" {
		l.report(LintUnnamedRequest, path, r.Line, col, end, fmt.Sprintf("request has no `# @name`: it can only be run as %s", r.ID()))
	}
	if len(r.Asserts) == 0 {
		l.report(LintNoAssert, path, r.Line, col, end, fmt.Sprintf("%s has no `# @assert`: a run passes whatever comes back", r.ID()))
	}
	if host := literalHost(r.URL); host != "" {
		hc, he := l.span(path, r.Line, host)
		l.report(LintLiteralHost, path, r.Line, hc, he, fmt.Sprintf("the host %s is written into the request: take it from a variable, such as {{baseUrl}}, so an environment can change it", host))
	}
}

var reLiteralHost = regexp.MustCompile(`^https?://([^/?#\s{}]+)`)

// literalHost returns the host of a URL that spells one out, and "" for a
// URL that starts with a variable or holds one in its host.
func literalHost(url string) string {
	m := reLiteralHost.FindStringSubmatch(strings.TrimSpace(url))
	if m == nil || strings.HasPrefix(url[len(m[0]):], "{{") {
		return ""
	}
	return m[1]
}

// names holds a request's name and its captures to their conventions.
func (l *linter) names(r *httpfile.Request) {
	path := r.File.Path
	if l.request != nil && r.Name != "" && !l.request.MatchString(r.Name) {
		line, col, end := r.DirectiveSpan("name")
		l.report(LintRequestName, path, line, col, end, fmt.Sprintf("request name %q is not %s", r.Name, l.v.p.Config.Lint.Names.Request))
	}
	if l.variable == nil {
		return
	}
	for _, c := range r.Captures {
		if !l.variable.MatchString(c.Name) {
			col, end := l.span(path, c.Line, c.Name)
			l.report(LintVariableName, path, c.Line, col, end, fmt.Sprintf("capture name %q is not %s", c.Name, l.v.p.Config.Lint.Names.Variable))
		}
	}
}

// variables is the rules about a file's `@name = value` lines: the name's
// convention, and a secret written out as the value.
func (l *linter) variables(f *httpfile.File) {
	for _, fv := range f.Vars {
		col, end := l.span(f.Path, fv.Line, fv.Name)
		if l.variable != nil && !l.variable.MatchString(fv.Name) {
			l.report(LintVariableName, f.Path, fv.Line, col, end, fmt.Sprintf("variable name %q is not %s", fv.Name, l.v.p.Config.Lint.Names.Variable))
		}
		if secretName(fv.Name) && literal(fv.Value) {
			l.report(LintLiteralSecret, f.Path, fv.Line, col, end, fmt.Sprintf("@%s looks like a secret and its value is written into the file: keep it in http-client.private.env.json or the environment", fv.Name))
		}
	}
}

var (
	reSecretName  = regexp.MustCompile(`(?i)(secret|passw(or)?d|token|api[-_]?key|credential)`)
	reNotASecret  = regexp.MustCompile(`(?i)(url|uri|endpoint|path|type|header|name|file|ttl|expiry|expires)$`)
	reAuthScheme  = regexp.MustCompile(`(?i)^\s*(bearer|basic|token|digest|apikey|key)\b`)
	reAlphanumber = regexp.MustCompile(`[A-Za-z0-9]`)
)

// secretName reports a name that says its value is a credential, and not
// something about one (tokenUrl, apiKeyHeader).
func secretName(name string) bool {
	return reSecretName.MatchString(name) && !reNotASecret.MatchString(name)
}

// literal reports a value with text of its own once its {{variables}}
// and any leading auth scheme are taken away.
func literal(value string) bool {
	rest := value
	for _, expr := range template.Refs(value) {
		rest = strings.Replace(rest, "{{"+expr+"}}", "", 1)
	}
	if strings.Contains(rest, "{{") {
		return false // a placeholder Refs spells differently: not ours to judge
	}
	return reAlphanumber.MatchString(reAuthScheme.ReplaceAllString(rest, ""))
}

// secrets reports a credential written into a request: in a header that
// carries one, or in its `# @auth`.
func (l *linter) secrets(r *httpfile.Request) {
	if _, on := l.severity[LintLiteralSecret]; !on {
		return
	}
	path := r.File.Path
	const advice = ": use a {{variable}} kept in http-client.private.env.json or the environment"
	for _, h := range r.Headers {
		name := strings.ToLower(h.Name)
		if name != "authorization" && name != "proxy-authorization" && name != "cookie" && !secretName(h.Name) {
			continue
		}
		if !literal(h.Value) {
			continue
		}
		line, col, end := l.header(r, h)
		l.report(LintLiteralSecret, path, line, col, end, fmt.Sprintf("the %s header carries a credential written into the file%s", h.Name, advice))
	}
	for _, d := range r.Directives {
		if d.Key != "auth" {
			continue
		}
		spec, err := auth.Parse(d.Value)
		if err != nil {
			continue // bad-auth says so
		}
		for _, secret := range authSecrets(spec) {
			if literal(secret) {
				col, end := httpfile.Span(strings.Repeat(" ", d.Column-1)+d.Value, secret, d.Column-1)
				l.report(LintLiteralSecret, path, d.Line, col, end, fmt.Sprintf("`# @auth %s` carries a credential written into the file%s", spec.Type, advice))
				break
			}
		}
	}
}

// authSecrets picks the parts of an auth spec that are credentials.
func authSecrets(spec *auth.Spec) []string {
	switch spec.Type {
	case "bearer", "apikey":
		if len(spec.Args) > 0 {
			return spec.Args[:1]
		}
	case "basic", "digest":
		if len(spec.Args) > 1 {
			return spec.Args[1:2]
		}
	case "oauth2":
		return []string{spec.Options["clientSecret"], spec.Options["password"]}
	}
	return nil
}

// header finds the line a header is on and the span of its value. The
// parser keeps a header's text and not its place, so this reads on from
// the request line.
func (l *linter) header(r *httpfile.Request, h httpfile.Header) (line, col, end int) {
	lines := l.source(r.File.Path)
	for i := r.Line; i < len(lines); i++ { // lines[i] is line i+1: the one after the request line
		text := lines[i]
		if strings.HasPrefix(text, "###") {
			break
		}
		if strings.HasPrefix(strings.TrimSpace(text), h.Name+":") {
			col, end = httpfile.Span(text, h.Value, strings.Index(text, ":")+1)
			return i + 1, col, end
		}
	}
	return r.Line, 0, 0
}

// unusedCaptures reports a capture nothing in the project reads: no
// {{name}} in a request file, a body file it templates, or a feature.
func (l *linter) unusedCaptures() {
	if _, on := l.severity[LintUnusedCapture]; !on {
		return
	}
	used := map[string]bool{}
	read := func(text string) {
		for _, expr := range template.Refs(text) {
			name, _, _ := strings.Cut(strings.TrimSpace(expr), ".")
			used[name] = true
		}
	}
	p := l.v.p
	for _, f := range p.Files {
		read(strings.Join(l.source(f.Path), "\n"))
		for _, r := range f.Requests {
			if r.BodyFile != "" && r.BodyFileTemplated {
				data, _ := os.ReadFile(filepath.Join(p.Root, filepath.Dir(filepath.FromSlash(f.Path)), filepath.FromSlash(r.BodyFile))) //nolint:gosec // a body file the request names
				read(string(data))
			}
		}
	}
	paths := p.Config.Test.Paths
	if len(paths) == 0 {
		paths = []string{"features"}
	}
	for _, rel := range paths {
		_ = filepath.WalkDir(filepath.Join(p.Root, filepath.FromSlash(rel)), func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(path, ".feature") {
				data, _ := os.ReadFile(path) //nolint:gosec // the project's own feature file
				read(string(data))
			}
			return nil
		})
	}
	for _, r := range p.Requests() {
		for _, c := range r.Captures {
			if !used[c.Name] {
				col, end := l.span(r.File.Path, c.Line, c.Name)
				l.report(LintUnusedCapture, r.File.Path, c.Line, col, end, fmt.Sprintf("capture %q is read nowhere: no {{%s}} in a request file or a feature", c.Name, c.Name))
			}
		}
	}
}
