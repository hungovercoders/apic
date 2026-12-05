package bdd

import (
	"bytes"
	"testing"
)

// The pretty report keeps the step text and the feature locations, and
// drops the Go function godog names after each step, however it is split
// across writes.
func TestDefLocWriterDropsStepDefinitions(t *testing.T) {
	var out bytes.Buffer
	w := &defLocWriter{w: &out}
	in := "  Scenario: One # features/a.feature:3\n" +
		"    When I run \"x\"   \x1b[1;30m# steps.go:75 -> github.com/hungovercoders/apic/internal/bdd.stepRun\x1b[0m\n" +
		"    Then the response status is 200 # steps.go:75 -> pkg.stepStatus"
	for i := 0; i < len(in); i += 7 {
		if _, err := w.Write([]byte(in[i:min(i+7, len(in))])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.flush(); err != nil {
		t.Fatal(err)
	}
	want := "  Scenario: One # features/a.feature:3\n    When I run \"x\"\n    Then the response status is 200"
	if out.String() != want {
		t.Fatalf("got %q", out.String())
	}
}
