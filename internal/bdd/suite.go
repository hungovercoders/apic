package bdd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	gherkin "github.com/cucumber/gherkin/go/v42"
	"github.com/cucumber/godog"

	"github.com/hungovercoders/apic/internal/runner"
)

// Exit codes from Run, aligned with the rest of apic.
const (
	ExitPassed    = runner.ExitOK
	ExitFailed    = runner.ExitAssert
	ExitUsage     = runner.ExitUsage
	ExitTransport = runner.ExitTransport
)

// Formats lists the accepted --format values.
var Formats = []string{"pretty", "progress", "cucumber", "junit"}

// Options controls one run.
type Options struct {
	Config
	Paths         []string        // feature files or directories; relative paths resolve against the project root
	Features      []godog.Feature // in-memory features (tests and MCP); used when Paths is empty
	Format        string          // one of Formats; default pretty
	Output        io.Writer       // report destination; default os.Stdout
	Tags          string          // godog tag expression, e.g. "@smoke && ~@slow"
	StopOnFailure bool
	NoColors      bool
}

// Run executes the features and returns an exit code. err carries the
// typed failure when the run ended on a usage problem (exit 2: no features,
// bad phrase, unknown environment, unknown request, missing variable) or a
// transport problem (exit 3); assertion failures are reported by code only.
func Run(ctx context.Context, opts Options) (int, error) {
	if opts.Format == "" {
		opts.Format = "pretty"
	}
	valid := false
	for _, f := range Formats {
		if f == opts.Format {
			valid = true
		}
	}
	if !valid {
		return ExitUsage, fmt.Errorf("unknown format %q (one of pretty, progress, cucumber, junit)", opts.Format)
	}
	if opts.Output == nil {
		opts.Output = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	paths, err := opts.resolvePaths()
	if err != nil {
		return ExitUsage, err
	}
	// Fail early on unknown environments and bad phrases instead of per scenario.
	if _, err := opts.newScenario(opts.Env); err != nil {
		return ExitUsage, err
	}
	phrases, err := compilePhrases(opts.Project)
	if err != nil {
		return ExitUsage, err
	}
	if err := checkTags(opts.Tags); err != nil {
		return ExitUsage, err
	}
	if err := checkGherkin(opts); err != nil {
		return ExitUsage, err
	}
	output := opts.Output
	var masker *maskWriter
	if opts.Redact {
		// The whole report is held back until the run completes, so values
		// captured late in the run are masked in lines written earlier.
		// The cucumber report is JSON: only its string values are masked so a
		// numeric-looking secret cannot break the structure.
		masker = &maskWriter{w: opts.Output, cfg: &opts.Config, format: opts.Format}
		output = masker
	}
	var defs *defLocWriter
	if opts.Format == "pretty" || opts.Format == "" {
		// godog ends every step line with the Go function that implements
		// it, which says nothing to someone reading a feature run.
		defs = &defLocWriter{w: output}
		output = defs
	}
	// Stop-on-failure is handled by the hooks: godog's own option aborts the
	// run before later scenarios have results, which breaks its formatters.
	opts.stopOnFailure = opts.StopOnFailure
	suite := godog.TestSuite{
		Name: "apic",
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			sc.Before(opts.before)
			sc.After(opts.after)
			registerSteps(sc)
			registerPhrases(sc, phrases)
		},
		Options: &godog.Options{
			Format:          opts.Format,
			Output:          output,
			Paths:           paths,
			FeatureContents: opts.Features,
			Tags:            opts.Tags,
			Strict:          true,
			NoColors:        opts.NoColors,
			Concurrency:     1,
			DefaultContext:  ctx,
		},
	}
	code := suite.Run()
	opts.warnUnchecked()
	if defs != nil {
		if err := defs.flush(); err != nil {
			return ExitUsage, err
		}
	}
	if masker != nil {
		if err := masker.flush(); err != nil {
			return ExitUsage, err
		}
	}
	// Typed step errors keep the CLI's exit-code contract: definition
	// problems are 2, unreachable servers are 3, assertion failures are 1.
	if opts.usageErr != nil {
		return ExitUsage, opts.usageErr
	}
	if opts.transportErr != nil {
		return ExitTransport, opts.transportErr
	}
	switch code {
	case 0:
		return ExitPassed, nil
	case 1:
		return ExitFailed, nil
	default:
		return ExitUsage, fmt.Errorf("could not run features (check the paths and the report above)")
	}
}

// maskWriter hides registered secret values in whatever the formatter
// writes (step text, tables, doc strings, error messages). Secrets are
// discovered while the run progresses (captures), so the report is
// buffered and masked once at flush rather than streamed.
type maskWriter struct {
	w      io.Writer
	cfg    *Config
	buf    bytes.Buffer
	format string // cucumber and junit are masked structurally
}

// Write buffers p; nothing reaches the destination before flush.
func (m *maskWriter) Write(p []byte) (int, error) {
	return m.buf.Write(p)
}

// flush writes the masked report.
func (m *maskWriter) flush() error {
	if m.buf.Len() == 0 {
		return nil
	}
	defer m.buf.Reset()
	// Structured reports are masked value by value so a secret that
	// happens to equal a status, element or attribute name cannot change
	// the report's meaning; plain-text substitution is the fallback.
	var structured func([]byte) ([]byte, error)
	switch m.format {
	case "cucumber":
		structured = m.cfg.maskJSON
	case "junit":
		structured = m.cfg.maskXML
	}
	if structured != nil {
		if out, err := structured(m.buf.Bytes()); err == nil {
			_, werr := m.w.Write(out)
			return werr
		}
	}
	_, err := io.WriteString(m.w, m.cfg.mask(m.buf.String()))
	return err
}

// reDefLoc is the step-definition comment godog's pretty formatter puts
// after a step: padding, then `# file.go:12 -> pkg.func`, coloured or not.
var reDefLoc = regexp.MustCompile(`[ \t]*(?:\x1b\[[0-9;]*m)?# [^\s:]+\.go:\d+ -> [^\x1b\n]*(?:\x1b\[[0-9;]*m)?$`)

// defLocWriter drops that comment from each line it passes on.
type defLocWriter struct {
	w   io.Writer
	buf bytes.Buffer
}

// Write passes on every complete line of p, keeping a partial last line
// for the next call.
func (d *defLocWriter) Write(p []byte) (int, error) {
	d.buf.Write(p)
	for {
		i := bytes.IndexByte(d.buf.Bytes(), '\n')
		if i < 0 {
			return len(p), nil
		}
		line := d.buf.Next(i + 1)
		line = append(reDefLoc.ReplaceAll(line[:i], nil), '\n')
		if _, err := d.w.Write(line); err != nil {
			return len(p), err
		}
	}
}

// flush writes a last line that had no newline.
func (d *defLocWriter) flush() error {
	if d.buf.Len() == 0 {
		return nil
	}
	_, err := d.w.Write(reDefLoc.ReplaceAll(d.buf.Bytes(), nil))
	d.buf.Reset()
	return err
}

// RunSummary runs with the cucumber formatter into memory and returns the
// parsed summary plus the raw report. Used by MCP and tests. When a usage
// or transport error ends the run, the summary of what ran is still
// returned alongside the error whenever a report was produced.
func RunSummary(ctx context.Context, opts Options) (*Summary, []byte, int, error) {
	var buf bytes.Buffer
	opts.Format = "cucumber"
	opts.Output = &buf
	opts.NoColors = true
	code, err := Run(ctx, opts)
	if buf.Len() == 0 {
		return nil, nil, code, err
	}
	sum, perr := Summarize(buf.Bytes())
	if perr != nil {
		if err != nil {
			return nil, buf.Bytes(), code, err
		}
		return nil, buf.Bytes(), code, perr
	}
	// A typed step error (exit 2 or 3) still comes with the report of what ran.
	return sum, buf.Bytes(), code, err
}

func (o *Options) resolvePaths() ([]string, error) {
	if len(o.Features) > 0 && len(o.Paths) == 0 {
		return nil, nil
	}
	paths := o.Paths
	if len(paths) == 0 {
		paths = o.Project.Config.Test.Paths
	}
	if len(paths) == 0 {
		paths = []string{"features"}
	}
	root, err := filepath.EvalSymlinks(o.Project.Root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range paths {
		abs := p
		if !filepath.IsAbs(p) {
			abs = filepath.Join(o.Project.Root, p)
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, fmt.Errorf("no features at %s (paths are relative to the project root %s)", p, o.Project.Root)
		}
		if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return nil, fmt.Errorf("feature path %s is outside the project root %s", p, o.Project.Root)
		}
		info, err := os.Stat(real)
		if err != nil {
			return nil, fmt.Errorf("no features at %s", p)
		}
		if info.IsDir() {
			n, err := checkFeatureFiles(root, real)
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, fmt.Errorf("no .feature files under %s", real)
			}
		} else if !strings.HasSuffix(real, ".feature") {
			return nil, fmt.Errorf("%s is not a .feature file", p)
		}
		out = append(out, real)
	}
	return out, nil
}

// checkGherkin parses every selected feature up front so a syntax error is
// reported as a usage error naming the file and position, rather than as
// godog's generic non-zero status with the detail on the process stderr.
func checkGherkin(o Options) error {
	parse := func(name string, data []byte) error {
		if _, err := gherkin.ParseGherkinDocument(bytes.NewReader(data), func() string { return "" }); err != nil {
			return runner.Usage(runner.CodeFeatures, fmt.Sprintf("%s: %v", name, err))
		}
		return nil
	}
	for _, f := range o.Features {
		if err := parse(f.Name, f.Contents); err != nil {
			return err
		}
	}
	if len(o.Features) > 0 && len(o.Paths) == 0 {
		return nil
	}
	files, err := FeatureFiles(o)
	if err != nil {
		return err
	}
	for _, f := range files {
		data, err := os.ReadFile(f) //nolint:gosec // a .feature file discovered inside the project
		if err != nil {
			return runner.Usage(runner.CodeFeatures, err.Error())
		}
		if err := parse(f, data); err != nil {
			return err
		}
	}
	return nil
}

// checkTags validates a tag expression before godog sees it: `,` is OR,
// `&&` is AND, `~` negates, `@` is optional. godog indexes each operand
// without checking for emptiness, so an expression such as `@smoke && `
// would otherwise panic the process.
func checkTags(expr string) error {
	if strings.TrimSpace(expr) == "" {
		return nil
	}
	bad := func() error {
		return runner.Usage(runner.CodeFeatures, fmt.Sprintf("invalid tag expression %q: use tags joined by `,` (or) and `&&` (and), `~` to negate, e.g. \"@smoke && ~@slow\"", expr))
	}
	for _, or := range strings.Split(expr, ",") {
		for _, operand := range strings.Split(or, "&&") {
			tag := strings.TrimPrefix(strings.TrimSpace(operand), "~")
			tag = strings.TrimPrefix(tag, "@")
			// Only `,` and `&&` combine tags; other operator characters
			// would become part of a tag name and silently match nothing.
			if tag == "" || strings.ContainsAny(tag, "@~ \t&|!()\"'") {
				return bad()
			}
		}
	}
	return nil
}

// FeatureFiles lists every .feature file the run would read, after the
// same root checks as the run itself. Callers use it to protect inputs.
func FeatureFiles(o Options) ([]string, error) {
	paths, err := o.resolvePaths()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), ".feature") {
				if real, err := filepath.EvalSymlinks(path); err == nil {
					path = real
				}
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// checkFeatureFiles counts the .feature files under dir and rejects any
// that resolve (through symlinks) outside the project root.
func checkFeatureFiles(root, dir string) (int, error) {
	count := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", path, err)
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".feature") {
			return nil
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("cannot resolve %s: %w", path, err)
		}
		if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("feature file %s resolves outside the project root %s", path, root)
		}
		count++
		return nil
	})
	return count, err
}
