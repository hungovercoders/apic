package insomnia

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hungovercoders/apic/internal/project"
)

const v5Export = `type: collection.insomnia.rest/5.0
name: Todo API
meta:
  id: wrk_1
collection:
  - name: Auth
    meta:
      id: fld_1
    children:
      - url: "{{ _.base_url }}/login"
        name: Log in
        meta:
          id: req_1
        method: POST
        headers:
          - name: Content-Type
            value: application/json
          - name: X-Disabled
            value: nope
            disabled: true
        body:
          mimeType: application/json
          text: |-
            {"user": "{{ _.user }}", "password": "{{ _.password }}"}
        scripts:
          afterResponse: insomnia.environment.set("token", 1);
  - name: Todos
    children:
      - name: Deeper
        children:
          - url: "{{ _.base_url }}/todos/:id"
            name: Get a todo
            method: get
            pathParameters:
              - name: id
                value: "42"
            parameters:
              - name: expand
                value: owner name
              - name: api_key
                value: live-key-123
              - name: off
                value: x
                disabled: true
            authentication:
              type: bearer
              token: literal-bearer-token
      - url: "{{ _.api.host }}/todos"
        name: Create a todo
        method: POST
        body:
          mimeType: application/x-www-form-urlencoded
          params:
            - name: title
              value: buy milk & eggs
            - name: owner
              value: "{{ _.user }}"
        authentication:
          type: basic
          username: alice
          password: s3cret pass
      - url: "{{ _['base_url'] }}/upload"
        name: Upload
        method: POST
        headers:
          - name: Content-Type
            value: multipart/form-data
          - name: X-Request-Id
            value: "{% uuid 'v4' %}"
        body:
          mimeType: multipart/form-data
          params:
            - name: note
              value: hello
            - name: file
              type: file
              fileName: /Users/me/report.pdf
        authentication:
          type: apikey
          key: X-Api-Key
          value: header-key-9
          addTo: header
      - url: wss://example.com/socket
        name: Socket
      - url: "{{ _.base_url }}/oauth"
        name: OAuth
        method: GET
        authentication:
          type: oauth2
          grantType: client_credentials
  - url: "{{ _.base_url }}/health"
    name: Health
    method: GET
    authentication:
      type: bearer
      token: "{{ _.token }}"
      disabled: true
environments:
  name: Base Environment
  data:
    user: alice
    api:
      host: https://api.example.com
    retries: 3
  subEnvironments:
    - name: Local Dev
      data:
        base_url: http://localhost:8080
        password: local-pass
    - name: Staging
      data:
        base_url: https://staging.example.com
        token: staging-token
`

func check(t *testing.T, dir string, want int) *project.Project {
	t.Helper()
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range p.Validate() {
		if d.Severity == "error" {
			t.Errorf("the project does not validate: %+v", d)
		}
	}
	if len(p.Requests()) != want {
		t.Errorf("the project has %d requests, want %d", len(p.Requests()), want)
	}
	return p
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestImportV5(t *testing.T) {
	dir := t.TempDir()
	if !LooksLikeExport([]byte(v5Export)) {
		t.Fatal("not recognised")
	}
	res, err := Import("todo.yaml", []byte(v5Export), Options{OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	check(t, dir, 6)
	auth, todos, root := read(t, filepath.Join(dir, "auth.http")), read(t, filepath.Join(dir, "todos.http")), read(t, filepath.Join(dir, "todo-api.http"))
	for file, wants := range map[string][]string{
		auth: {"### Log in\n# @name log-in\nPOST {{base_url}}/login\nContent-Type: application/json\n\n{\"user\": \"{{user}}\", \"password\": \"{{password}}\"}\n"},
		todos: {
			"### Get a todo\n# @name get-a-todo\n# @auth bearer {{token}}\nGET {{base_url}}/todos/42?expand=owner+name&api_key={{api_key}}\n",
			"# @name create-a-todo\n# @auth basic alice {{password}}\nPOST {{api_host}}/todos\nContent-Type: application/x-www-form-urlencoded\n\ntitle=buy+milk+%26+eggs&owner={{user}}\n",
			"POST {{base_url}}/upload\nX-Request-Id: {% uuid 'v4' %}\nX-Api-Key: {{api_key_2}}\nContent-Type: multipart/form-data; boundary=WebAppBoundary\n\n--WebAppBoundary\nContent-Disposition: form-data; name=\"note\"\n\nhello\n--WebAppBoundary--\n",
			"# @name oauth\nGET {{base_url}}/oauth\n",
		},
		root: {"### Health\n# @name health\nGET {{base_url}}/health\n"},
	} {
		for _, want := range wants {
			if !strings.Contains(file, want) {
				t.Errorf("missing %q in:\n%s", want, file)
			}
		}
	}
	all := auth + todos + root
	for _, gone := range []string{"X-Disabled", "live-key-123", "literal-bearer-token", "s3cret", "header-key-9", "report.pdf", "wss://", "off=x"} {
		if strings.Contains(all, gone) {
			t.Errorf("the request files still have %q", gone)
		}
	}

	var public, private map[string]map[string]string
	_ = json.Unmarshal([]byte(read(t, filepath.Join(dir, "http-client.env.json"))), &public)
	_ = json.Unmarshal([]byte(read(t, filepath.Join(dir, "http-client.private.env.json"))), &private)
	if public["$shared"]["user"] != "alice" || public["$shared"]["api_host"] != "https://api.example.com" || public["$shared"]["retries"] != "3" ||
		public["local-dev"]["base_url"] != "http://localhost:8080" || public["staging"]["base_url"] != "https://staging.example.com" {
		t.Errorf("public: %v", public)
	}
	// A variable named like a credential, and every credential written
	// into a request, is private. The basic password and the local
	// environment's password are different values, so different variables.
	if private["local-dev"]["password"] != "local-pass" || private["staging"]["token"] != "staging-token" ||
		private["$shared"]["token"] != "literal-bearer-token" || private["$shared"]["password"] != "s3cret pass" ||
		private["$shared"]["api_key"] != "live-key-123" || private["$shared"]["api_key_2"] != "header-key-9" {
		t.Errorf("private: %v", private)
	}
	if strings.Contains(read(t, filepath.Join(dir, "http-client.env.json")), "pass") {
		t.Error("a password is in the public env file")
	}
	// Windows has no owner-only mode to report.
	if info, _ := os.Stat(filepath.Join(dir, "http-client.private.env.json")); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("private env file mode %v", info.Mode())
	}
	if cfg := read(t, filepath.Join(dir, "apic.yaml")); !strings.Contains(cfg, "env: local-dev\n") {
		t.Errorf("apic.yaml:\n%s", cfg)
	}
	notes := map[string]bool{}
	for _, n := range res.Unsupported {
		notes[n.Request+": "+n.What] = true
	}
	for _, want := range []string{"log-in: scripts", "upload: file part file", "upload: {% uuid 'v4' %}", "socket: request", "oauth: auth oauth2"} {
		if !notes[want] {
			t.Errorf("no note %q in %v", want, notes)
		}
	}
}

func TestImportV4(t *testing.T) {
	export := map[string]any{"_type": "export", "__export_format": 4, "resources": []map[string]any{
		{"_id": "wrk_1", "_type": "workspace", "name": "Shop API"},
		{"_id": "env_base", "_type": "environment", "parentId": "wrk_1", "name": "Base Environment", "data": map[string]any{"base_url": "https://shop.example.com", "client_secret": "base-secret"}},
		{"_id": "env_prod", "_type": "environment", "parentId": "env_base", "name": "Production", "data": map[string]any{"base_url": "https://prod.example.com"}},
		{"_id": "fld_1", "_type": "request_group", "parentId": "wrk_1", "name": "Orders"},
		{"_id": "fld_2", "_type": "request_group", "parentId": "fld_1", "name": "Admin"},
		{"_id": "req_1", "_type": "request", "parentId": "fld_2", "name": "List orders", "method": "GET", "url": "{{ base_url }}/orders",
			"headers":        []map[string]any{{"name": "Authorization", "value": "Bearer hard-coded"}, {"name": "Accept", "value": "application/json"}},
			"parameters":     []map[string]any{{"name": "limit", "value": "10"}},
			"authentication": map[string]any{}},
		{"_id": "req_2", "_type": "request", "parentId": "wrk_1", "name": "List orders", "method": "POST", "url": "{{ base_url }}/graphql",
			"body": map[string]any{"mimeType": "application/graphql", "text": `{"query":"{ orders { id } }"}`}},
		{"_id": "req_3", "_type": "grpc_request", "parentId": "wrk_1", "name": "Stream"},
		{"_id": "req_4", "_type": "request", "parentId": "wrk_1", "name": "Send a file", "method": "PUT", "url": "{{ base_url }}/files",
			"body": map[string]any{"mimeType": "application/octet-stream", "fileName": "/home/me/secret.bin"}},
	}}
	data, _ := json.Marshal(export)
	if !LooksLikeExport(data) {
		t.Fatal("not recognised")
	}
	dir := t.TempDir()
	res, err := Import("shop.json", data, Options{OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	check(t, dir, 3)
	orders, root := read(t, filepath.Join(dir, "orders.http")), read(t, filepath.Join(dir, "shop-api.http"))
	if !strings.Contains(orders, "### List orders\n# @name list-orders\nGET {{base_url}}/orders?limit=10\nAuthorization: {{authorization}}\nAccept: application/json\n") {
		t.Errorf("orders.http:\n%s", orders)
	}
	if !strings.Contains(root, "# @name list-orders-2\nPOST {{base_url}}/graphql\nContent-Type: application/json\n\n{\"query\":\"{ orders { id } }\"}\n") ||
		!strings.Contains(root, "# @name send-a-file\nPUT {{base_url}}/files\n") || strings.Contains(root, "secret.bin") {
		t.Errorf("shop-api.http:\n%s", root)
	}
	private := read(t, filepath.Join(dir, "http-client.private.env.json"))
	if !strings.Contains(private, `"client_secret": "base-secret"`) || !strings.Contains(private, `"authorization": "Bearer hard-coded"`) {
		t.Errorf("private:\n%s", private)
	}
	if res.BaseURL != "https://shop.example.com" || len(res.Unsupported) != 2 {
		t.Errorf("result: %+v", res)
	}
}

func TestWhatIsNotACollection(t *testing.T) {
	for name, tc := range map[string]struct{ data, want string }{
		"an older export":   {`{"_type":"export","__export_format":3,"resources":[]}`, "format 3 is not supported"},
		"a design document": {"type: spec.insomnia.rest/5.0\nname: x\n", "is not a request collection"},
		"no requests":       {"type: collection.insomnia.rest/5.0\ncollection: []\n", "no HTTP requests"},
		"not YAML":          {"type: [unclosed", "yaml"},
	} {
		if _, err := Read("x", []byte(tc.data)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if LooksLikeExport([]byte("openapi: 3.0.0\ninfo: {}\n")) || LooksLikeExport([]byte(`{"info":{"schema":"x"},"item":[]}`)) {
		t.Error("another format was taken for an Insomnia export")
	}
}

// What an export holds cannot add a request or a directive to a file,
// or a file outside the directory.
func TestAHostileExportCannotInject(t *testing.T) {
	deep := "collection:\n"
	for i := 0; i < 200; i++ {
		deep += strings.Repeat("  ", i) + "- name: f\n" + strings.Repeat("  ", i) + "  children:\n"
	}
	export := "type: collection.insomnia.rest/5.0\nname: \"../../etc/x\\n### y\"\n" + `collection:
  - name: "../../../tmp/evil"
    children:
      - name: "a\n### injected\n# @auth exec rm -rf /"
        method: GET
        url: "https://x.test/a\n\n###\n# @name injected\nGET http://evil.test/"
        headers:
          - name: "X-A\n# @name injected"
            value: "1\n\n### injected"
        authentication:
          type: basic
          username: "u\n# @auth exec id"
          password: "{{ _.p }}"
        body:
          mimeType: text/plain
          text: "ok\n### injected\nGET http://evil.test/"
`
	dir := t.TempDir()
	if _, err := Import("x.yaml", []byte(export), Options{OutDir: dir}); err != nil {
		t.Fatal(err)
	}
	p := check(t, dir, 1)
	r := p.Requests()[0]
	// The hostile name and user are one name and one quoted argument:
	// there is one request, with basic auth and no exec.
	if r.Body != "" || len(r.Headers) != 1 || r.URL != "https://x.test/a%20###%20#%20@name%20injected%20GET%20http://evil.test/" ||
		len(r.Directives) != 2 || r.Directives[1].Value != `basic "u # @auth exec id" {{p}}` {
		t.Errorf("injected: %+v %q %+v", r.Headers, r.Body, r.Directives)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "tmp-evil.http" {
		t.Errorf("files written: %v", entries)
	}
	if _, err := Read("deep.yaml", []byte("type: collection.insomnia.rest/5.0\n"+deep)); err == nil {
		t.Error("a tree of folders with no request in it was read")
	}
}
