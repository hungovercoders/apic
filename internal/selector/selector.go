// Package selector extracts values from an HTTP response using the small
// selector language shared by `# @capture` and `# @assert`:
//
//	status                 response status code
//	statusText             e.g. "OK"
//	header.<name>          first value of a response header (case-insensitive)
//	header.<name>.#        how many values it has; header.<name>[1] the second
//	cookie.<name>          value of a cookie the response set (Set-Cookie)
//	body                   raw body
//	body.sha256, body.md5  the body's hash, in lowercase hexadecimal
//	body.size              the body's length in bytes
//	body.$                 whole body as JSON
//	body.$.<path>          JSONPath: body.$.items[0].id, body.$..id,
//	                       body.$.items[?(@.done == true)].id, [-1], [1:3],
//	                       .# and .length; see path.go
//	body/<xpath>           XPath over an XML or HTML body: body//book[1]/title,
//	                       body.count(//book); see xpath.go
//	duration               round-trip time in milliseconds
//	certificate.<field>    the server's TLS certificate: subject, issuer,
//	                       notBefore, notAfter (RFC 3339) and daysLeft
package selector

import (
	"crypto/md5" //nolint:gosec // a checksum to compare with one the API publishes (Content-MD5, an ETag), not a defence
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Response is the subset of an HTTP response the selector language sees.
type Response struct {
	Status     int
	StatusText string
	Headers    http.Header
	Body       []byte
	Duration   time.Duration
	// Cert is the certificate the server presented, when the response
	// came over TLS: nil over plain HTTP and for a response read back
	// from the history.
	Cert *x509.Certificate

	// The body read as XML, once, for the XPath selectors.
	xmlDoc  *xmlNode
	xmlHTML bool
	xmlErr  error
}

// UnknownError is a selector that is none of the known forms (as opposed
// to a known form whose body path cannot be read).
type UnknownError struct{ Selector string }

func (e *UnknownError) Error() string {
	return fmt.Sprintf("unknown selector %q (expected status, statusText, header.<name>, cookie.<name>, body, body.sha256, body.md5, body.size, body.$.<path>, body/<xpath>, duration or certificate.<field>)", e.Selector)
}

// Kind is the JSON type of a selected value. Status, duration and counts
// are numbers; headers, cookies, statusText and the raw body are strings;
// a body path has the type of what it selects, and a set of matches is
// an array.
type Kind int

const (
	KindString Kind = iota
	KindNumber
	KindBool
	KindNull
	KindArray
	KindObject
)

func (k Kind) String() string {
	return [...]string{"string", "number", "boolean", "null", "array", "object"}[k]
}

// Value is a selected value: its text as captures and assertions see it
// (a string unquoted, anything else as JSON), and its type.
type Value struct {
	Text string
	Kind Kind
}

// Select evaluates sel against resp. ok=false means the selector was valid
// but nothing was there (missing header or JSON path).
func Select(resp *Response, sel string) (value string, ok bool, err error) {
	v, ok, err := SelectValue(resp, sel)
	return v.Text, ok, err
}

// SelectValue is Select with the value's JSON type, for type checks.
func SelectValue(resp *Response, sel string) (Value, bool, error) {
	sel = strings.TrimSpace(sel)
	switch {
	case sel == "status":
		return Value{strconv.Itoa(resp.Status), KindNumber}, true, nil
	case sel == "statusText":
		return Value{resp.StatusText, KindString}, true, nil
	case sel == "duration":
		return Value{strconv.FormatInt(resp.Duration.Milliseconds(), 10), KindNumber}, true, nil
	case sel == "body":
		return Value{string(resp.Body), KindString}, true, nil
	case sel == "body.sha256":
		sum := sha256.Sum256(resp.Body)
		return Value{hex.EncodeToString(sum[:]), KindString}, true, nil
	case sel == "body.md5":
		sum := md5.Sum(resp.Body) //nolint:gosec // see the import
		return Value{hex.EncodeToString(sum[:]), KindString}, true, nil
	case sel == "body.size":
		return Value{strconv.Itoa(len(resp.Body)), KindNumber}, true, nil
	case isXPath(sel):
		return xpath(resp, sel)
	case strings.HasPrefix(sel, "certificate."):
		return certificate(resp.Cert, sel[len("certificate."):], time.Now())
	case strings.HasPrefix(sel, "header.") || strings.HasPrefix(sel, "headers."):
		return header(resp, sel)
	case strings.HasPrefix(sel, "cookie."):
		name := sel[len("cookie."):]
		if name == "" {
			return Value{}, false, fmt.Errorf("cookie selector needs a name")
		}
		for _, c := range (&http.Response{Header: resp.Headers}).Cookies() {
			if c.Name == name {
				return Value{c.Value, KindString}, true, nil
			}
		}
		return Value{}, false, nil
	case sel == "body.$" || strings.HasPrefix(sel, "body.$.") || strings.HasPrefix(sel, "body.$["):
		return bodyPath(resp, sel)
	}
	return Value{}, false, &UnknownError{Selector: sel}
}

// Check parses a selector without a response, so validate reports a bad
// one before anything is sent. The error names what could not be read.
func Check(sel string) error {
	sel = strings.TrimSpace(sel)
	switch {
	case sel == "status", sel == "statusText", sel == "duration", sel == "body", sel == "body.sha256", sel == "body.md5", sel == "body.size":
		return nil
	case isXPath(sel):
		_, err := ParseXPath(sel)
		return err
	case strings.HasPrefix(sel, "certificate."):
		_, _, err := certificate(nil, sel[len("certificate."):], time.Time{})
		return err
	case strings.HasPrefix(sel, "header.") || strings.HasPrefix(sel, "headers."):
		_, err := parseHeader(sel)
		return err
	case strings.HasPrefix(sel, "cookie."):
		if sel == "cookie." {
			return fmt.Errorf("cookie selector needs a name")
		}
		return nil
	case sel == "body.$" || strings.HasPrefix(sel, "body.$.") || strings.HasPrefix(sel, "body.$["):
		_, err := ParsePath(sel[len("body.$"):])
		return err
	}
	return &UnknownError{Selector: sel}
}

func valueOf(r gjson.Result) Value {
	switch r.Type {
	case gjson.String:
		return Value{r.Str, KindString}
	case gjson.Number:
		return Value{r.Raw, KindNumber}
	case gjson.True, gjson.False:
		return Value{r.Raw, KindBool}
	case gjson.Null:
		return Value{r.Raw, KindNull}
	}
	if r.IsArray() {
		return Value{r.Raw, KindArray}
	}
	return Value{r.Raw, KindObject}
}

type headerSel struct {
	name  string
	count bool
	index *int
}

var reHeaderIndex = regexp.MustCompile(`^(.+)\[(-?\d+)\]$`)

// parseHeader reads `header.<name>`, `header.<name>.#` (how many values)
// and `header.<name>[n]` (the n-th, negative from the end). A header name
// may itself contain dots, so only those two suffixes are special.
func parseHeader(sel string) (headerSel, error) {
	name := sel[strings.Index(sel, ".")+1:]
	var h headerSel
	switch {
	case strings.HasSuffix(name, ".#"):
		h.name, h.count = strings.TrimSuffix(name, ".#"), true
	case reHeaderIndex.MatchString(name):
		m := reHeaderIndex.FindStringSubmatch(name)
		n, _ := strconv.Atoi(m[2])
		h.name, h.index = m[1], &n
	default:
		h.name = name
	}
	if h.name == "" {
		return h, fmt.Errorf("header selector needs a name")
	}
	if strings.ContainsAny(h.name, "[]") {
		return h, fmt.Errorf("unsupported header selector %q: use header.<name>, header.<name>.# or header.<name>[n]", sel)
	}
	return h, nil
}

// certificate reads a field of the server's certificate. It reports
// what the server presented; whether to trust it was the TLS
// handshake's decision, made before any selector ran. ok is false when
// there is no certificate: the response did not come over TLS.
func certificate(cert *x509.Certificate, field string, now time.Time) (Value, bool, error) {
	var value func() Value
	switch field {
	case "subject":
		value = func() Value { return Value{cert.Subject.String(), KindString} }
	case "issuer":
		value = func() Value { return Value{cert.Issuer.String(), KindString} }
	case "notBefore":
		value = func() Value { return Value{cert.NotBefore.UTC().Format(time.RFC3339), KindString} }
	case "notAfter":
		value = func() Value { return Value{cert.NotAfter.UTC().Format(time.RFC3339), KindString} }
	case "daysLeft":
		// Whole days until it expires, rounded down: negative once it has.
		value = func() Value {
			days := int(cert.NotAfter.Sub(now).Hours() / 24)
			if cert.NotAfter.Before(now) {
				days--
			}
			return Value{strconv.Itoa(days), KindNumber}
		}
	default:
		return Value{}, false, fmt.Errorf("unknown certificate field %q (expected subject, issuer, notBefore, notAfter or daysLeft)", field)
	}
	if cert == nil {
		return Value{}, false, nil
	}
	return value(), true, nil
}

// header reads header.<name>, its count and its n-th value.
func header(resp *Response, sel string) (Value, bool, error) {
	h, err := parseHeader(sel)
	if err != nil {
		return Value{}, false, err
	}
	v := resp.Headers.Values(h.name)
	switch {
	case h.count:
		return Value{strconv.Itoa(len(v)), KindNumber}, true, nil
	case h.index != nil:
		i := *h.index
		if i < 0 {
			i += len(v)
		}
		if i < 0 || i >= len(v) {
			return Value{}, false, nil
		}
		return Value{v[i], KindString}, true, nil
	case len(v) == 0:
		return Value{}, false, nil
	}
	return Value{v[0], KindString}, true, nil
}

// bodyPath reads body.$ and a path under it.
func bodyPath(resp *Response, sel string) (Value, bool, error) {
	path, err := ParsePath(sel[len("body.$"):])
	if err != nil {
		return Value{}, false, err
	}
	if !gjson.ValidBytes(resp.Body) {
		return Value{}, false, fmt.Errorf("body is not valid JSON")
	}
	nodes, count, many := path.Eval(gjson.ParseBytes(resp.Body))
	switch {
	case count != nil:
		return Value{strconv.Itoa(*count), KindNumber}, true, nil
	case len(nodes) == 0:
		return Value{}, false, nil
	case many:
		raws := make([]string, len(nodes))
		for i, n := range nodes {
			raws[i] = n.Raw
		}
		return Value{"[" + strings.Join(raws, ",") + "]", KindArray}, true, nil
	}
	return valueOf(nodes[0]), true, nil
}
