// Package cli wires the apic commands together.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/spf13/cobra"

	"github.com/hungovercoders/apic/internal/demoapi"
	"github.com/hungovercoders/apic/internal/env"
	"github.com/hungovercoders/apic/internal/project"
	"github.com/hungovercoders/apic/internal/runner"
)

// Version is set at build time via -ldflags.
var Version = "dev"

type globals struct {
	dir         string
	env         string
	vars        []string
	json        bool
	noColor     bool
	timeout     time.Duration
	noSess      bool
	insecure    bool
	redact      bool
	cookies     bool
	proxy       string
	noProxy     bool
	resolve     []string
	cacert      string
	cert        string
	key         string
	openapi     string
	noOpenAPI   bool
	openapiBase string
}

// App holds the command tree and IO streams (swappable for tests).
type App struct {
	Root   *cobra.Command
	Stdout io.Writer
	Stderr io.Writer
	Stdin  io.Reader
	g      globals
	// redactSet records that --redact was typed, which settles the matter
	// over APIC_REDACT and apic.yaml.
	redactSet bool
}

// New builds the command tree.
func New() *App {
	a := &App{Stdout: os.Stdout, Stderr: os.Stderr, Stdin: os.Stdin}
	demoapi.Version = Version // GET /health on the demo API reports it
	root := &cobra.Command{
		Use:   "apic",
		Short: "Run .http request files from the terminal, CI, or an AI agent",
		Long: `apic is epic: it runs the plain .http files VS Code, JetBrains and Neovim
can send with one click, from any terminal, CI job or AI agent, with one
static binary. It adds environments, captured variables that persist between
runs, assertions, AWS and OAuth2 auth, Gherkin features, JSON output, curl
export, an MCP server and a terminal UI (apic ui).

Try it with nothing set up:  apic ui --demo

For AI agents: apic skill prints the briefing an agent should read before
working with a project (apic skill apic-design and apic-security brief it on
the API itself), apic skill install writes it into the project (--all the
three), and apic mcp serves the project as tools.

Exit codes: 0 ok · 1 assertion or capture failed · 2 usage/parse/missing variable · 3 network error`,
		Example: `  apic ui --demo                     # a fake API and a UI to poke it with, nothing to set up
  apic init                          # scaffold a project in the current directory
  apic run login                     # send one request, keep what it captures
  apic run smoke.http --json | jq    # a whole file as a flow, one JSON line per request
  apic test                          # run the .feature files against the same requests`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			a.redactSet = cmd.Flags().Changed("redact")
			if a.g.noColor || os.Getenv("NO_COLOR") != "" || a.g.json || !isTerminal(a.Stdout) {
				lipgloss.SetColorProfile(termenv.Ascii)
			}
		},
	}
	pf := root.PersistentFlags()
	pf.StringVarP(&a.g.dir, "dir", "C", ".", "project root holding .http files and env files")
	pf.StringVarP(&a.g.env, "env", "e", "", "environment from http-client.env.json (default from apic.yaml)")
	pf.StringArrayVar(&a.g.vars, "var", nil, "override a variable, name=value (repeatable)")
	pf.BoolVar(&a.g.json, "json", false, "machine-readable JSON output")
	pf.BoolVar(&a.g.noColor, "no-color", false, "disable colour (also honours NO_COLOR)")
	pf.DurationVar(&a.g.timeout, "timeout", 0, "request timeout (default 30s or apic.yaml)")
	pf.BoolVar(&a.g.noSess, "no-session", false, "do not read or write captured values in .apic/session.json")
	pf.BoolVar(&a.g.insecure, "insecure", false, "skip TLS certificate verification")
	pf.StringVar(&a.g.cacert, "cacert", "", "PEM file with certificates to trust in addition to the system roots")
	pf.StringVar(&a.g.cert, "cert", "", "PEM client certificate to present (mTLS)")
	pf.StringVar(&a.g.key, "key", "", "PEM private key for --cert (default: the --cert file)")
	pf.StringVar(&a.g.proxy, "proxy", "", "send requests through this proxy (http, https or socks5 URL); beats proxy: in apic.yaml and HTTP(S)_PROXY")
	pf.BoolVar(&a.g.noProxy, "no-proxy", false, "send requests directly, ignoring --proxy, apic.yaml and the environment")
	pf.StringArrayVar(&a.g.resolve, "resolve", nil, "connect to this address for a host and port, host:port:address, keeping the host in the URL and in the certificate check (repeatable)")
	pf.BoolVar(&a.g.cookies, "cookies", false, "keep a cookie jar per environment in .apic/cookies.json (or set cookies: true in apic.yaml)")
	pf.StringVar(&a.g.openapi, "openapi", "", "check every response against this OpenAPI 3 document: its status, content type and JSON body; beats the one apic.yaml names")
	pf.StringVar(&a.g.openapiBase, "openapi-base", "", "where the OpenAPI document's paths sit when the API is served under a prefix the document does not name: a URL or a path, {{variables}} allowed, such as '{{baseUrl}}'; beats openapiBase in apic.yaml")
	pf.BoolVar(&a.g.noOpenAPI, "no-openapi", false, "check responses against no OpenAPI document, even one apic.yaml names")
	pf.BoolVar(&a.g.redact, "redact", false, "mask all request headers, bodies, URL credentials, query values and captures in output (for CI logs); also APIC_REDACT=1, or redact: in apic.yaml")
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)

	root.AddCommand(a.runCmd(), a.uiCmd(), a.testCmd(), a.listCmd(), a.describeCmd(), a.envCmd(), a.sessionCmd(), a.historyCmd(), a.selectCmd(), a.curlCmd(), a.snippetCmd(),
		a.validateCmd(), a.fmtCmd(), a.importCmd(), a.initCmd(), a.skillCmd(), a.mcpCmd(), a.lspCmd(), a.demoCmd(), a.mockCmd(), a.trustCmd(), a.versionCmd())
	_ = root.RegisterFlagCompletionFunc("env", a.completeEnvs)
	codeArgumentErrors(root)
	a.Root = root
	return a
}

// codeArgumentErrors gives cobra's own errors, a bad flag value or the
// wrong number of arguments, the code of any other bad flag.
func codeArgumentErrors(c *cobra.Command) {
	c.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return runner.Usage(runner.CodeFlag, err.Error())
	})
	if args := c.Args; args != nil {
		c.Args = func(cmd *cobra.Command, a []string) error {
			if err := args(cmd, a); err != nil {
				return runner.Usage(runner.CodeFlag, err.Error())
			}
			return nil
		}
	}
	for _, sub := range c.Commands() {
		codeArgumentErrors(sub)
	}
}

// Main runs the CLI and returns the process exit code.
func Main(args []string) int {
	ctx, stop := signalContext(context.Background())
	defer stop()
	return New().Execute(ctx, args)
}

// signalContext is cancelled by the first interrupt (Ctrl-C) or SIGTERM,
// so a run in progress stops where it is, prints what it has, keeps the
// session and history of the requests that completed, and exits 3 with
// E305 rather than dying mid-write. Once that first signal has been taken,
// handling reverts to the default, so a second Ctrl-C ends the process at
// once if the shutdown itself hangs.
func signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ctx, stop
}

// Execute runs the command tree with args (excluding the program name).
func (a *App) Execute(ctx context.Context, args []string) int {
	if len(args) > 0 && args[0] == "--version" {
		// What most people type first; the command is `apic version`.
		args = append([]string{"version"}, args[1:]...)
	}
	a.Root.SetArgs(args)
	a.Root.SetOut(a.Stdout)
	a.Root.SetErr(a.Stderr)
	err := a.Root.ExecuteContext(ctx)
	if err == nil {
		return runner.ExitOK
	}
	var ec *exitError
	if errors.As(err, &ec) {
		if ec.msg != "" {
			fmt.Fprintln(a.Stderr, "error:", ec.msg)
		}
		return ec.code
	}
	if runner.CodeOf(err) == runner.CodeOther && strings.HasPrefix(err.Error(), "unknown command") {
		err = runner.Usage(runner.CodeFlag, err.Error())
		// cobra stops before parsing flags for a command it cannot find,
		// so --json has to be read from the arguments.
		a.g.json = a.g.json || slices.Contains(args, "--json")
	}
	code := runner.ExitCode(err)
	a.printError(err, code)
	return code
}

// printError writes an error to stderr: under --json as an object an
// agent can branch on, otherwise as a line, followed by the catalogue's
// hint (unless the message already names an apic command to run) and by
// the code and where the catalogue explains it. The extra lines are dim
// on a terminal and plain in a log, where they are read most.
func (a *App) printError(err error, exit int) {
	info := runner.Info(err)
	info.Exit = exit
	if a.g.json {
		enc := json.NewEncoder(a.Stderr)
		enc.SetEscapeHTML(false) // hints say <command>
		_ = enc.Encode(map[string]any{"error": info})
		return
	}
	fmt.Fprintln(a.Stderr, "error:", err)
	var lines []string
	if info.Hint != "" && !a.namesCommand(err.Error()) {
		lines = append(lines, "  hint: "+info.Hint)
	}
	lines = append(lines, fmt.Sprintf("  %s %s · see %s", info.Code, info.Title, info.URL))
	dim := isTerminal(a.Stderr)
	if !dim && info.Code != runner.CodeTerminal {
		// A pipe or a log is more often read by a script or an agent than
		// by a person, and --json serves those better; a hint it never
		// sees on a terminal costs a person nothing. Not for the one
		// error --json cannot help with: a command that needs a terminal
		// (apic ui) refuses --json too.
		lines = append(lines, `  --json prints this error as one {"error": {...}} object to branch on; see https://apic.sh/agents/#errors`)
	}
	for _, l := range lines {
		if dim {
			l = theme.Dim.Render(l)
		}
		fmt.Fprintln(a.Stderr, l)
	}
}

// namesCommand reports whether a message already tells the user which
// apic command to run ("run `apic list`"), as against merely mentioning
// apic ("apic does not send cleartext HTTP/2").
func (a *App) namesCommand(msg string) bool {
	for _, c := range a.Root.Commands() {
		if strings.Contains(msg, "apic "+c.Name()) {
			return true
		}
	}
	return false
}

// exitError carries an explicit exit code (e.g. failed assertions).
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func (a *App) loadProject() (*project.Project, error) {
	p, err := project.Load(a.g.dir)
	if err != nil {
		return nil, runner.Usage(runner.CodeProject, err.Error())
	}
	return p, nil
}

func (a *App) newRunner() (*runner.Runner, error) {
	p, err := a.loadProject()
	if err != nil {
		return nil, err
	}
	return a.runnerFor(p, nil)
}

// redacts settles whether output is redacted: --redact when it was typed
// (--redact=false included), else APIC_REDACT, else redact: in apic.yaml.
// An APIC_REDACT that is not 0 or false redacts, so a typo fails safe.
func (a *App) redacts(p *project.Project) bool {
	if a.redactSet {
		return a.g.redact
	}
	if v := strings.TrimSpace(os.Getenv(project.RedactEnv)); v != "" {
		return v != "0" && !strings.EqualFold(v, "false")
	}
	return p != nil && p.Config.Redacts(os.Getenv("CI"))
}

// runnerFor builds a runner on an already loaded project from the global
// flags; mod, when set, adjusts the options first.
func (a *App) runnerFor(p *project.Project, mod func(*runner.Options)) (*runner.Runner, error) {
	vars, err := a.varMap()
	if err != nil {
		return nil, err
	}
	runner.Version = Version
	a.g.redact = a.redacts(p)
	opts := runner.Options{Env: a.g.env, Vars: vars, NoSession: a.g.noSess, Timeout: a.g.timeout, Insecure: a.g.insecure, Redact: a.g.redact, Cookies: a.g.cookies, CACert: a.g.cacert, Cert: a.g.cert, Key: a.g.key, Proxy: a.g.proxy, NoProxy: a.g.noProxy, Resolve: a.g.resolve, OpenAPI: a.g.openapi, NoOpenAPI: a.g.noOpenAPI, OpenAPIBase: a.g.openapiBase}
	if mod != nil {
		mod(&opts)
	}
	r, err := runner.New(p, opts)
	if err != nil {
		return nil, err
	}
	// A browser sign-in (oauth2 grant=authorization_code) may start only
	// with a person present: a terminal on both sides and no --json.
	r.Interactive = !a.g.json && isTerminal(a.Stderr) && isTerminal(os.Stdin)
	return r, nil
}

func (a *App) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the apic version",
		Long:  "Print the version, the commit it was built from, the Go version and the\nplatform. apic --version does the same.",
		Example: `  apic version
  apic version --json | jq -r .version`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info := buildInfo()
			if a.g.json {
				return a.writeJSON(info)
			}
			fmt.Fprintf(a.Stdout, "apic %s %s\n", theme.Accent.Render(info.Version), theme.Dim.Render(fmt.Sprintf("· %s · %s %s/%s", info.Commit, info.Go, info.OS, info.Arch)))
			fmt.Fprintln(a.Stdout, theme.Dim.Render("apic is epic · https://apic.sh/"))
			return nil
		},
	}
}

// versionInfo is what `apic version --json` prints.
type versionInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date,omitempty"`
	Go      string `json:"go"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

func buildInfo() versionInfo {
	v := versionInfo{Version: Version, Commit: "unknown", Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if len(s.Value) > 7 {
					v.Commit = s.Value[:7]
				} else if s.Value != "" {
					v.Commit = s.Value
				}
			case "vcs.time":
				v.Date = s.Value
			case "vcs.modified":
				if s.Value == "true" {
					v.Commit += "-dirty"
				}
			}
		}
	}
	return v
}

// completeRequests offers request ids and .http files to shell completion.
func (a *App) completeRequests(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	p, err := project.Load(a.g.dir)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range p.Requests() {
		if strings.HasPrefix(r.ID(), toComplete) {
			out = append(out, r.ID()+"\t"+r.Method+" "+r.URL)
		}
		if !seen[r.File.Path] && strings.HasPrefix(r.File.Path, toComplete) {
			seen[r.File.Path] = true
			out = append(out, r.File.Path+"\tevery request in the file")
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// completeEnvs offers environment names to shell completion.
func (a *App) completeEnvs(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	envs, err := env.Load(a.g.dir)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, n := range envs.Names() {
		if strings.HasPrefix(n, toComplete) {
			out = append(out, n)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// varMap parses the repeatable --var flag.
func (a *App) varMap() (map[string]string, error) {
	vars := map[string]string{}
	for _, kv := range a.g.vars {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, runner.Usage(runner.CodeFlag, fmt.Sprintf("--var %q must be name=value", kv))
		}
		vars[k] = v
	}
	return vars, nil
}
