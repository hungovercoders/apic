package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hungovercoders/apic/internal/httpfile"
	"github.com/hungovercoders/apic/internal/project"
	"github.com/hungovercoders/apic/internal/runner"
	"github.com/hungovercoders/apic/internal/suggest"
)

func (a *App) fmtCmd() *cobra.Command {
	var check, diff bool
	cmd := &cobra.Command{
		Use:   "fmt [path...]",
		Short: "Rewrite .http files in their canonical form",
		Long: `fmt rewrites request files in place: one blank line between blocks,
directives in a fixed order (import, name, description, disabled, step, auth, ref,
forceRef, sleep, retry, timeout, no-redirect, no-session, no-cookies,
assert, capture, then the rest as written), header names in canonical case, query continuations
indented, JSON bodies pretty-printed when they hold no {{placeholders}},
trailing whitespace removed. Comments, unknown directives, editor script
blocks and file bodies are kept as they are, and formatting twice changes
nothing.

Without paths every .http and .rest file of the project is formatted. A
path may be a file or a directory, or file.http#name (or file.http#3) to
format that one request and leave the rest of the file as written. "-"
reads stdin and writes the result to stdout, which is what editors use.`,
		Example: `  apic fmt
  apic fmt users.http auth.http
  apic fmt users.http#get-user   # one request; the rest of the file untouched
  apic fmt --check          # exit 1 and list the files that would change (CI)
  apic fmt --diff           # show what would change
  apic fmt - < users.http`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && args[0] == "-" {
				data, err := io.ReadAll(a.Stdin)
				if err != nil {
					return runner.Usage(runner.CodeFile, "reading stdin: "+err.Error())
				}
				_, err = io.WriteString(a.Stdout, httpfile.Format(string(data)))
				return err
			}
			files, err := a.fmtTargets(args)
			if err != nil {
				return err
			}
			var changed []string
			seen := map[string]bool{} // a file named for two of its requests is listed once
			diffs := map[string]string{}
			for _, target := range files {
				file := target.path
				data, err := os.ReadFile(file) //nolint:gosec // a request file of the project, or one the user named
				if err != nil {
					return runner.Usage(runner.CodeFile, err.Error())
				}
				shown := a.fmtRel(file)
				var formatted string
				if target.request == "" {
					formatted = httpfile.Format(string(data))
				} else {
					var ok bool
					if formatted, ok = httpfile.FormatRequest(string(data), target.request); !ok {
						return unknownInFile(shown, target.request, string(data))
					}
					// Diffs are per request: the same file can appear twice.
					shown += "#" + target.request
				}
				if formatted == string(data) {
					continue
				}
				first := !seen[file]
				seen[file] = true
				if first {
					changed = append(changed, file)
				}
				if diff {
					diffs[shown] = unifiedDiff(shown, string(data), formatted)
				}
				switch {
				case a.g.json:
					// stdout is the JSON document alone; the writes below are
					// the same as in text mode.
					if !check && !diff {
						if err := writeFormatted(file, formatted); err != nil {
							return err
						}
					}
				case diff:
					fmt.Fprint(a.Stdout, diffs[shown])
				case check:
					if first {
						fmt.Fprintln(a.Stdout, a.fmtRel(file))
					}
				default:
					if err := writeFormatted(file, formatted); err != nil {
						return err
					}
					fmt.Fprintf(a.Stdout, "formatted %s\n", shown)
				}
			}
			if a.g.json {
				rel := make([]string, 0, len(changed))
				for _, c := range changed {
					rel = append(rel, a.fmtRel(c))
				}
				var diffOut map[string]string
				if diff {
					diffOut = diffs
				}
				if err := a.writeJSON(struct {
					Files     int               `json:"files"`
					Changed   []string          `json:"changed"`
					Formatted bool              `json:"formatted"`
					Diff      map[string]string `json:"diff,omitempty"`
				}{len(files), rel, !check && !diff, diffOut}); err != nil {
					return err
				}
			} else if len(changed) == 0 {
				fmt.Fprintf(a.Stdout, "%s already formatted\n", plural(len(files), "file"))
			}
			if (check || diff) && len(changed) > 0 {
				return &exitError{code: runner.ExitAssert, msg: ""}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "do not write; list the files that would change and exit 1 if any")
	cmd.Flags().BoolVar(&diff, "diff", false, "do not write; print a unified diff of what would change and exit 1 if any")
	return cmd
}

// writeFormatted rewrites a file in place, keeping its mode.
func writeFormatted(file, formatted string) error {
	info, err := os.Stat(file)
	if err != nil {
		return runner.Usage(runner.CodeFile, err.Error())
	}
	if err := os.WriteFile(file, []byte(formatted), info.Mode().Perm()); err != nil { //nolint:gosec // rewriting the file the user named, in place
		return runner.Usage(runner.CodeFile, err.Error())
	}
	return nil
}

// fmtTarget is a file to format, and the one request in it when the
// argument was file.http#name.
type fmtTarget struct {
	path, request string
}

// fmtTargets resolves the files to format: the project's request files, or
// the files and directories named (walked the way the project is). An
// argument that is not a file but has a #name suffix names one request of
// the file before the #.
func (a *App) fmtTargets(args []string) ([]fmtTarget, error) {
	if len(args) == 0 {
		p, err := a.loadProject()
		if err != nil {
			return nil, err
		}
		var files []string
		for _, f := range p.Files {
			files = append(files, filepath.Join(p.Root, f.Path))
		}
		sort.Strings(files)
		var targets []fmtTarget
		for _, f := range files {
			targets = append(targets, fmtTarget{path: f})
		}
		return targets, nil
	}
	var targets []fmtTarget
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(a.g.dir, p)
	}
	for _, arg := range args {
		path := abs(arg)
		info, err := os.Stat(path)
		request := ""
		if err != nil {
			// A file named with a # in it wins over a request selector, so
			// the selector is tried only when the path as given is not one.
			// The cut is on the argument, at its last #, so a # in the
			// project directory or an earlier path element is left alone.
			if i := strings.LastIndex(arg, "#"); i > 0 && i < len(arg)-1 {
				if fi, ferr := os.Stat(abs(arg[:i])); ferr == nil && !fi.IsDir() {
					path, request, info, err = abs(arg[:i]), arg[i+1:], fi, nil
				}
			}
		}
		if err != nil {
			return nil, runner.Usage(runner.CodeFile, err.Error())
		}
		if !info.IsDir() {
			targets = append(targets, fmtTarget{path: path, request: request})
			continue
		}
		found, err := project.Discover(path)
		if err != nil {
			return nil, runner.Usage(runner.CodeFile, err.Error())
		}
		for _, f := range found {
			targets = append(targets, fmtTarget{path: f})
		}
	}
	return targets, nil
}

// fmtRel shows a path relative to the project directory when it is under it.
func (a *App) fmtRel(file string) string {
	base, err := filepath.Abs(a.g.dir)
	if err != nil {
		return file
	}
	if rel, err := filepath.Rel(base, file); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return file
}

// unifiedDiff renders the change from a to b for one file, the way
// `diff -u` does, from a longest-common-subsequence of the lines. Files
// are small, so the quadratic table is fine.
func unifiedDiff(name, a, b string) string {
	al, noNewlineA := diffLines(a)
	bl, noNewlineB := diffLines(b)
	ops := diffOps(al, bl)
	d := hunkWriter{ops: ops, n: len(al), m: len(bl), noNewlineA: noNewlineA, noNewlineB: noNewlineB}
	fmt.Fprintf(&d.out, "--- %s\n+++ %s\n", name, name)
	for k := 0; k < len(ops); {
		if ops[k].kind == ' ' {
			k++
			continue
		}
		start := max(k-diffContext, 0)
		end := hunkEnd(ops, k)
		d.write(start, end)
		k = end
	}
	return d.out.String()
}

// diffContext is how many unchanged lines a hunk shows around a change.
const diffContext = 3

// diffOp is one line of the diff: kept (' '), deleted ('-') or inserted
// ('+').
type diffOp struct {
	kind byte
	text string
}

// diffOps walks the longest common subsequence of a and b into the edit
// script, deletions before insertions, the way diff -u prints them.
func diffOps(al, bl []string) []diffOp {
	n, m := len(al), len(bl)
	lcs := lcsTable(al, bl)
	var ops []diffOp
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && al[i] == bl[j]:
			ops = append(ops, diffOp{' ', al[i]})
			i++
			j++
		case i < n && (j >= m || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, diffOp{'-', al[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', bl[j]})
			j++
		}
	}
	return ops
}

// lcsTable holds, at [i][j], the length of the longest common
// subsequence of al[i:] and bl[j:].
func lcsTable(al, bl []string) [][]int {
	n, m := len(al), len(bl)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case al[i] == bl[j]:
				lcs[i][j] = lcs[i+1][j+1] + 1
			case lcs[i+1][j] >= lcs[i][j+1]:
				lcs[i][j] = lcs[i+1][j]
			default:
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	return lcs
}

// hunkEnd finds where the hunk holding the change at k ends: it takes in
// every change less than 2*diffContext unchanged lines from the last, then
// diffContext lines of trailing context.
func hunkEnd(ops []diffOp, k int) int {
	end := k
	for end < len(ops) {
		if ops[end].kind != ' ' {
			end++
			continue
		}
		next := end
		for next < len(ops) && ops[next].kind == ' ' {
			next++
		}
		if next >= len(ops) || next-end > 2*diffContext {
			return min(end+diffContext, len(ops))
		}
		end = next
	}
	return end
}

// lineCounts counts the lines of a and of b among ops.
func lineCounts(ops []diffOp) (a, b int) {
	for _, o := range ops {
		if o.kind != '+' {
			a++
		}
		if o.kind != '-' {
			b++
		}
	}
	return a, b
}

// hunkWriter writes the hunks of one file's diff.
type hunkWriter struct {
	out                    strings.Builder
	ops                    []diffOp
	n, m                   int // lines in a and in b
	noNewlineA, noNewlineB bool
}

// write writes ops[start:end] as one hunk.
func (d *hunkWriter) write(start, end int) {
	aStart, bStart := lineCounts(d.ops[:start])
	aCount, bCount := lineCounts(d.ops[start:end])
	fmt.Fprintf(&d.out, "@@ -%d,%d +%d,%d @@\n", aStart+1, aCount, bStart+1, bCount)
	aSeen, bSeen := aStart, bStart
	for _, o := range d.ops[start:end] {
		d.out.WriteByte(o.kind)
		d.out.WriteString(strings.TrimSuffix(o.text, noNewline))
		d.out.WriteByte('\n')
		if o.kind != '+' {
			aSeen++
		}
		if o.kind != '-' {
			bSeen++
		}
		if d.lastWithoutNewline(o.kind, aSeen, bSeen) {
			d.out.WriteString("\\ No newline at end of file\n")
		}
	}
}

// lastWithoutNewline reports whether the line just written is the last of
// a text that has no final newline, which diff -u marks.
func (d *hunkWriter) lastWithoutNewline(kind byte, aSeen, bSeen int) bool {
	switch kind {
	case '-':
		return d.noNewlineA && aSeen == d.n
	case '+':
		return d.noNewlineB && bSeen == d.m
	default:
		return d.noNewlineA && d.noNewlineB && aSeen == d.n
	}
}

// noNewline marks the last line of a text that does not end with a
// newline, so it never compares equal to the same text with one: that is
// a difference the formatter makes and the diff must show.
const noNewline = "\x00"

func diffLines(s string) ([]string, bool) {
	if s == "" {
		return nil, false
	}
	if strings.HasSuffix(s, "\n") {
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n"), false
	}
	lines := strings.Split(s, "\n")
	lines[len(lines)-1] += noNewline
	return lines, true
}

// unknownInFile is the E201 for file.http#name when the file has no such
// request, with the file's own names as the guess.
func unknownInFile(shown, name, data string) error {
	f, _ := httpfile.Parse(shown, data)
	var names []string
	for _, r := range f.Requests {
		if r.Name != "" {
			names = append(names, r.Name)
		}
	}
	ue := runner.Usagef(runner.CodeUnknownRequest, "%s: no request named %q (apic list shows the names)", shown, name)
	if closest := suggest.Closest(name, names); len(closest) > 0 {
		ue = runner.Usagef(runner.CodeUnknownRequest, "%s: no request named %q; %s (apic list shows the names)", shown, name, suggest.Phrase(closest))
		ue.Suggestions = closest
	}
	return ue
}
