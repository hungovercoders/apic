// Package httpfile parses the common subset of the `.http` request file format
// used by VS Code REST Client, JetBrains HTTP Client, kulala.nvim and httpyac,
// plus apic's own `# @capture` / `# @assert` comment directives.
package httpfile

// File is a parsed .http file.
type File struct {
	Path     string
	Vars     []Var
	Requests []*Request
	// Imports are the file's `# @import` directives, in file order.
	// The directive holds for the whole file wherever it is written, so
	// it belongs to the file and not to the request it stands before: a
	// file of nothing but imports and variables is a whole file.
	Imports []Import
	// Imported are the files this one names with `# @import`, as the
	// project resolved them: their variables are this file's too.
	Imported []*File
}

// Import is a `# @import ./other.http` directive: another request file
// of the project whose `@name = value` variables this file may use.
type Import struct {
	Path   string
	Line   int
	Column int
}

// Scope is the variables a request in the file can use: those of the
// files it imports, and of the files they import, then its own, so that
// reading it backwards, as "the last declaration wins" does, finds the
// file's own first and a later import before an earlier one. A variable
// from another file carries that file's path.
func (f *File) Scope() []Var {
	if len(f.Imported) == 0 {
		return f.Vars
	}
	var out []Var
	seen := map[*File]bool{}
	var add func(*File)
	add = func(g *File) {
		if seen[g] {
			return // a file reached twice, or a circle of imports
		}
		seen[g] = true
		for _, imp := range g.Imported {
			add(imp)
		}
		for _, v := range g.Vars {
			if g != f {
				v.Path = g.Path
			}
			out = append(out, v)
		}
	}
	add(f)
	return out
}

// Var is a file-level variable declared as `@name = value`.
type Var struct {
	Name  string
	Value string
	Line  int
	Path  string // the file it is declared in, when that is not the file asking (see Scope)
}

// Directive is a `# @key value` comment placed before a request line.
// Column is the 1-based byte column where Value starts on the line, or
// where `@key` starts when there is no value.
type Directive struct {
	Key    string
	Value  string
	Line   int
	Column int
}

// Capture declares that a value selected from the response should be stored
// under Name for later requests: `# @capture token = body.$.access_token`.
// Column is where Selector starts on the line.
type Capture struct {
	Name     string
	Selector string
	Line     int
	Column   int
}

// Assert is a raw assertion expression: `# @assert status == 200`. Column
// is where Expr starts on the line.
type Assert struct {
	Expr   string
	Line   int
	Column int
}

// Header is a raw, un-templated request header.
type Header struct {
	Name  string
	Value string
}

// Request is one request block within a file.
type Request struct {
	File              *File
	Index             int    // 1-based position within the file
	Name              string // from `# @name`, may be empty
	Title             string // free text after `###`
	Description       string // from `# @description`, else Title
	Directives        []Directive
	Captures          []Capture
	Asserts           []Assert
	Method            string
	URL               string // raw template
	HTTPVersion       string
	Headers           []Header
	Body              string  // raw template, empty when none
	BodyLine          int     // line of the first body line, 0 when there is no body
	BodyFile          string  // set when the body is `< ./file`
	BodyFileTemplated bool    // `<@ ./file`: substitute {{vars}} inside the file too
	BodyFileLine      int     // line of the `< ./file` reference, for diagnostics
	BodyFileColumn    int     // column where the path starts on that line
	SaveTo            *SaveTo // `>> ./file` after the body: where the response body goes
	Line              int     // line number of the request line
}

// SaveTo is a `>> ./file` (create) or `>>! ./file` (overwrite) line after
// the body: the response body is written there, relative to the `.http`
// file. Column is where the path starts on the line.
type SaveTo struct {
	Path      string
	Overwrite bool
	Line      int
	Column    int
}

// DirectiveSpan returns the line and the [col, end) columns of the value of
// the first directive with the given key, or zeros when there is none.
func (r *Request) DirectiveSpan(key string) (line, col, end int) {
	for _, d := range r.Directives {
		if d.Key == key {
			return d.Line, d.Column, d.Column + len(d.Value)
		}
	}
	return 0, 0, 0
}

// ID returns the stable identifier used on the command line: the request's
// name when it has one, else `<file>#<index>`.
func (r *Request) ID() string {
	if r.Name != "" {
		return r.Name
	}
	return r.File.Path + "#" + itoa(r.Index)
}

// Steps returns every `# @step` phrase declared on the request.
func (r *Request) Steps() []string {
	var out []string
	for _, d := range r.Directives {
		if d.Key == "step" {
			out = append(out, d.Value)
		}
	}
	return out
}

// Ref is a `# @ref` or `# @forceRef` directive: another request to run
// before this one. A ref runs only when this request is missing a variable;
// a forceRef runs every time.
type Ref struct {
	ID     string
	Force  bool
	Line   int
	Column int // column where the target starts
}

// Refs returns every `# @ref` and `# @forceRef` declared on the request, in
// order.
func (r *Request) Refs() []Ref {
	var out []Ref
	for _, d := range r.Directives {
		switch d.Key {
		case "ref", "forceRef":
			out = append(out, Ref{ID: d.Value, Force: d.Key == "forceRef", Line: d.Line, Column: d.Column})
		}
	}
	return out
}

// Directive returns the value of the first directive with the given key.
func (r *Request) Directive(key string) (string, bool) {
	for _, d := range r.Directives {
		if d.Key == key {
			return d.Value, true
		}
	}
	return "", false
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}
