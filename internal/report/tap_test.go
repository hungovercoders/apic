package report

import (
	"bytes"
	"strings"
	"testing"
)

// A run is one test point per request: a failure carries what failed.
func TestRunTAP(t *testing.T) {
	res, url := results(t, false)
	var buf bytes.Buffer
	if err := RunTAP(&buf, res); err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(buf.String(), url, "http://api")
	want := `TAP version 14
1..2
ok 1 - me (GET http://api/me)
not ok 2 - missing (GET http://api/missing)
  ---
  status: 404
  assert: "status == 200"
  actual: "404"
  expected: "200"
  assert: "header.content-type contains json"
  actual: "text/plain; charset=utf-8"
  expected: "json"
  ...
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// What --redact masks in the other reports is masked here.
func TestRunTAPIsRedacted(t *testing.T) {
	res, _ := results(t, true)
	var buf bytes.Buffer
	if err := RunTAP(&buf, res); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if strings.Contains(got, "t-1") || strings.Contains(got, "s3cret") || strings.Contains(got, "text/plain") || !strings.Contains(got, `actual: "***"`) {
		t.Errorf("the report is not masked:\n%s", got)
	}
}

// A name cannot write a directive or a second line into the report.
func TestTAPNamesAreOneLineAndNoDirective(t *testing.T) {
	var buf bytes.Buffer
	err := writeTAP(&buf, []tapPoint{
		{OK: false, Name: "broken # SKIP not really\nok 2 - forged", Details: []string{tapValue("error", "line one\n  ...\nok 3")}},
		{OK: true, Name: "off", Skip: "disabled"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "TAP version 14\n1..2\n" +
		`not ok 1 - broken \# SKIP not really ok 2 - forged` + "\n  ---\n" +
		`  error: "line one\n  ...\nok 3"` + "\n  ...\n" +
		"ok 2 - off # SKIP disabled\n"
	if buf.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", buf.String(), want)
	}
}

// A feature run is one test point per scenario, the background's steps
// counted with it, and the step that failed named under it.
func TestFeaturesTAP(t *testing.T) {
	cucumber := `[{"uri":"features/a.feature","name":"Login","elements":[
	 {"type":"background","steps":[{"keyword":"Given ","name":"a user","result":{"status":"passed"}}]},
	 {"type":"scenario","name":"It works","steps":[{"keyword":"When ","name":"I run \"login\"","result":{"status":"passed"}}]},
	 {"type":"scenario","name":"It fails","steps":[
	   {"keyword":"When ","name":"I run \"me\"","result":{"status":"failed","error_message":"status is 401,\nnot 200"}},
	   {"keyword":"Then ","name":"never reached","result":{"status":"skipped"}}]},
	 {"type":"scenario","name":"Not run","steps":[{"keyword":"When ","name":"x","result":{"status":"skipped"}}]}]}]`
	var buf bytes.Buffer
	if err := FeaturesTAP(&buf, []byte(cucumber)); err != nil {
		t.Fatal(err)
	}
	want := `TAP version 14
1..3
ok 1 - Login: It works
not ok 2 - Login: It fails
  ---
  step: "When I run \"me\""
  status: "failed"
  error: "status is 401,\nnot 200"
  feature: "features/a.feature"
  ...
ok 3 - Login: Not run # SKIP no step ran
`
	if buf.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", buf.String(), want)
	}
	buf.Reset()
	if err := FeaturesTAP(&buf, nil); err != nil || buf.String() != "TAP version 14\n1..0\n" {
		t.Errorf("no features: %v %q", err, buf.String())
	}
}
