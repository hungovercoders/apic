package cli

import (
	"strings"
	"testing"
)

// Redaction can be asked for once, by the project or the job, instead of
// on every command: --redact when typed, else APIC_REDACT, else redact: in
// apic.yaml.
func TestRedactionFromTheProjectAndTheEnvironment(t *testing.T) {
	cases := []struct {
		name     string
		config   string
		ci       string
		env      string
		args     []string
		redacted bool
	}{
		{name: "nothing asks", redacted: false},
		{name: "ci on a laptop", config: "redact: ci\n", redacted: false},
		{name: "ci in a pipeline", config: "redact: ci\n", ci: "true", redacted: true},
		{name: "ci set to false", config: "redact: ci\n", ci: "false", redacted: false},
		{name: "always", config: "redact: always\n", redacted: true},
		{name: "never in a pipeline", config: "redact: never\n", ci: "true", redacted: false},
		{name: "the job asks", env: "1", redacted: true},
		{name: "the job declines", config: "redact: always\n", env: "0", redacted: false},
		{name: "the flag beats the job", env: "1", args: []string{"--redact=false"}, redacted: false},
		{name: "the flag beats the project", config: "redact: never\n", args: []string{"--redact"}, redacted: true},
		{name: "a typo in the job redacts", env: "yes please", redacted: true},
		{name: "a typo in the project redacts", config: "redact: sometimes\n", redacted: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CI", c.ci)
			t.Setenv("APIC_REDACT", c.env)
			dir, _ := selectProject(t, c.config)
			code, out, errb := execute(t, append([]string{"-C", dir, "run", "thing", "--json"}, c.args...)...)
			if code != 0 {
				t.Fatalf("code=%d err=%s", code, errb)
			}
			if got := !strings.Contains(out, `"items"`); got != c.redacted {
				t.Fatalf("redacted = %v, want %v:\n%.300s", got, c.redacted, out)
			}
		})
	}
}

// A value that is none of the three is an error validate reports, and the
// message says output stays redacted meanwhile.
func TestRedactSettingIsReportedWhenItIsNotOneOfTheThree(t *testing.T) {
	t.Setenv("CI", "")
	t.Setenv("APIC_REDACT", "")
	dir, _ := selectProject(t, "redact: sometimes\n")
	code, out, _ := execute(t, "-C", dir, "validate")
	if code == 0 || !strings.Contains(out, "bad-redact") || !strings.Contains(out, "always, ci or never") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}
