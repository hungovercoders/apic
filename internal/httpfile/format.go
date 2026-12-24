package httpfile

import (
	"bytes"
	"encoding/json"
	"net/textproto"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Format rewrites .http content in its canonical form. It works on the
// lines rather than the AST so that everything the parser skips
// (comments, unknown directives, editor script blocks) is kept verbatim:
//
//   - one blank line between blocks, `### Title` on its own line;
//   - directives in a fixed order (DirectiveOrder: name, description,
//     import, disabled, step, auth, ref, forceRef, sleep, retry, timeout,
//     no-redirect, no-session, no-cookies, assert, capture, then unknown
//     ones as written), each `# @key value`;
//     comments keep their place among the directives;
//   - `@name = value` file variables with single spaces;
//   - the request line with single spaces, query continuations indented
//     four spaces, header names in canonical case;
//   - a JSON body pretty-printed with two spaces when it parses and holds
//     no {{placeholders}}; every other body byte for byte as written,
//     since the body is what the request sends;
//   - trailing whitespace removed outside bodies, blank lines after a
//     body dropped, one final newline.
//
// Formatting is idempotent: Format(Format(s)) == Format(s).
func Format(src string) string {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	lines := strings.Split(src, "\n")
	var out []string
	var block []string
	var title string
	implicit := true // the text before the first separator has no title line
	flush := func() {
		formatted := formatBlock(title, block, implicit)
		if len(formatted) > 0 {
			if len(out) > 0 {
				out = append(out, "")
			}
			out = append(out, formatted...)
		}
		implicit = false
	}
	for _, line := range lines {
		if m := reSeparator.FindStringSubmatch(line); m != nil {
			flush()
			title, block = strings.TrimSpace(m[1]), nil
			continue
		}
		block = append(block, line)
	}
	flush()
	// One final newline, none before it.
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// directiveRank orders the known directives; unknown ones come after,
// in the order they were written.
var directiveRank = map[string]int{
	"import": -1, "name": 0, "description": 1, "disabled": 2, "step": 3, "auth": 4, "ref": 5, "forceRef": 6, "sleep": 7,
	"retry": 8, "timeout": 9, "no-redirect": 10, "no-session": 11, "no-cookies": 12, "assert": 13, "capture": 14,
}

// DirectiveOrder is the order Format writes the known directives in, so
// the help and the docs that list it can be checked against the formatter.
func DirectiveOrder() []string {
	names := make([]string, 0, len(directiveRank))
	for name := range directiveRank {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return directiveRank[names[i]] < directiveRank[names[j]] })
	return names
}

var reBodyFile = regexp.MustCompile(`^<@?\s+`)

// formatBlock formats one `###` block; implicit is the text before the
// first separator, which has no title line.
func formatBlock(title string, lines []string, implicit bool) []string {
	var out []string
	if !implicit {
		if title != "" {
			out = append(out, "### "+title)
		} else {
			out = append(out, "###")
		}
	}
	preamble, i := formatPreamble(lines)
	out = append(out, preamble...)
	if i >= len(lines) {
		return trimTrailingBlank(out)
	}
	reqLines, i := formatRequestLine(lines, i)
	out = append(out, reqLines...)
	headers, i, sawBlank := formatHeaders(lines, i)
	out = append(out, headers...)
	if !sawBlank {
		return trimTrailingBlank(out)
	}
	body := trimBlankLines(lines[i:])
	if len(body) == 0 {
		return trimTrailingBlank(out)
	}
	return append(out, formatBody(body, headers)...)
}

// preambleItem is a line of the preamble, or a directive with the comment
// lines written just above it.
type preambleItem struct {
	lines     []string // the comments above, then the directive itself
	directive bool
	rank      int
}

// formatPreamble formats the comments, directives and file variables up
// to the request line, with blank lines dropped, and returns the index of
// the line after them. A directive carries the comment lines written just
// above it, so the two move together when directives are reordered; a
// file variable, or a comment with no directive after it, stays where it
// is.
func formatPreamble(lines []string) ([]string, int) {
	var preamble []preambleItem
	var comments []string
	flush := func() {
		for _, c := range comments {
			preamble = append(preamble, preambleItem{lines: []string{c}})
		}
		comments = nil
	}
	i := 0
	for ; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		if m := reFileVar.FindStringSubmatch(t); m != nil {
			flush()
			preamble = append(preamble, preambleItem{lines: []string{"@" + m[1] + " = " + strings.TrimSpace(m[2])}})
			continue
		}
		m := reComment.FindStringSubmatch(t)
		if m == nil {
			break
		}
		if d := reDirective.FindStringSubmatch(strings.TrimSpace(m[1])); d != nil {
			preamble = append(preamble, directiveItem(comments, d[1], strings.TrimSpace(d[2])))
			comments = nil
			continue
		}
		comments = append(comments, strings.TrimRight(lines[i], " \t"))
	}
	flush()
	return sortDirectives(preamble), i
}

// directiveItem is a directive in its canonical spelling, carrying the
// comments above it.
func directiveItem(comments []string, key, value string) preambleItem {
	line := "# @" + key
	if value != "" {
		line += " " + value
	}
	rank, known := directiveRank[key]
	if !known {
		rank = len(directiveRank)
	}
	return preambleItem{lines: append(comments, line), directive: true, rank: rank}
}

// sortDirectives sorts the directives among themselves and puts them back
// into the slots they occupied; the other items keep their places.
func sortDirectives(preamble []preambleItem) []string {
	var directives []preambleItem
	for _, it := range preamble {
		if it.directive {
			directives = append(directives, it)
		}
	}
	sort.SliceStable(directives, func(a, b int) bool { return directives[a].rank < directives[b].rank })
	var out []string
	next := 0
	for _, it := range preamble {
		if it.directive {
			out = append(out, directives[next].lines...)
			next++
			continue
		}
		out = append(out, it.lines...)
	}
	return out
}

// formatRequestLine formats the request line at lines[i] and the indented
// query continuation lines after it.
func formatRequestLine(lines []string, i int) ([]string, int) {
	reqLine := strings.TrimSpace(lines[i])
	if m := reRequestLine.FindStringSubmatch(reqLine); m != nil {
		reqLine = m[1] + " " + m[2]
		if m[3] != "" {
			reqLine += " " + m[3]
		}
	} else {
		reqLine = strings.Join(strings.Fields(reqLine), " ")
	}
	out := []string{reqLine}
	for i++; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if (!strings.HasPrefix(t, "?") && !strings.HasPrefix(t, "&")) || lines[i] == t {
			break
		}
		out = append(out, "    "+t)
	}
	return out, i
}

// formatHeaders formats the headers until the first blank line, keeping
// the comments among them, and returns the index after that blank line.
func formatHeaders(lines []string, i int) (headers []string, next int, sawBlank bool) {
	for ; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			return headers, i + 1, true
		}
		if reComment.MatchString(t) {
			headers = append(headers, t)
			continue
		}
		if m := reHeader.FindStringSubmatch(t); m != nil {
			headers = append(headers, textproto.CanonicalMIMEHeaderKey(m[1])+": "+strings.TrimSpace(m[2]))
			continue
		}
		headers = append(headers, strings.TrimRight(lines[i], " \t")) // the parser will report it
	}
	return headers, i, false
}

// trimBlankLines drops the blank lines around a body (the parser drops
// those too).
func trimBlankLines(body []string) []string {
	for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
		body = body[:len(body)-1]
	}
	for len(body) > 0 && strings.TrimSpace(body[0]) == "" {
		body = body[1:]
	}
	return body
}

// formatBody keeps the body byte for byte, except that a plain JSON
// document is pretty-printed. `>> file` lines at the end say where the
// response goes; they are not body text, so the JSON before them is still
// pretty-printed and they follow it after one blank line.
func formatBody(body, headers []string) []string {
	var out, saves []string
	for len(body) > 0 {
		t := strings.TrimSpace(body[len(body)-1])
		if t == "" {
			body = body[:len(body)-1]
			continue
		}
		if !isSaveLine(t) {
			break
		}
		saves = append([]string{t}, saves...)
		body = body[:len(body)-1]
	}
	if len(body) > 0 {
		out = append(out, "")
		if pretty, ok := prettyJSON(strings.Join(body, "\n"), headers); ok {
			out = append(out, strings.Split(pretty, "\n")...)
		} else {
			out = append(out, body...)
		}
	}
	if len(saves) > 0 {
		out = append(out, "")
		out = append(out, saves...)
	}
	return out
}

// isSaveLine reports a `>> file` or `>>! file` line, as the parser reads it.
func isSaveLine(t string) bool {
	return t == ">>" || t == ">>!" || strings.HasPrefix(t, ">> ") || strings.HasPrefix(t, ">>! ")
}

// prettyJSON re-indents a body that is one JSON document without
// placeholders or handler blocks, under a JSON content type or none.
func prettyJSON(body string, headers []string) (string, bool) {
	t := strings.TrimSpace(body)
	if t == "" || reBodyFile.MatchString(t) || strings.Contains(t, "{{") || strings.Contains(t, "{%") {
		return "", false
	}
	if t[0] != '{' && t[0] != '[' {
		return "", false
	}
	for _, h := range headers {
		if k, v, ok := strings.Cut(h, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Type") {
			ct := strings.ToLower(strings.TrimSpace(v))
			if !strings.Contains(ct, "json") {
				return "", false
			}
		}
	}
	if !json.Valid([]byte(t)) {
		return "", false
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(t), "", "  "); err != nil {
		return "", false
	}
	return buf.String(), true
}

func trimTrailingBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// FormatRequest formats one request of a file and leaves every other byte
// as written: the request whose `# @name` is name, or the n-th request of
// the file when name is a number, counted as the parser and so `apic run
// file.http#3` count them (the text before the first `###` is a request
// when it holds a request line; a `###` block without one is not). ok is
// false when nothing matches. It is for an agent (or an editor) that
// added or changed one request in a file it does not own, so the change
// stays that request's.
func FormatRequest(src, name string) (out string, ok bool) {
	// The source is split as it is, so the lines around the block keep
	// their bytes, CRLF included; the formatted block is given the file's
	// line ending so the result stays one kind.
	lines := strings.Split(src, "\n")
	crlf := strings.Contains(src, "\r\n")
	// Blocks as the parser sees them: the implicit one before the first
	// separator, then one per `###` line, each running to the line before
	// the next separator, trailing blank lines included.
	type span struct{ start, end int }
	var blocks []span
	start := 0
	for i, line := range lines {
		if reSeparator.MatchString(line) {
			blocks = append(blocks, span{start, i})
			start = i
		}
	}
	blocks = append(blocks, span{start, len(lines)})
	want, err := strconv.Atoi(name)
	byNumber := err == nil
	n := 0
	for _, b := range blocks {
		block := lines[b.start:b.end]
		if !hasRequestLine(block) {
			continue
		}
		n++
		if byNumber && n != want || !byNumber && !blockNamed(block, name) {
			continue
		}
		formatted := strings.Split(strings.TrimSuffix(Format(strings.Join(block, "\n")), "\n"), "\n")
		if crlf {
			for i := range formatted {
				formatted[i] += "\r"
			}
		}
		// One blank line before the next block (a bare "\r" under CRLF, so
		// the join gives "\r\n"), or the file's final newline, the empty
		// last element of the split, when this block is last.
		switch {
		case b.end < len(lines) && crlf:
			formatted = append(formatted, "\r")
		case b.end < len(lines) || strings.HasSuffix(src, "\n"):
			formatted = append(formatted, "")
		}
		return strings.Join(append(append(append([]string{}, lines[:b.start]...), formatted...), lines[b.end:]...), "\n"), true
	}
	return src, false
}

// preambleLine reports whether a line is one the parser passes over before
// a request line: blank, a file variable, or a comment (a `###` line among
// them).
func preambleLine(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || reFileVar.MatchString(t) || reComment.MatchString(t)
}

// hasRequestLine reports whether a block holds a request, as the parser
// decides it: a line after the preamble.
func hasRequestLine(lines []string) bool {
	for _, line := range lines {
		if !preambleLine(line) {
			return true
		}
	}
	return false
}

// blockNamed reports whether a block's preamble carries `# @name name`.
func blockNamed(lines []string, name string) bool {
	for _, line := range lines {
		if !preambleLine(line) {
			return false // the request line: no more directives
		}
		t := strings.TrimSpace(line)
		m := reComment.FindStringSubmatch(t)
		if m == nil {
			continue
		}
		if d := reDirective.FindStringSubmatch(strings.TrimSpace(m[1])); d != nil && d[1] == "name" && strings.TrimSpace(d[2]) == name {
			return true
		}
	}
	return false
}
