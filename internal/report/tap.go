package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/hungovercoders/apic/internal/runner"
)

// TAP, the Test Anything Protocol (version 14), is the plain-text
// report CI systems and `prove` read: a plan, then one "ok" or "not ok"
// line per test, with a YAML block under a failure saying why.

// tapPoint is one test point of a TAP report.
type tapPoint struct {
	OK      bool
	Name    string
	Skip    string   // why it was skipped; a skipped point is ok
	Details []string // "key: value" lines for the block under a failure
}

// writeTAP writes the points as a TAP 14 document.
func writeTAP(w io.Writer, points []tapPoint) error {
	var b strings.Builder
	b.WriteString("TAP version 14\n")
	fmt.Fprintf(&b, "1..%d\n", len(points))
	for i, p := range points {
		if !p.OK {
			b.WriteString("not ")
		}
		fmt.Fprintf(&b, "ok %d - %s", i+1, tapName(p.Name))
		if p.Skip != "" {
			b.WriteString(" # SKIP " + tapLine(p.Skip))
		}
		b.WriteByte('\n')
		if p.OK || len(p.Details) == 0 {
			continue
		}
		b.WriteString("  ---\n")
		for _, d := range p.Details {
			b.WriteString("  " + d + "\n")
		}
		b.WriteString("  ...\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// tapLine keeps a value on one line.
func tapLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// tapName is a test's description: one line, with the characters that
// start a directive escaped so a name cannot turn a failure into a skip.
func tapName(s string) string {
	s = strings.ReplaceAll(tapLine(s), `\`, `\\`)
	return strings.ReplaceAll(s, "#", `\#`)
}

// tapValue is a "key: value" line of a failure's YAML block, the value
// as a double-quoted scalar so nothing in it is read as YAML.
func tapValue(key, value string) string {
	quoted, _ := json.Marshal(value) // a JSON string is a YAML double-quoted scalar
	return key + ": " + string(quoted)
}

// RunTAP writes the TAP report of an `apic run`: a test point for each
// request, as the results give it, so what --redact masks stays masked.
func RunTAP(w io.Writer, results []*runner.Result) error {
	points := make([]tapPoint, 0, len(results))
	for _, res := range results {
		v := view(res)
		p := tapPoint{OK: v.OK, Skip: v.Skipped, Name: v.Name}
		if v.Method != "" {
			p.Name += " (" + v.Method + " " + v.URL + ")"
		}
		if v.Status != 0 {
			p.Details = append(p.Details, fmt.Sprintf("status: %d", v.Status))
		}
		for _, a := range v.Asserts {
			if a.Pass {
				continue
			}
			p.Details = append(p.Details, tapValue("assert", a.Expr))
			if a.Error != "" {
				p.Details = append(p.Details, tapValue("error", a.Error))
			} else {
				p.Details = append(p.Details, tapValue("actual", a.Actual), tapValue("expected", a.Expected))
			}
		}
		for _, e := range v.Errors {
			p.Details = append(p.Details, tapValue("error", e))
		}
		points = append(points, p)
	}
	return writeTAP(w, points)
}

// FeaturesTAP writes the TAP report of an `apic test` from its cucumber
// JSON report, which is already masked under --redact: a test point for
// each scenario, with the step that failed under it.
func FeaturesTAP(w io.Writer, cucumber []byte) error {
	var feats []cukeFeature
	if len(bytes.TrimSpace(cucumber)) > 0 {
		if err := json.Unmarshal(cucumber, &feats); err != nil {
			return fmt.Errorf("parse cucumber report: %w", err)
		}
	}
	var points []tapPoint
	for _, f := range feats {
		// godog emits a background element before each scenario it
		// applies to; its steps count as that scenario's.
		var background []tapPoint
		for _, el := range f.Elements {
			var steps []tapPoint
			for _, st := range el.Steps {
				steps = append(steps, tapPoint{OK: st.Result.Status == "passed", Name: strings.TrimSpace(st.Keyword) + " " + st.Name,
					Skip: st.Result.Status, Details: []string{st.Result.ErrorMessage}})
			}
			if el.Type == "background" {
				background = steps
				continue
			}
			if el.Type != "scenario" {
				continue
			}
			points = append(points, scenarioPoint(f.Name+": "+el.Name, f.URI, append(background, steps...)))
			background = nil
		}
	}
	return writeTAP(w, points)
}

// scenarioPoint reduces a scenario's steps to one test point: not ok at
// the first step that did not pass, skipped when none ran.
func scenarioPoint(name, uri string, steps []tapPoint) tapPoint {
	p := tapPoint{OK: true, Name: name}
	ran := false
	for _, st := range steps {
		switch st.Skip { // the step's status
		case "passed":
			ran = true
		case "failed", "undefined", "pending", "ambiguous":
			if !p.OK {
				continue
			}
			p.OK = false
			p.Details = []string{tapValue("step", st.Name), tapValue("status", st.Skip)}
			if st.Details[0] != "" {
				p.Details = append(p.Details, tapValue("error", st.Details[0]))
			}
			if uri != "" {
				p.Details = append(p.Details, tapValue("feature", uri))
			}
		}
	}
	if p.OK && !ran && len(steps) > 0 {
		p.Skip = "no step ran"
	}
	return p
}
