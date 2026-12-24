package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const harCapture = `{"log":{"version":"1.2","entries":[
{"_resourceType":"fetch","request":{"method":"GET","url":"https://api.example.com/v1/users?page=2","headers":[{"name":"Authorization","value":"Bearer live-token"}]},"response":{"status":200,"content":{"mimeType":"application/json"}}},
{"_resourceType":"image","request":{"method":"GET","url":"https://cdn.example.com/logo.png","headers":[]},"response":{"status":200,"content":{"mimeType":"image/png"}}}
]}}`

const insomniaExport = `type: collection.insomnia.rest/5.0
name: Shop
collection:
  - name: List orders
    method: GET
    url: "{{ _.base_url }}/orders"
    authentication:
      type: bearer
      token: live-token
environments:
  name: Base Environment
  data:
    base_url: https://shop.example.com
`

// import detects a HAR capture and an Insomnia export, writes a project
// that validates, and keeps the credentials out of the request files.
func TestImportRecorded(t *testing.T) {
	for name, tc := range map[string]struct{ file, content, request, baseURL string }{
		"HAR":      {"session.har", harCapture, "get-v1-users", "https://api.example.com"},
		"Insomnia": {"export.yaml", insomniaExport, "list-orders", "https://shop.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, tc.file)
			mustWrite(t, src, tc.content)
			out := filepath.Join(dir, "api")
			code, stdout, stderr := execute(t, "import", src, "-o", out, "--json")
			if code != 0 {
				t.Fatalf("code=%d err=%s", code, stderr)
			}
			res := jsonLines(t, stdout)[0]
			if res["requests"] != float64(1) || res["base_url"] != tc.baseURL || res["private_env_file"] == nil {
				t.Errorf("result: %v", res)
			}
			if code, stdout, _ := execute(t, "validate", "-C", out); code != 0 {
				t.Errorf("validate: %s", stdout)
			}
			if code, stdout, _ := execute(t, "list", "-C", out); code != 0 || !strings.Contains(stdout, tc.request) {
				t.Errorf("list: %s", stdout)
			}
			files, _ := filepath.Glob(filepath.Join(out, "*.http"))
			for _, f := range files {
				if data, _ := os.ReadFile(f); strings.Contains(string(data), "live-token") {
					t.Errorf("%s holds the token:\n%s", f, data)
				}
			}
			// In the terminal it says where the credentials went.
			_, stdout, _ = execute(t, "import", src, "-o", filepath.Join(dir, "again"))
			if !strings.Contains(stdout, "http-client.private.env.json holds the credentials found in "+tc.file) {
				t.Errorf("no note about the private file:\n%s", stdout)
			}
		})
	}
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "export.yaml"), insomniaExport)
	if code, _, stderr := execute(t, "import", filepath.Join(dir, "export.yaml"), "-o", dir, "--har-host", "x.test"); code != 2 || !strings.Contains(stderr, "--har-host goes with a HAR capture") {
		t.Errorf("--har-host without a HAR: %d %s", code, stderr)
	}
	mustWrite(t, filepath.Join(dir, "empty.har"), `{"log":{"entries":[]}}`)
	if code, _, stderr := execute(t, "import", filepath.Join(dir, "empty.har"), "-o", dir); code != 2 || !strings.Contains(stderr, "E211") {
		t.Errorf("an empty capture: %d %s", code, stderr)
	}
}
