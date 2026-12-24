package selector

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// A small part of XPath 1.0 over an XML or HTML body, for the APIs that
// do not answer in JSON:
//
//	body/catalog/book[2]/title      a path from the root
//	body//book/@id                  // is any depth; @id an attribute
//	body//book[@lang='en']/title    predicates: [n], [last()], [@a],
//	body//book[title='Dune']/price    [@a='v'], [child='v'], [text()='v']
//	body//title/text()              an element's own text
//	body.count(//book)              how many nodes a path selects
//
// A path's value is the text of the first node it selects, as XPath's
// string() gives it, with the space around it trimmed. There are no
// axes, functions or operators beyond these: a check that needs them
// belongs in a script around `apic run --json`.
//
// The document is read by encoding/xml, which does not read a DTD: an
// entity a document declares is never expanded, so there is nothing for
// a hostile response to blow up. Depth and size are bounded below.

const (
	maxXMLDepth = 256
	maxXMLNodes = 200_000
)

type xmlNode struct {
	name     string // local name; empty for the document
	attrs    []xml.Attr
	children []*xmlNode
	text     string // the element's own character data, in order
	parent   *xmlNode
}

// stringValue is the text of the node and everything under it.
func (n *xmlNode) stringValue(b *strings.Builder, own bool) {
	if own {
		b.WriteString(n.text)
		return
	}
	// Own text and children are kept apart, so text between children is
	// written first: enough for a value, not for mixed content's order.
	b.WriteString(n.text)
	for _, c := range n.children {
		c.stringValue(b, false)
	}
}

// parseXML reads a body as XML, or as HTML when it is not well formed:
// HTML's void elements (<br>, <input>, <meta>), unquoted attributes and
// named entities are accepted, and names compare in lower case. It is
// not a browser's parser: an element whose end tag HTML lets a page
// leave out, <li> or <p>, stays open and holds what follows it.
func parseXML(body []byte) (*xmlNode, bool, error) {
	doc, err := readXML(body, false)
	if err == nil {
		return doc, false, nil
	}
	if errors.Is(err, errXMLTooBig) {
		return nil, false, err
	}
	if doc, htmlErr := readXML(body, true); htmlErr == nil {
		return doc, true, nil
	}
	return nil, false, fmt.Errorf("body is not XML or HTML apic can read: %w", err)
}

var errXMLTooBig = errors.New("the document is too deep or too large")

func readXML(body []byte, html bool) (*xmlNode, error) {
	d := xml.NewDecoder(bytes.NewReader(body))
	if html {
		d.Strict = false
		d.AutoClose = xml.HTMLAutoClose
		d.Entity = xml.HTMLEntity
	}
	// A document says its own encoding; only UTF-8 and its subset are
	// read, and anything else is an error and not a guess.
	d.CharsetReader = func(charset string, r io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "utf-8", "utf8", "us-ascii", "ascii":
			return r, nil
		}
		return nil, fmt.Errorf("the document is in %s; only UTF-8 is read", charset)
	}
	root := &xmlNode{}
	cur, depth, nodes := root, 0, 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			nodes++
			if depth > maxXMLDepth || nodes > maxXMLNodes {
				return nil, errXMLTooBig
			}
			n := &xmlNode{name: t.Name.Local, attrs: t.Attr, parent: cur}
			if html {
				n.name = strings.ToLower(n.name)
			}
			cur.children = append(cur.children, n)
			cur = n
		case xml.EndElement:
			if cur.parent != nil {
				cur = cur.parent
				depth--
			}
		case xml.CharData:
			cur.text += string(t)
		}
	}
	if len(root.children) == 0 {
		return nil, errors.New("no element in it")
	}
	return root, nil
}

type xpathStep struct {
	deep  bool   // reached through //: any depth
	name  string // element name, or * for any; empty for @attr and text()
	attr  string // @attr as the last step
	text  bool   // text() as the last step
	preds []xpathPred
}

type xpathPred struct {
	index int    // [n], from 1; 0 when not an index
	last  bool   // [last()]
	attr  string // [@a] or [@a='v']
	child string // [child='v']
	text  bool   // [text()='v']
	value string
	equal bool // has ='v'
}

// XPath is a parsed path.
type XPath struct {
	steps []xpathStep
	count bool
}

// isXPath reports whether a selector is an XPath over the body.
func isXPath(sel string) bool {
	return strings.HasPrefix(sel, "body/") || strings.HasPrefix(sel, "body.count(")
}

// ParseXPath reads the selector's path: what follows `body`, or what is
// inside `body.count( )`.
func ParseXPath(sel string) (*XPath, error) {
	x := &XPath{}
	expr := strings.TrimPrefix(sel, "body")
	if strings.HasPrefix(expr, ".count(") {
		if !strings.HasSuffix(expr, ")") {
			return nil, errors.New("body.count( needs a closing )")
		}
		x.count = true
		expr = strings.TrimSuffix(strings.TrimPrefix(expr, ".count("), ")")
	}
	if !strings.HasPrefix(expr, "/") {
		return nil, fmt.Errorf("XPath %q: a path starts with / or //", expr)
	}
	for expr != "" {
		step := xpathStep{}
		switch {
		case strings.HasPrefix(expr, "//"):
			step.deep, expr = true, expr[2:]
		case strings.HasPrefix(expr, "/"):
			expr = expr[1:]
		default:
			return nil, fmt.Errorf("XPath: expected / before %q", expr)
		}
		rest, err := step.parse(expr)
		if err != nil {
			return nil, err
		}
		if (step.attr != "" || step.text) && rest != "" {
			return nil, errors.New("XPath: @attribute and text() end a path")
		}
		x.steps = append(x.steps, step)
		expr = rest
	}
	return x, nil
}

// parse reads one step from the start of expr and returns what follows.
func (s *xpathStep) parse(expr string) (string, error) {
	end := strings.IndexAny(expr, "/[")
	if end < 0 {
		end = len(expr)
	}
	name := expr[:end]
	expr = expr[end:]
	switch {
	case name == "":
		return "", errors.New("XPath: a step has no name (a path cannot end in /)")
	case name == "text()":
		s.text = true
	case strings.HasPrefix(name, "@"):
		s.attr = localName(name[1:])
	case name == "." || name == ".." || strings.Contains(name, "::") || strings.ContainsAny(name, "()|=<>+ "):
		return "", fmt.Errorf("XPath: %q is not supported (paths, *, @attribute, text() and the predicates [n], [last()], [@a], [@a='v'], [child='v'], [text()='v'])", name)
	default:
		s.name = localName(name)
	}
	if s.name == "" && s.attr == "" && !s.text {
		return "", fmt.Errorf("XPath: %q is not a name", name)
	}
	for strings.HasPrefix(expr, "[") {
		end := closingBracket(expr)
		if end < 0 {
			return "", errors.New("XPath: a [ is not closed")
		}
		p, err := parsePred(strings.TrimSpace(expr[1:end]))
		if err != nil {
			return "", err
		}
		s.preds = append(s.preds, p)
		expr = expr[end+1:]
	}
	return expr, nil
}

// localName drops a namespace prefix: elements are matched by local
// name, whatever prefix the document or the path uses.
func localName(name string) string {
	if i := strings.LastIndex(name, ":"); i >= 0 {
		return name[i+1:]
	}
	return name
}

func parsePred(p string) (xpathPred, error) {
	if n, err := strconv.Atoi(p); err == nil {
		if n < 1 {
			return xpathPred{}, errors.New("XPath: positions count from 1")
		}
		return xpathPred{index: n}, nil
	}
	if p == "last()" {
		return xpathPred{last: true}, nil
	}
	left, right, equal := strings.Cut(p, "=")
	left = strings.TrimSpace(left)
	pred := xpathPred{equal: equal}
	if equal {
		right = strings.TrimSpace(right)
		if len(right) < 2 || (right[0] != '\'' && right[0] != '"') || right[len(right)-1] != right[0] {
			return xpathPred{}, fmt.Errorf("XPath: [%s] compares with a quoted value, e.g. [@id='b1']", p)
		}
		pred.value = right[1 : len(right)-1]
	}
	switch {
	case strings.HasPrefix(left, "@") && len(left) > 1:
		pred.attr = localName(left[1:])
	case left == "text()" && equal:
		pred.text = true
	case equal && left != "" && !strings.ContainsAny(left, "()/@[]<>! "):
		pred.child = localName(left)
	default:
		return xpathPred{}, fmt.Errorf("XPath: the predicate [%s] is not supported ([n], [last()], [@a], [@a='v'], [child='v'], [text()='v'])", p)
	}
	return pred, nil
}

// match is one result of a path: an element, or a string from an
// attribute or text().
type xpathMatch struct {
	node  *xmlNode
	value string
	leaf  bool // value holds the result
}

func (x *XPath) eval(doc *xmlNode, html bool) []xpathMatch {
	current := []*xmlNode{doc}
	for i, step := range x.steps {
		last := i == len(x.steps)-1
		var next []*xmlNode
		var leaves []xpathMatch
		for _, n := range current {
			candidates := []*xmlNode{n}
			if step.deep {
				candidates = descendantsAndSelf(n)
			}
			for _, c := range candidates {
				switch {
				case step.attr != "":
					if v, ok := attrOf(c, step.attr, html); ok {
						leaves = append(leaves, xpathMatch{value: v, leaf: true})
					}
				case step.text:
					if strings.TrimSpace(c.text) != "" {
						leaves = append(leaves, xpathMatch{value: c.text, leaf: true})
					}
				default:
					next = append(next, step.children(c, html)...)
				}
			}
		}
		if last && (step.attr != "" || step.text) {
			return leaves
		}
		current = dedupe(next)
	}
	out := make([]xpathMatch, len(current))
	for i, n := range current {
		out[i] = xpathMatch{node: n}
	}
	return out
}

// children is the children of n the step selects, after its predicates.
// A position counts among the children of one parent, as in XPath.
func (s *xpathStep) children(n *xmlNode, html bool) []*xmlNode {
	name := s.name
	if html {
		name = strings.ToLower(name)
	}
	var set []*xmlNode
	for _, c := range n.children {
		if name == "*" || c.name == name {
			set = append(set, c)
		}
	}
	for _, p := range s.preds {
		set = p.filter(set, html)
	}
	return set
}

func (p xpathPred) filter(set []*xmlNode, html bool) []*xmlNode {
	switch {
	case p.index > 0:
		if p.index > len(set) {
			return nil
		}
		return set[p.index-1 : p.index]
	case p.last:
		if len(set) == 0 {
			return nil
		}
		return set[len(set)-1:]
	}
	var out []*xmlNode
	for _, n := range set {
		if p.holds(n, html) {
			out = append(out, n)
		}
	}
	return out
}

func (p xpathPred) holds(n *xmlNode, html bool) bool {
	switch {
	case p.attr != "":
		v, ok := attrOf(n, p.attr, html)
		return ok && (!p.equal || v == p.value)
	case p.text:
		return strings.TrimSpace(n.text) == p.value
	}
	child := p.child
	if html {
		child = strings.ToLower(child)
	}
	for _, c := range n.children {
		if c.name == child && text(c, false) == p.value {
			return true
		}
	}
	return false
}

func attrOf(n *xmlNode, name string, html bool) (string, bool) {
	for _, a := range n.attrs {
		if a.Name.Local == name || (html && strings.EqualFold(a.Name.Local, name)) {
			return a.Value, true
		}
	}
	return "", false
}

func descendantsAndSelf(n *xmlNode) []*xmlNode {
	out := []*xmlNode{n}
	for i := 0; i < len(out); i++ {
		out = append(out, out[i].children...)
	}
	return out
}

// dedupe drops a node reached twice, which // under // does, keeping
// the first.
func dedupe(nodes []*xmlNode) []*xmlNode {
	seen := make(map[*xmlNode]bool, len(nodes))
	out := nodes[:0]
	for _, n := range nodes {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func text(n *xmlNode, own bool) string {
	var b strings.Builder
	n.stringValue(&b, own)
	return strings.TrimSpace(b.String())
}

// xpath evaluates an XPath selector against the body.
func xpath(resp *Response, sel string) (Value, bool, error) {
	x, err := ParseXPath(sel)
	if err != nil {
		return Value{}, false, err
	}
	if resp.xmlDoc == nil && resp.xmlErr == nil {
		resp.xmlDoc, resp.xmlHTML, resp.xmlErr = parseXML(resp.Body)
	}
	if resp.xmlErr != nil {
		return Value{}, false, resp.xmlErr
	}
	matches := x.eval(resp.xmlDoc, resp.xmlHTML)
	switch {
	case x.count:
		return Value{strconv.Itoa(len(matches)), KindNumber}, true, nil
	case len(matches) == 0:
		return Value{}, false, nil
	case matches[0].leaf:
		return Value{strings.TrimSpace(matches[0].value), KindString}, true, nil
	}
	return Value{text(matches[0].node, false), KindString}, true, nil
}
