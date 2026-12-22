package runner

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/hungovercoders/apic/internal/assert"
	"github.com/hungovercoders/apic/internal/httpfile"
	"github.com/hungovercoders/apic/internal/openapi"
	"github.com/hungovercoders/apic/internal/project"
	"github.com/hungovercoders/apic/internal/template"
)

// ContractExpr is the first word of the assertion result that reports a
// response checked against the OpenAPI document: `openapi GET /todos/{id}`.
const ContractExpr = "openapi"

// loadContract reads the OpenAPI document responses are checked against:
// the one --openapi names, relative to the working directory, else
// apic.yaml's, relative to the project root and confined to it. Nil when
// there is none, or under --no-openapi.
func loadContract(p *project.Project, opts Options) (*openapi.Contract, error) {
	path, shown := opts.OpenAPI, opts.OpenAPI
	switch {
	case opts.NoOpenAPI:
		return nil, nil
	case path != "":
	case p.Config.OpenAPI != "":
		shown = p.Config.OpenAPI
		real, err := project.Confine(p.Root, p.Root, shown)
		if errors.Is(err, project.ErrOutsideRoot) {
			return nil, usagef(CodeOpenAPI, "apic.yaml: openapi %s: resolves outside the project root", shown)
		}
		if err != nil {
			return nil, usagef(CodeOpenAPI, "apic.yaml: openapi %s: %v", shown, err)
		}
		path = real
	default:
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // confined to the project root, or named on the command line
	if err != nil {
		return nil, usagef(CodeOpenAPI, "openapi %s: %v", shown, err)
	}
	c, err := openapi.NewContract(data)
	if err != nil {
		return nil, usagef(CodeOpenAPI, "openapi %s: %v", shown, err)
	}
	return c, nil
}

// conform checks the response against the OpenAPI document and reports it
// beside the request's own assertions, as `openapi GET /todos/{id}`. How
// the status or the content type departs is the result's error; how the
// body does is its actual value, since that may quote the body and is
// masked with the other values under Redact.
//
// A response whose path is not one of the document's is not reported:
// it may be a token endpoint, or another API. It is remembered on the
// result, for unchecked to warn of when nothing else was checked.
func (r *Runner) conform(result *Result, req *httpfile.Request, resp *http.Response, body []byte) {
	if r.contract == nil || resp.Request == nil {
		return
	}
	// The request that was answered: after a redirect, the last one.
	method, path := resp.Request.Method, resp.Request.URL.Path
	base, err := r.contractBase(req)
	if err != nil {
		result.OK = false
		result.Asserts = append(result.Asserts, assert.Result{Expr: ContractExpr + " " + method + " " + path, Error: err.Error()})
		return
	}
	f, checked := r.contract.Check(method, underBase(path, base), resp.StatusCode, resp.Header, body)
	if !checked {
		result.unmatched = method + " " + path
		return
	}
	r.conformed++
	ar := assert.Result{Expr: ContractExpr + " " + f.Operation, Pass: f.OK(), Error: f.Problem}
	if f.Problem == "" {
		ar.Actual = f.Body
	}
	if !ar.Pass {
		result.OK = false
	}
	result.Asserts = append(result.Asserts, ar)
}

// UncheckedPrefix starts the warning on a result whose response the
// OpenAPI document was not checked against, when no response of the run
// has been: a script can look for it.
const UncheckedPrefix = "openapi: not checked: "

// unchecked warns on a result whose response fell under no path of the
// OpenAPI document, while no response of this run has been checked
// against it: a check that checks nothing should not look like a pass.
// Once one has matched, a path outside the document is what it usually
// is, a token endpoint or another API, and is left alone.
func (r *Runner) unchecked(res *Result) {
	if res == nil || res.unmatched == "" || r.contract == nil || r.conformed > 0 {
		return
	}
	hint := "if the API is served under a prefix, name it with --openapi-base or openapiBase in apic.yaml"
	if r.contractBaseSpec() != "" {
		hint = "the path is not under the base given with --openapi-base or openapiBase, or is not one the document has"
	}
	// The path is part of the URL, so --redact masks in it what it masks
	// in the URL: a secret that went into the path.
	what := res.unmatched
	if res.Redact {
		for _, v := range res.Request.urlSecrets {
			for _, form := range []string{v, url.PathEscape(v)} {
				what = strings.ReplaceAll(what, form, Masked)
			}
		}
	}
	res.Warnings = append(res.Warnings, UncheckedPrefix+"no path of the document matches "+what+"; "+hint)
}

// contractBaseSpec is the base the document's paths sit under, as it
// was given: --openapi-base, else apic.yaml's openapiBase.
func (r *Runner) contractBaseSpec() string {
	if r.Opts.OpenAPIBase != "" {
		return r.Opts.OpenAPIBase
	}
	return r.Project.Config.OpenAPIBase
}

// contractBase is the path the document's paths sit under: the path of
// the base, once its {{variables}} are filled in for the request, or
// the base itself when it is a path. "" when there is none.
func (r *Runner) contractBase(req *httpfile.Request) (string, error) {
	spec := strings.TrimSpace(r.contractBaseSpec())
	if spec == "" {
		return "", nil
	}
	rendered, err := template.Render(spec, func(e string) (string, bool, error) { return r.resolveExpr(req, e) })
	if err != nil {
		return "", fmt.Errorf("the base %s cannot be used: %w", spec, err)
	}
	base := rendered
	if strings.Contains(rendered, "://") {
		u, err := url.Parse(rendered)
		if err != nil {
			return "", fmt.Errorf("the base %s is not a URL or a path", spec)
		}
		base = u.Path
	} else if !strings.HasPrefix(rendered, "/") {
		return "", fmt.Errorf("the base %s is not a URL or a path: a path starts with /", spec)
	}
	return strings.TrimRight(base, "/"), nil
}

// underBase is a request path as the document would write it: without
// the base, when it is under it. A path elsewhere is left as it is.
func underBase(path, base string) string {
	if base == "" {
		return path
	}
	rest, ok := strings.CutPrefix(path, base)
	if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
		return path
	}
	return rest
}
