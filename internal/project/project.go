// Package project discovers .http files under a directory and indexes their
// requests by name.
package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/hungovercoders/apic/internal/assert"
	"github.com/hungovercoders/apic/internal/auth"
	"github.com/hungovercoders/apic/internal/env"
	"github.com/hungovercoders/apic/internal/httpfile"
	"github.com/hungovercoders/apic/internal/phrase"
	"github.com/hungovercoders/apic/internal/selector"
	"github.com/hungovercoders/apic/internal/suggest"
	"github.com/hungovercoders/apic/internal/template"
)

// ConfigFile is the optional per-project configuration file name.
const ConfigFile = "apic.yaml"

// RedactEnv switches --redact on (1) or off (0) for every command of a
// process, over what apic.yaml says: a CI job sets it once.
const RedactEnv = "APIC_REDACT"

// Redacts reports whether apic.yaml asks for redacted output, given the
// value of the CI environment variable. A value Validate rejects redacts:
// a typo must not print what the project meant to mask.
func (c Config) Redacts(ci string) bool {
	switch strings.ToLower(strings.TrimSpace(c.Redact)) {
	case "", "never":
		return false
	case "ci":
		return ci != "" && ci != "0" && !strings.EqualFold(ci, "false")
	default:
		return true
	}
}

// Config is the content of apic.yaml.
type Config struct {
	Env     string `yaml:"env"`     // default environment
	Dir     string `yaml:"dir"`     // directory holding .http files, relative to the project root
	Timeout string `yaml:"timeout"` // default request timeout, e.g. "30s"
	Retry   string `yaml:"retry"`   // default retry policy, "<attempts> [interval]", e.g. "10 2s"
	Cookies bool   `yaml:"cookies"` // keep a cookie jar per environment in .apic/cookies.json
	// Redact masks values in output without --redact being typed: "always",
	// or "ci" for a run where the CI environment variable is set. "never"
	// and empty leave it to the flag and APIC_REDACT.
	Redact string `yaml:"redact"`
	// History keeps the last N responses of each named request, per
	// environment, under .apic/history; zero (the default) keeps none.
	History int `yaml:"history"`
	// Proxy is an http, https or socks5 proxy URL every request goes
	// through; NoProxy lists the hosts that bypass it. `--proxy` beats
	// it and `--no-proxy` switches it off for one command.
	Proxy   string   `yaml:"proxy"`
	NoProxy []string `yaml:"noProxy"`
	// MaxBodyBytes caps how much of a response apic will read into memory.
	// Zero means the built-in default; see runner.DefaultMaxBodyBytes.
	MaxBodyBytes int64 `yaml:"maxBodyBytes"`
	// OpenAPI is an OpenAPI 3 document, relative to the project root,
	// that every response is checked against: its status, its content
	// type and its JSON body. `--openapi` beats it and `--no-openapi`
	// switches it off for one command.
	OpenAPI string `yaml:"openapi"`
	// OpenAPIBase is where that document's paths sit when the API is
	// served under a prefix the document does not name: a URL or a path,
	// with {{variables}} allowed. `--openapi-base` beats it.
	OpenAPIBase string     `yaml:"openapiBase"`
	Auth        AuthConfig `yaml:"auth"`
	Test        TestConfig `yaml:"test"`
	TLS         TLSConfig  `yaml:"tls"`
	Lint        LintConfig `yaml:"lint"`
}

// TLSConfig is the `tls:` section of apic.yaml. Paths are relative to the
// project root and confined to it.
type TLSConfig struct {
	CAFile     string             `yaml:"caFile"`     // PEM bundle added to the system roots
	CertFile   string             `yaml:"certFile"`   // client certificate (PEM)
	KeyFile    string             `yaml:"keyFile"`    // its private key (PEM); defaults to certFile
	VerifyHost *bool              `yaml:"verifyHost"` // verify the server certificate; default true
	Hosts      map[string]TLSHost `yaml:"hosts"`      // per-host overrides, by host name or *.suffix
}

// TLSHost overrides TLSConfig for one host.
type TLSHost struct {
	CAFile     string `yaml:"caFile"`
	CertFile   string `yaml:"certFile"`
	KeyFile    string `yaml:"keyFile"`
	VerifyHost *bool  `yaml:"verifyHost"`
}

// TestConfig is the `test:` section of apic.yaml.
type TestConfig struct {
	Paths []string `yaml:"paths"` // feature files or directories, relative to the root (default: features)
}

// AuthConfig is the `auth:` section of apic.yaml.
type AuthConfig struct {
	Default   string `yaml:"default"`   // auth spec applied to requests without `# @auth`, e.g. "aws region=eu-west-2"
	AllowExec bool   `yaml:"allowExec"` // permit `# @auth exec ...`
}

// Project is a loaded set of .http files.
type Project struct {
	Root        string // absolute path of the project root (where apic.yaml / env files live)
	Config      Config
	Files       []*httpfile.File
	Diagnostics []httpfile.Diagnostic
	byName      map[string][]*httpfile.Request
	byPath      map[string]*httpfile.File
}

var skipDirs = map[string]bool{"node_modules": true, "vendor": true, ".git": true, ".apic": true, "testdata": true}

// Discover lists the request files under a directory the way Load reads
// them: every *.http and *.rest, sorted, skipping hidden directories,
// node_modules, vendor and testdata. `apic fmt` uses the same walk so the
// two commands agree on what a project holds.
func Discover(dir string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if ext := filepath.Ext(d.Name()); ext == ".http" || ext == ".rest" {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}

// Load discovers and parses every *.http and *.rest file under root.
func Load(root string) (*Project, error) { return LoadOverlay(root, nil) }

// LoadOverlay is Load with some files' content supplied rather than read:
// overlay maps an absolute path to the text to parse in its place, as an
// editor holds a buffer that is not saved yet. A request file in the
// overlay that is not on disk yet is loaded too.
func LoadOverlay(root string, overlay map[string]string) (*Project, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	p := &Project{Root: abs, byName: map[string][]*httpfile.Request{}, byPath: map[string]*httpfile.File{}}
	if data, err := os.ReadFile(filepath.Join(abs, ConfigFile)); err == nil { //nolint:gosec // reading the project's own apic.yaml
		if err := yaml.Unmarshal(data, &p.Config); err != nil {
			return nil, fmt.Errorf("%s: %w", ConfigFile, err)
		}
	}
	scan := abs
	if p.Config.Dir != "" {
		scan = filepath.Join(abs, p.Config.Dir)
	}
	paths, err := Discover(scan)
	if err != nil {
		return nil, err
	}
	paths = withOverlay(scan, paths, overlay)
	for _, path := range paths {
		var f *httpfile.File
		var diags []httpfile.Diagnostic
		if content, ok := overlay[path]; ok {
			f, diags = httpfile.Parse(path, content)
		} else if f, diags, err = httpfile.ParseFile(path); err != nil {
			return nil, err
		}
		rel, _ := filepath.Rel(abs, path)
		f.Path = filepath.ToSlash(rel)
		for i := range diags {
			diags[i].Path = f.Path
		}
		p.Diagnostics = append(p.Diagnostics, diags...)
		p.Files = append(p.Files, f)
		p.byPath[f.Path] = f
		for _, r := range f.Requests {
			if r.Name != "" {
				p.byName[r.Name] = append(p.byName[r.Name], r)
			}
		}
	}
	for _, f := range p.Files {
		for _, imp := range f.Imports {
			if target := p.imported(f, imp.Path); target != nil && target != f {
				f.Imported = append(f.Imported, target)
			}
		}
	}
	return p, nil
}

// imported is the request file a `# @import` in f names: a path
// relative to f's own directory, to one of the files the project
// loaded. Nothing outside the project can be one, so an import cannot
// reach a file the project would not otherwise read. Nil when it names
// none.
func (p *Project) imported(f *httpfile.File, name string) *httpfile.File {
	if name == "" || filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
		return nil
	}
	return p.byPath[path.Join(path.Dir(f.Path), filepath.ToSlash(name))]
}

// withOverlay adds the overlay's request files under scan that Discover
// did not find (new, unsaved files), keeping the list sorted. A file
// Discover would skip (under a hidden directory, node_modules, vendor,
// testdata or .apic) stays out, open or not, so a project is the same
// set of files in an editor as on the command line.
func withOverlay(scan string, paths []string, overlay map[string]string) []string {
	have := make(map[string]bool, len(paths))
	for _, p := range paths {
		have[p] = true
	}
	added := false
	for p := range overlay {
		ext := filepath.Ext(p)
		if have[p] || (ext != ".http" && ext != ".rest") {
			continue
		}
		rel, ok := Within(scan, p)
		if !ok || skipped(rel) {
			continue
		}
		paths = append(paths, p)
		added = true
	}
	if added {
		sort.Strings(paths)
	}
	return paths
}

// skipped reports whether Discover leaves out a file at rel, a path
// relative to the directory it walks: one under a directory it skips.
func skipped(rel string) bool {
	dirs := strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/")
	for _, d := range dirs {
		if d != "." && (skipDirs[d] || strings.HasPrefix(d, ".")) {
			return true
		}
	}
	return false
}

// Requests returns every request in file order.
func (p *Project) Requests() []*httpfile.Request {
	var out []*httpfile.Request
	for _, f := range p.Files {
		out = append(out, f.Requests...)
	}
	return out
}

// Lookup finds a request by name. It fails when the name is ambiguous.
func (p *Project) Lookup(name string) (*httpfile.Request, error) {
	rs := p.byName[name]
	switch len(rs) {
	case 0:
		return nil, p.notFound(name)
	case 1:
		return rs[0], nil
	}
	var where []string
	for _, r := range rs {
		where = append(where, fmt.Sprintf("%s:%d", r.File.Path, r.Line))
	}
	return nil, fmt.Errorf("request name %q is defined more than once (%s); use file#name", name, strings.Join(where, ", "))
}

// Resolve turns a command-line target into one or more requests:
//
//	get-user            a request by @name
//	users.http          every request in that file, in order
//	users.http#get-user a named request in a specific file
//	users.http#3        the third request in that file
func (p *Project) Resolve(target string) ([]*httpfile.Request, error) {
	file, frag, hasFrag := strings.Cut(target, "#")
	if !hasFrag {
		if f := p.fileFor(file); f != nil {
			return f.Requests, nil
		}
		r, err := p.Lookup(target)
		if err != nil {
			return nil, err
		}
		return []*httpfile.Request{r}, nil
	}
	f := p.fileFor(file)
	if f == nil {
		files := p.filePaths()
		if closest := suggest.Closest(p.relative(file), files); len(closest) > 0 {
			return nil, notFound(fmt.Sprintf("no .http file %q in %s", file, p.Root), closest)
		}
		return nil, &NotFoundError{Msg: fmt.Sprintf("no .http file %q in %s; files: %s (run `apic list`)", file, p.Root, strings.Join(some(files), ", "))}
	}
	if n, err := strconv.Atoi(frag); err == nil {
		if n < 1 || n > len(f.Requests) {
			return nil, fmt.Errorf("%s has %d requests, no #%d", f.Path, len(f.Requests), n)
		}
		return []*httpfile.Request{f.Requests[n-1]}, nil
	}
	var names []string
	for _, r := range f.Requests {
		if r.Name == frag {
			return []*httpfile.Request{r}, nil
		}
		if r.Name != "" {
			names = append(names, r.Name)
		}
	}
	if closest := suggest.Closest(frag, names); len(closest) > 0 {
		return nil, notFound(fmt.Sprintf("no request named %q in %s", frag, f.Path), closest)
	}
	if len(names) == 0 {
		return nil, &NotFoundError{Msg: fmt.Sprintf("no request named %q in %s, which has no named requests; use %s#N", frag, f.Path, file)}
	}
	return nil, &NotFoundError{Msg: fmt.Sprintf("no request named %q in %s; it has: %s", frag, f.Path, strings.Join(some(names), ", "))}
}

// some is names for a message: the first dozen, then "...".
func some(names []string) []string {
	if len(names) > 12 {
		return append(names[:12:12], "...")
	}
	return names
}

// relative turns an absolute path under the root into the slash form the
// project keys its files by, so it can be compared with them; any other
// path is returned as given.
func (p *Project) relative(name string) string {
	if !filepath.IsAbs(name) {
		return name
	}
	rel, err := filepath.Rel(p.Root, name)
	if err != nil || strings.HasPrefix(rel, "..") {
		return name
	}
	return filepath.ToSlash(rel)
}

// File returns the request file at path (relative to the root, or
// absolute), or nil. The whole path is the file name: a `#` in it is not
// a fragment.
func (p *Project) File(path string) *httpfile.File { return p.fileFor(path) }

func (p *Project) fileFor(name string) *httpfile.File {
	if !strings.HasSuffix(name, ".http") && !strings.HasSuffix(name, ".rest") {
		return nil
	}
	clean := filepath.ToSlash(filepath.Clean(name))
	if f, ok := p.byPath[clean]; ok {
		return f
	}
	if abs, err := filepath.Abs(name); err == nil {
		if rel, err := filepath.Rel(p.Root, abs); err == nil {
			if f, ok := p.byPath[filepath.ToSlash(rel)]; ok {
				return f
			}
		}
	}
	return nil
}

// NotFoundError says a target names no request or file. Closest holds the
// known names nearest to the one given, best first, when any is near;
// runner.Usagef keeps them on the coded error, so --json and MCP carry
// them as `suggestions`.
type NotFoundError struct {
	Msg     string
	Closest []string
}

func (e *NotFoundError) Error() string { return e.Msg }

// Suggestions returns the names the user probably meant (runner.Suggester).
func (e *NotFoundError) Suggestions() []string { return e.Closest }

// notFound builds the error, adding "did you mean" when there is a guess.
func notFound(msg string, closest []string) error {
	if len(closest) > 0 {
		msg += "; " + suggest.Phrase(closest)
	}
	return &NotFoundError{Msg: msg, Closest: closest}
}

func (p *Project) notFound(name string) error {
	var names []string
	for n := range p.byName {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(p.Files) == 0 {
		return &NotFoundError{Msg: fmt.Sprintf("no request named %q: no .http files found under %s (new here? apic init scaffolds a project, and apic ui --demo shows a working one)", name, p.Root)}
	}
	if len(names) == 0 {
		return &NotFoundError{Msg: fmt.Sprintf("no request named %q: no named requests found under %s (add `# @name %s` above a request line)", name, p.Root, name)}
	}
	// A bare target may also be a file, so a file name is a fair guess.
	if closest := suggest.Closest(p.relative(name), append(names, p.filePaths()...)); len(closest) > 0 {
		return &NotFoundError{Msg: fmt.Sprintf("no request named %q; %s (run `apic list` for every id)", name, suggest.Phrase(closest)), Closest: closest}
	}
	return &NotFoundError{Msg: fmt.Sprintf("no request named %q; known: %s (run `apic list`)", name, strings.Join(some(names), ", "))}
}

// filePaths lists the request files by their path from the root, sorted.
func (p *Project) filePaths() []string {
	paths := make([]string, 0, len(p.byPath))
	for path := range p.byPath {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// diag builds a diagnostic spanning [col, end) on line; zero columns mean
// the whole line.
func diag(path, severity, code string, line, col, end int, msg string) httpfile.Diagnostic {
	d := httpfile.Diagnostic{Path: path, Line: line, Severity: severity, Code: code, Message: msg}
	if col > 0 {
		d.Column, d.EndLine, d.EndColumn = col, line, end
	}
	return d
}

// Within reports whether path (existing or not) lies under root, lexically:
// both are cleaned and the relative path must not start with `..`. It
// returns that relative path. Callers that must see through symlinks
// resolve both sides first.
func Within(root, path string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// Validate returns parse diagnostics plus project-level checks.
func (p *Project) Validate() []httpfile.Diagnostic {
	v := &validator{p: p, diags: append([]httpfile.Diagnostic(nil), p.Diagnostics...)}
	v.duplicateNames()
	v.diags = append(v.diags, validateAuthConfigs(p.Root)...)
	v.config()
	for _, f := range p.Files {
		v.imports(f)
		v.expansion(f)
	}
	for _, r := range p.Requests() {
		v.steps(r)
		v.refs(r)
		v.timingDirectives(r)
		v.authDirectives(r)
		v.asserts(r)
		v.captures(r)
		v.bodies(r)
	}
	v.lint()
	sort.SliceStable(v.diags, func(i, j int) bool {
		a, b := v.diags[i], v.diags[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
	return v.diags
}

// validator collects Validate's diagnostics, one check per concern. The
// order the checks run in is the order ties keep after the stable sort.
type validator struct {
	p       *Project
	diags   []httpfile.Diagnostic
	phrases []declaredStep // every # @step so far, to find ambiguous pairs
}

type declaredStep struct {
	req  *httpfile.Request
	ph   *phrase.Phrase
	line int // line of the # @step directive
}

func (v *validator) add(path, severity, code string, line, col, end int, msg string) {
	v.diags = append(v.diags, diag(path, severity, code, line, col, end, msg))
}

func (v *validator) duplicateNames() {
	for name, rs := range v.p.byName {
		if len(rs) < 2 {
			continue
		}
		for _, r := range rs {
			line, col, end := r.DirectiveSpan("name")
			v.add(r.File.Path, "warning", "duplicate-name", line, col, end,
				fmt.Sprintf("request name %q is also used elsewhere; `apic run %s` will be ambiguous", name, name))
		}
	}
}

// expansion reports a file variable whose value cannot be resolved within
// the runner's limits: one that refers to itself, nests too deeply, or
// fans out into more references than a run will follow. It reads the file
// alone, so a variable an env file overrides is judged by its file value.
func (v *validator) expansion(f *httpfile.File) {
	decl := map[string]httpfile.Var{}
	for _, fv := range f.Scope() {
		decl[fv.Name] = fv // the last declaration wins, as in a run
	}
	type cost struct{ steps, depth int }
	const over = template.MaxExpansionSteps + 1
	done := map[string]cost{}
	path := map[string]bool{}
	var measure func(name string) cost
	measure = func(name string) cost {
		if c, ok := done[name]; ok {
			return c
		}
		if path[name] {
			return cost{over, template.MaxExpansionDepth + 1}
		}
		path[name] = true
		c := cost{steps: 1}
		for _, ref := range template.Refs(decl[name].Value) {
			if _, ok := decl[ref]; !ok {
				continue
			}
			sub := measure(ref)
			c.steps = min(c.steps+sub.steps, over)
			c.depth = max(c.depth, sub.depth+1)
		}
		delete(path, name)
		done[name] = c
		return c
	}
	for _, fv := range f.Vars {
		if d := decl[fv.Name]; d.Line != fv.Line || d.Path != "" {
			continue
		}
		c := measure(fv.Name)
		if c.steps <= template.MaxExpansionSteps && c.depth <= template.MaxExpansionDepth {
			continue
		}
		v.add(f.Path, "warning", "var-expansion", fv.Line, 0, 0,
			fmt.Sprintf("@%s refers to itself, or expands through more than %d variable references or %d levels; a request that uses it will be refused", fv.Name, template.MaxExpansionSteps, template.MaxExpansionDepth))
	}
}

func (v *validator) config() {
	cfg := v.p.Config
	if cfg.Auth.Default != "" {
		if spec, err := auth.Parse(cfg.Auth.Default); err != nil {
			v.add(ConfigFile, "error", "bad-config-auth", 0, 0, 0, "auth.default: "+err.Error())
		} else if spec.Type == "exec" && !cfg.Auth.AllowExec {
			v.add(ConfigFile, "warning", "exec-disabled", 0, 0, 0, "auth.default: @auth exec will be refused until apic.yaml sets auth.allowExec: true")
		}
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Redact)) {
	case "", "never", "ci", "always":
	default:
		v.add(ConfigFile, "error", "bad-redact", 0, 0, 0, fmt.Sprintf("redact %q: one of always, ci or never (output is redacted until this is fixed)", cfg.Redact))
	}
	if cfg.Retry != "" {
		if _, _, err := httpfile.ParseRetry(cfg.Retry); err != nil {
			v.add(ConfigFile, "error", "bad-retry", 0, 0, 0, fmt.Sprintf("retry %q: %v", cfg.Retry, err))
		}
	}
}

// steps checks each # @step phrase on its own and against every phrase
// declared before it, here and in earlier requests.
func (v *validator) steps(r *httpfile.Request) {
	for _, d := range r.Directives {
		if d.Key != "step" {
			continue
		}
		col, end := d.Column, d.Column+len(d.Value)
		ph, err := phrase.Parse(d.Value)
		if err != nil {
			v.add(r.File.Path, "error", "bad-step", d.Line, col, end, err.Error())
			continue
		}
		if err := ph.ConflictsWithBuiltin(); err != nil {
			v.add(r.File.Path, "error", "ambiguous-step", d.Line, col, end, err.Error())
		}
		for _, other := range v.phrases {
			if ph.ConflictsWith(other.ph) {
				v.add(r.File.Path, "error", "ambiguous-step", d.Line, col, end,
					fmt.Sprintf("@step %q matches the same text as @step %q on %s (%s:%d)", ph.Text, other.ph.Text, other.req.ID(), other.req.File.Path, other.line))
			}
		}
		v.phrases = append(v.phrases, declaredStep{r, ph, d.Line})
	}
}

func (v *validator) refs(r *httpfile.Request) {
	for _, ref := range r.Refs() {
		col, end := ref.Column, ref.Column+len(ref.ID)
		key := "@ref"
		if ref.Force {
			key = "@forceRef"
		}
		target, err := v.p.refTarget(ref)
		if err != nil {
			v.add(r.File.Path, "error", "bad-ref", ref.Line, col, end, fmt.Sprintf("%s %s: %v", key, ref.ID, err))
			continue
		}
		chain := v.p.refPath(target, r, nil)
		if chain == nil {
			continue
		}
		ids := []string{r.ID()}
		for _, c := range chain {
			ids = append(ids, c.ID())
		}
		v.add(r.File.Path, "error", "ref-cycle", ref.Line, col, end,
			fmt.Sprintf("%s %s is a cycle: %s", key, ref.ID, strings.Join(ids, " -> ")))
	}
}

// imports checks a file's # @import directives: each names another
// request file of the project.
func (v *validator) imports(f *httpfile.File) {
	for _, imp := range f.Imports {
		col, end := imp.Column, imp.Column+len(imp.Path)
		switch target := v.p.imported(f, imp.Path); {
		case imp.Path == "":
			v.add(f.Path, "error", "bad-import", imp.Line, col, col+len("@import"), "@import needs the path of a request file, e.g. `# @import ./shared.http`")
		case target == nil:
			v.add(f.Path, "error", "bad-import", imp.Line, col, end, fmt.Sprintf("@import %s: no request file of the project is at that path (it is read from this file's directory, and stays inside the project)", imp.Path))
		case target == f:
			v.add(f.Path, "error", "bad-import", imp.Line, col, end, fmt.Sprintf("@import %s: a file cannot import itself", imp.Path))
		}
	}
}

// timingDirectives checks # @retry and # @sleep.
func (v *validator) timingDirectives(r *httpfile.Request) {
	for _, d := range r.Directives {
		col, end := d.Column, d.Column+len(d.Value)
		switch d.Key {
		case "retry":
			if _, _, err := httpfile.ParseRetry(d.Value); err != nil {
				v.add(r.File.Path, "error", "bad-retry", d.Line, col, end, fmt.Sprintf("@retry %q: %v", d.Value, err))
			}
		case "sleep":
			if _, err := httpfile.ParseSleep(d.Value); err != nil {
				v.add(r.File.Path, "error", "bad-sleep", d.Line, col, end, "@sleep: "+err.Error())
			}
		}
	}
}

func (v *validator) authDirectives(r *httpfile.Request) {
	for _, d := range r.Directives {
		if d.Key != "auth" {
			continue
		}
		col, end := d.Column, d.Column+len(d.Value)
		spec, err := auth.Parse(d.Value)
		if err != nil {
			v.add(r.File.Path, "error", "bad-auth", d.Line, col, end, err.Error())
		} else if spec.Type == "exec" && !v.p.Config.Auth.AllowExec {
			v.add(r.File.Path, "warning", "exec-disabled", d.Line, col, end, "@auth exec will be refused until apic.yaml sets auth.allowExec: true")
		}
	}
}

func (v *validator) asserts(r *httpfile.Request) {
	for _, a := range r.Asserts {
		expr, err := assert.Parse(a.Expr)
		if err != nil {
			v.add(r.File.Path, "error", "bad-assert", a.Line, a.Column, a.Column+len(a.Expr), err.Error())
			continue
		}
		if err := selector.Check(expr.Selector); err != nil {
			// The selector opens the expression, so its span starts where
			// the expression does.
			v.add(r.File.Path, "error", "unknown-selector", a.Line, a.Column, a.Column+len(expr.Selector),
				fmt.Sprintf("assert %q: %s", a.Expr, selectorProblem(err)))
		}
		if expr.Op == "matchesSchema" && !strings.Contains(expr.Value, "{{") {
			v.schemaFile(r, a, expr)
		}
	}
}

// schemaFile checks the file a matchesSchema assertion names, resolved as
// the runner reads it: relative to the file or absolute, through
// symlinks, confined to the root.
func (v *validator) schemaFile(r *httpfile.Request, a httpfile.Assert, expr assert.Expr) {
	schema, err := Confine(v.p.Root, filepath.Join(v.p.Root, filepath.Dir(r.File.Path)), expr.Value)
	if err == nil {
		_, err = os.Stat(schema)
	}
	if err == nil {
		return
	}
	col := a.Column + strings.LastIndex(a.Expr, expr.Value)
	why := "not found"
	if errors.Is(err, ErrOutsideRoot) {
		why = "resolves outside the project root"
	}
	v.add(r.File.Path, "error", "missing-schema-file", a.Line, col, col+len(expr.Value),
		fmt.Sprintf("schema file %s %s", expr.Value, why))
}

func (v *validator) captures(r *httpfile.Request) {
	for _, c := range r.Captures {
		if err := selector.Check(c.Selector); err != nil {
			v.add(r.File.Path, "error", "unknown-selector", c.Line, c.Column, c.Column+len(c.Selector),
				fmt.Sprintf("capture %q: %s", c.Name, selectorProblem(err)))
		}
	}
}

// bodies checks what a request sends and where its response goes: the
// multipart body, the >> save path, a GraphQL body and < body files.
func (v *validator) bodies(r *httpfile.Request) {
	bodyLine := r.BodyLine
	if bodyLine == 0 {
		bodyLine = r.Line
	}
	if _, err := r.Multipart(); err != nil {
		v.add(r.File.Path, "error", "bad-multipart", bodyLine, 0, 0, err.Error())
	}
	if sv := r.SaveTo; sv != nil {
		target := sv.Path
		if !filepath.IsAbs(target) {
			target = filepath.Join(v.p.Root, filepath.Dir(r.File.Path), target)
		}
		if _, ok := Within(v.p.Root, target); !ok {
			v.add(r.File.Path, "error", "bad-save-path", sv.Line, sv.Column, sv.Column+len(sv.Path),
				fmt.Sprintf(">> %s resolves outside the project root; the response body is only written inside it", sv.Path))
		} else if what := ProtectedSaveTarget(v.p.Root, target); what != "" {
			v.add(r.File.Path, "error", "bad-save-path", sv.Line, sv.Column, sv.Column+len(sv.Path),
				fmt.Sprintf(">> %s is %s; a response cannot be saved over it", sv.Path, what))
		}
	}
	if r.IsGraphQL() {
		if _, _, err := r.GraphQL(); err != nil {
			v.add(r.File.Path, "error", "bad-graphql", bodyLine, 0, 0, err.Error())
		}
	}
	for _, ref := range r.BodyFiles() {
		if _, err := os.Stat(filepath.Join(v.p.Root, filepath.Dir(r.File.Path), ref.Path)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		line := ref.Line
		if line == 0 {
			line = r.Line
		}
		v.add(r.File.Path, "error", "missing-body-file", line, ref.Column, ref.Column+len(ref.Path),
			fmt.Sprintf("body file %s not found", ref.Path))
	}
}

// selectorProblem is how validate words a selector it cannot read: the
// short `unknown selector "x"` for a form apic does not know, and the
// parser's own message (naming the part) for a body path.
func selectorProblem(err error) string {
	var unknown *selector.UnknownError
	if errors.As(err, &unknown) {
		return fmt.Sprintf("unknown selector %q", unknown.Selector)
	}
	return err.Error()
}

// refTarget resolves a `# @ref` target to the one request it names. A
// request naming itself resolves, and is reported as a cycle by refPath.
func (p *Project) refTarget(ref httpfile.Ref) (*httpfile.Request, error) {
	if ref.ID == "" {
		return nil, errors.New("needs a request name")
	}
	targets, err := p.Resolve(ref.ID)
	if err != nil {
		return nil, err
	}
	if len(targets) != 1 {
		return nil, fmt.Errorf("names %d requests; refer to one request by name or file#name", len(targets))
	}
	return targets[0], nil
}

// refPath follows `# @ref` directives from `from` and returns the requests
// on the way to `to` (ending with it), or nil when `to` is not reachable.
// Targets that do not resolve are skipped: bad-ref reports those.
func (p *Project) refPath(from, to *httpfile.Request, seen map[*httpfile.Request]bool) []*httpfile.Request {
	if from == to {
		return []*httpfile.Request{to}
	}
	if seen == nil {
		seen = map[*httpfile.Request]bool{}
	}
	if seen[from] {
		return nil
	}
	seen[from] = true
	for _, ref := range from.Refs() {
		target, err := p.refTarget(ref)
		if err != nil {
			continue
		}
		if rest := p.refPath(target, to, seen); rest != nil {
			return append([]*httpfile.Request{from}, rest...)
		}
	}
	return nil
}

// CapturedBy returns the first request that captures a variable of this name.
func (p *Project) CapturedBy(name string) *httpfile.Request {
	for _, r := range p.Requests() {
		for _, c := range r.Captures {
			if c.Name == name {
				return r
			}
		}
	}
	return nil
}

// validateAuthConfigs checks the env files' JetBrains Security.Auth
// configurations as each environment sees them (the private file's fields
// merged over the public file's): one that cannot be used is an error,
// a field apic does not act on a warning. Each is reported once.
func validateAuthConfigs(root string) []httpfile.Diagnostic {
	envs, err := env.Load(root)
	if err != nil {
		return nil // the env files' own errors are reported when they are loaded
	}
	var diags []httpfile.Diagnostic
	seen := map[string]bool{}
	for _, name := range append([]string{""}, envs.Names()...) {
		configs := envs.Auth(name)
		names := make([]string, 0, len(configs))
		for n := range configs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			c := configs[n]
			file := c.Files[len(c.Files)-1]
			jb, err := auth.FromJetBrains(c.Fields, func(s string) (string, error) { return s, nil })
			if err != nil {
				if msg := fmt.Sprintf("Security.Auth %q: %v", n, err); !seen[msg] {
					seen[msg] = true
					diags = append(diags, diag(file, "error", "bad-auth-config", 0, 0, 0, msg))
				}
				continue
			}
			for _, field := range jb.Ignored {
				if msg := fmt.Sprintf("Security.Auth %q: %q is not used by apic (ignored)", n, field); !seen[msg] {
					seen[msg] = true
					diags = append(diags, diag(file, "warning", "unknown-auth-key", 0, 0, 0, msg))
				}
			}
		}
	}
	return diags
}
