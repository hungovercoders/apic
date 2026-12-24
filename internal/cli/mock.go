package cli

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/hungovercoders/apic/internal/openapi"
	"github.com/hungovercoders/apic/internal/runner"
)

func (a *App) mockCmd() *cobra.Command {
	var (
		port       int
		noValidate bool
		dynamic    bool
		seed       uint64
	)
	cmd := &cobra.Command{
		Use:   "mock <openapi.yaml|openapi.json>",
		Short: "Serve an OpenAPI 3 document as a mock API, so requests can run before the backend exists",
		Long: `mock reads an OpenAPI 3 document and serves every operation in it with the
response the document declares: the first 2xx (else default, else the first),
a body from its example or built from its schema, and its headers. It keeps
no state: it is the document read back, so the requests apic import wrote
from the same document run green against it before the API exists.

It holds each request to the document before answering: its path, query,
header and cookie parameters, its body's content type and JSON schema, and
that an operation with security was sent the credentials it names (that
they are there, not that they are good ones). A request that departs is
refused with 401 when
credentials are missing, else the 400 or 422 the operation documents (400
when it documents neither), and a JSON body listing what broke. With
--no-validate it answers whatever it is sent.

A Prefer header line on a request picks another documented response:
Prefer: code=404 serves that response (its class, or default, when the exact
code is not declared), and Prefer: example=name one of a media type's named
examples. A choice the document does not offer is a 406 with the reason.

With --dynamic a JSON response's body is made up from its schema on each
request instead: optional properties come and go, lists change length, each
enum value and each oneOf branch turns up, and numbers and strings keep to
their limits and reach them. Every body is checked against the schema
before it is sent, and the example is served where none can be made.
Prefer: dynamic=true asks for one request what --dynamic gives them all,
and Prefer: dynamic=false asks for the example back. The values are made
up, not lifelike. --seed repeats a run: the same seed gives a route's nth
dynamic request the same body.

The paths are served as written and, when the first server URL has a path
such as /v1, under that prefix too. The server listens on localhost only.`,
		Example: `  apic mock openapi.yaml                       # terminal 1
  apic import openapi.yaml -o api              # terminal 2: the requests it describes
  apic run list-pets -C api --var baseUrl=http://localhost:8090
  apic mock openapi.yaml --no-validate         # answer whatever is sent
  apic mock openapi.yaml --dynamic             # a different body each time, made from the schema
  apic mock openapi.yaml --dynamic --seed 42   # the same bodies as the last run with that seed`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := os.ReadFile(args[0]) //nolint:gosec // the OpenAPI document the user named on the command line
			if err != nil {
				return runner.Usage(runner.CodeFile, err.Error())
			}
			m, err := openapi.NewMock(data)
			if err != nil {
				return runner.Usagef(runner.CodeMock, "%s: %v", args[0], err)
			}
			m.Validate = !noValidate
			if !cmd.Flags().Changed("seed") {
				seed = randomSeed()
			}
			m.Dynamic, m.Seed = dynamic, seed
			ln, err := listenLocal(port)
			if err != nil {
				return err
			}
			defer func() { _ = ln.Close() }()
			url := fmt.Sprintf("http://localhost:%d", port)
			if a.g.json {
				if err := a.writeJSON(struct {
					Spec      string          `json:"spec"`
					URL       string          `json:"url"`
					Routes    []openapi.Route `json:"routes"`
					Skipped   []string        `json:"skipped,omitempty"`
					Listening bool            `json:"listening"`
					Validate  bool            `json:"validate"`
					Dynamic   bool            `json:"dynamic"`
					Seed      uint64          `json:"seed"`
				}{Spec: args[0], URL: url, Routes: m.Routes, Skipped: m.Skipped, Listening: true, Validate: !noValidate, Dynamic: dynamic, Seed: seed}); err != nil {
					return err
				}
			} else {
				checking := ""
				if noValidate {
					checking = " · not validating requests"
				}
				if dynamic {
					checking += fmt.Sprintf(" · dynamic responses, seed %d", seed)
				}
				fmt.Fprintf(a.Stdout, "mock api listening on %s · %s from %s%s\n", url, plural(len(m.Routes), "route"), args[0], checking)
				tw := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
				for _, r := range m.Routes {
					fmt.Fprintf(tw, "  %s\t%s\t%d\n", r.Method, r.Path, r.Status)
				}
				_ = tw.Flush()
				for _, s := range m.Skipped {
					fmt.Fprintf(a.Stdout, "skipped %s\n", s)
				}
				fmt.Fprintf(a.Stdout, "try: apic run <request> --var baseUrl=%s\n", url)
			}
			return serveLocal(cmd.Context(), ln, m)
		},
	}
	cmd.Flags().IntVar(&port, "port", 8090, "port to serve the mock API on")
	cmd.Flags().BoolVar(&noValidate, "no-validate", false, "answer whatever is sent, rather than refuse a request the document does not allow with a 4xx saying what broke")
	cmd.Flags().BoolVar(&dynamic, "dynamic", false, "answer with a body made up from the response's schema, a different one each time, rather than its example")
	cmd.Flags().Uint64Var(&seed, "seed", 0, "what dynamic bodies are made from: the same seed gives a route's nth dynamic request the same body (default: a new one each start)")
	return cmd
}

// randomSeed is a seed short enough to read off a terminal and type back.
func randomSeed() uint64 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 1
	}
	return uint64(binary.BigEndian.Uint32(b[:]))
}
