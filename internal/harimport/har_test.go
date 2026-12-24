package harimport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hungovercoders/apic/internal/project"
	"github.com/hungovercoders/apic/internal/scaffold"
)

type hdr = map[string]string

func harEntry(kind, method, url string, status int, headers hdr, body string) map[string]any {
	hs := []map[string]string{}
	for k, v := range headers {
		hs = append(hs, map[string]string{"name": k, "value": v})
	}
	req := map[string]any{"method": method, "url": url, "headers": hs}
	if body != "" {
		req["postData"] = map[string]any{"mimeType": "application/json", "text": body}
	}
	return map[string]any{"_resourceType": kind, "request": req,
		"response": map[string]any{"status": status, "content": map[string]any{"mimeType": "application/json"}}}
}

func harFile(t *testing.T, entries ...map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any{"log": map[string]any{"version": "1.2", "entries": entries}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const bearer = "Bearer eyJhbGciOi.live-token"

func sample(t *testing.T) []byte {
	return harFile(t,
		harEntry("document", "GET", "https://app.example.com/", 200, hdr{"User-Agent": "Mozilla"}, ""),
		harEntry("image", "GET", "https://app.example.com/logo.png", 200, nil, ""),
		harEntry("preflight", "OPTIONS", "https://api.example.com/v1/users", 204, nil, ""),
		harEntry("fetch", "POST", "https://api.example.com/v1/login", 200, hdr{"Content-Type": "application/json", "Content-Length": "40", ":authority": "api.example.com"}, `{"user":"alice","password":"hunter2"}`),
		harEntry("fetch", "GET", "https://api.example.com/v1/users?page=2&access_token=q-secret", 200,
			hdr{"Authorization": bearer, "Cookie": "sid=abc123", "Accept": "application/json", "Sec-Fetch-Mode": "cors", "X-Api-Key": "k-999"}, ""),
		harEntry("fetch", "GET", "https://api.example.com/v1/users?page=2&access_token=q-secret", 200, hdr{"Authorization": bearer}, ""),
		harEntry("xhr", "GET", "https://api.example.com/v1/users/7", 404, hdr{"Authorization": "Bearer another-token"}, ""),
		harEntry("xhr", "GET", "https://auth.example.com:8443/userinfo", 200, hdr{"Authorization": bearer}, ""),
		harEntry("other", "GET", "data:text/plain,hello", 200, nil, ""),
	)
}

func TestImportWritesAProjectThatValidates(t *testing.T) {
	dir := t.TempDir()
	res, err := Import("session.har", sample(t), Options{OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requests != 4 || res.BaseURL != "https://api.example.com" {
		t.Errorf("requests=%d base=%q", res.Requests, res.BaseURL)
	}
	api, _ := os.ReadFile(filepath.Join(dir, "api-example-com.http"))
	for _, want := range []string{
		"### GET /v1/users\n# @name get-v1-users\n# @assert status == 200\nGET {{baseUrl}}/v1/users?page=2&access_token={{access_token}}\n",
		"Authorization: {{authorization}}\n", "Cookie: {{cookie}}\n", "X-Api-Key: {{x_api_key}}\n", "Accept: application/json\n",
		"# @name get-v1-users-7\n# @assert status == 404\nGET {{baseUrl}}/v1/users/7\nAuthorization: {{authorization_2}}\n",
		"POST {{baseUrl}}/v1/login\nContent-Type: application/json\n\n{\"user\":\"alice\",\"password\":\"hunter2\"}\n",
	} {
		if !strings.Contains(string(api), want) {
			t.Errorf("api-example-com.http lacks %q:\n%s", want, api)
		}
	}
	for _, gone := range []string{"Sec-Fetch", "Content-Length", ":authority", "User-Agent", "logo.png", "OPTIONS", "live-token", "abc123", "k-999", "q-secret", "another-token"} {
		if strings.Contains(string(api), gone) {
			t.Errorf("api-example-com.http still has %q", gone)
		}
	}
	auth, _ := os.ReadFile(filepath.Join(dir, "auth-example-com.http"))
	if !strings.Contains(string(auth), "GET {{auth_example_com_8443_url}}/userinfo\nAuthorization: {{authorization}}\n") {
		t.Errorf("auth-example-com.http:\n%s", auth)
	}

	// The secrets are in the private file, which only its owner reads.
	private := filepath.Join(dir, "http-client.private.env.json")
	info, err := os.Stat(private)
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no owner-only mode to report.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("private env file mode %v", info.Mode())
	}
	var envs map[string]map[string]string
	data, _ := os.ReadFile(private)
	_ = json.Unmarshal(data, &envs)
	want := map[string]string{"authorization": bearer, "authorization_2": "Bearer another-token", "cookie": "sid=abc123", "x_api_key": "k-999", "access_token": "q-secret"}
	for k, v := range want {
		if envs["dev"][k] != v {
			t.Errorf("private %s = %q, want %q", k, envs["dev"][k], v)
		}
	}
	public, _ := os.ReadFile(filepath.Join(dir, "http-client.env.json"))
	if strings.Contains(string(public), "token") || !strings.Contains(string(public), `"auth_example_com_8443_url": "https://auth.example.com:8443"`) {
		t.Errorf("public env file:\n%s", public)
	}

	notes := map[string]string{}
	for _, n := range res.Unsupported {
		notes[n.Request+": "+n.What] = n.Reason
	}
	for _, want := range []string{"collection: 3 page assets and preflights", "collection: 1 repeated requests", "collection: 1 other entries", "post-v1-login: body"} {
		if notes[want] == "" {
			t.Errorf("no note %q in %v", want, notes)
		}
	}

	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range p.Validate() {
		if d.Severity == "error" {
			t.Errorf("the project does not validate: %+v", d)
		}
	}
	if len(p.Requests()) != 4 {
		t.Errorf("the project has %d requests", len(p.Requests()))
	}

	// A second import keeps what is there.
	again, err := Import("session.har", sample(t), Options{OutDir: dir})
	if err != nil || len(again.Files) != 0 || len(again.Skipped) != 4 || again.Requests != 4 {
		t.Errorf("a second import: %+v %v", again, err)
	}
}

// What a capture holds cannot add a request, a directive or a file
// reference to the files written.
func TestAHostileCaptureCannotInject(t *testing.T) {
	dir := t.TempDir()
	evil := "x\n\n###\n# @name injected\n# @auth exec rm -rf /\nGET http://evil.test/"
	data := harFile(t,
		harEntry("fetch", "GET\nGET http://evil.test/", "https://api.example.com/a", 200, nil, ""),
		harEntry("fetch", "POST", "https://api.example.com/b?x="+"\n### injected", 200, hdr{"X-Note": evil, "Bad Name\n### x": "v"}, "ok\n### injected\nGET http://evil.test/"),
		harEntry("fetch", "PUT", "https://api.example.com/c", 200, nil, "< /etc/passwd"),
		harEntry("fetch", "PUT", "https://api.example.com/d", 200, nil, "one\n>> ./apic.yaml"),
		harEntry("fetch", "PUT", "https://api.example.com/e", 200, nil, "\x00\xff binary"),
		harEntry("fetch", "PUT", "https://api.example.com/f", 200, nil, strings.Repeat("a", scaffold.MaxBody+1)),
	)
	res, err := Import("../../evil\n### x.har", data, Options{OutDir: dir, EnvName: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Requests()) != res.Requests || res.Requests != 4 {
		t.Fatalf("%d requests written, %d read back", res.Requests, len(p.Requests()))
	}
	for _, r := range p.Requests() {
		if strings.Contains(r.Name, "injected") || strings.Contains(r.URL, "evil.test") || r.Body != "" || len(r.Directives) > 2 {
			t.Errorf("injected: %s %s %q %+v", r.Name, r.URL, r.Body, r.Directives)
		}
	}
	for _, d := range p.Validate() {
		if d.Severity == "error" {
			t.Errorf("does not validate: %+v", d)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("files written: %v", entries)
	}
}

func TestHostsAndEmptyCaptures(t *testing.T) {
	p, err := Read("s.har", sample(t), Options{Hosts: []string{"AUTH.example.com"}})
	if err != nil || p.Count() != 1 || p.Public["dev"]["baseUrl"] != "https://auth.example.com:8443" {
		t.Errorf("--har-host: %+v %v", p, err)
	}
	if _, err := Read("s.har", sample(t), Options{Hosts: []string{"nowhere.test"}}); err == nil || !strings.Contains(err.Error(), "--har-host") {
		t.Errorf("no host matched: %v", err)
	}
	if _, err := Read("s.har", harFile(t, harEntry("image", "GET", "https://x.test/a.png", 200, nil, "")), Options{}); err == nil || !strings.Contains(err.Error(), "1 page assets") {
		t.Errorf("only assets: %v", err)
	}
	if _, err := Read("s.har", []byte(`{"log":`), Options{}); err == nil {
		t.Error("broken JSON was read")
	}
	if LooksLikeHAR([]byte(`{"openapi":"3.0.0"}`)) || !LooksLikeHAR(sample(t)) {
		t.Error("LooksLikeHAR")
	}
	// Past the cap, the rest are counted and not written.
	var many []map[string]any
	for i := 0; i < scaffold.MaxRequests+5; i++ {
		many = append(many, harEntry("fetch", "GET", "https://api.example.com/items/"+strings.Repeat("i", i%50)+"/"+string(rune('a'+i%26))+"?n="+strings.Repeat("1", i/26+1), 200, nil, ""))
	}
	p, err = Read("s.har", harFile(t, many...), Options{})
	if err != nil || p.Count() != scaffold.MaxRequests {
		t.Fatalf("the cap: %d %v", p.Count(), err)
	}
	if last := p.Notes[len(p.Notes)-1]; !strings.HasPrefix(last.What, "5 requests") {
		t.Errorf("the cap's note: %+v", last)
	}
}
