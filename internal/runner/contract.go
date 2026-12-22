package runner

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/hungovercoders/apic/internal/assert"
	"github.com/hungovercoders/apic/internal/openapi"
	"github.com/hungovercoders/apic/internal/project"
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
// beside the request's own assertions, as `openapi GET /todos/{id}`. A
// response whose path is not one of the document's is not reported. How
// the status or the content type departs is the result's error; how the
// body does is its actual value, since that may quote the body and is
// masked with the other values under Redact.
func (r *Result) conform(c *openapi.Contract, resp *http.Response, body []byte) {
	if c == nil || resp.Request == nil {
		return
	}
	// The request that was answered: after a redirect, the last one.
	f, checked := c.Check(resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, resp.Header, body)
	if !checked {
		return
	}
	ar := assert.Result{Expr: ContractExpr + " " + f.Operation, Pass: f.OK(), Error: f.Problem}
	if f.Problem == "" {
		ar.Actual = f.Body
	}
	if !ar.Pass {
		r.OK = false
	}
	r.Asserts = append(r.Asserts, ar)
}
