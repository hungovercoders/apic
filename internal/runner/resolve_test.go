package runner

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hungovercoders/apic/internal/project"
)

func resolveRunner(t *testing.T, opts Options, files map[string]string) *Runner {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := project.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	opts.NoSession = true
	r, err := New(p, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// --resolve sends a host's connections to another address and leaves
// the request as it was: the Host header still names the host.
func TestResolveDialsTheAddressAndKeepsTheHost(t *testing.T) {
	var host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host = r.Host
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	r := resolveRunner(t, Options{Resolve: []string{"API.example.test:" + port + ":127.0.0.1", "other.example.test:1:[::1]"}},
		map[string]string{"a.http": "# @name a\nGET http://api.example.test:" + port + "/x\n"})
	req, _ := r.Project.Lookup("a")
	res, err := r.Run(context.Background(), req)
	if err != nil || res.Response.Status != 200 {
		t.Fatalf("run: %v %+v", err, res)
	}
	if host != "api.example.test:"+port {
		t.Errorf("Host = %q", host)
	}
	if res.Request.URL != "http://api.example.test:"+port+"/x" {
		t.Errorf("the result's URL = %q", res.Request.URL)
	}
}

// TLS is still checked against the host in the URL: an address whose
// certificate is for another name is refused, and one whose certificate
// is for that name is accepted.
func TestResolveStillVerifiesTheHost(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	cert := srv.Certificate()
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := x509.ParseCertificate(cert.Raw); err != nil {
		t.Fatal(err)
	}
	run := func(name string) (*Result, error) {
		r := resolveRunner(t, Options{CACert: ca, Resolve: []string{name + ":" + u.Port() + ":127.0.0.1"}},
			map[string]string{"a.http": "# @name a\nGET https://" + name + ":" + u.Port() + "/\n"})
		req, _ := r.Project.Lookup("a")
		return r.Run(context.Background(), req)
	}
	// httptest's certificate is for example.com, not for this name.
	if _, err := run("not-on-the-certificate.test"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("a certificate for another name was accepted: %v", err)
	}
	if res, err := run("example.com"); err != nil || res.Response.Status != 200 {
		t.Errorf("the certificate's own name: %v", err)
	}
}

func TestResolveRefusesWhatItCannotRead(t *testing.T) {
	for _, bad := range []string{"", "host", "host:443", "host:https:1.2.3.4", "host:0:1.2.3.4", "host:70000:1.2.3.4", ":443:1.2.3.4", "host:443:", "host:443:http://x", "user@host:443:1.2.3.4"} {
		if _, err := parseResolve([]string{bad}); err == nil || ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "expected host:port:address") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	got, err := parseResolve([]string{"A.test:443:[2001:db8::1]"})
	if err != nil || got["a.test:443"] != "[2001:db8::1]:443" {
		t.Errorf("an IPv6 address: %v %v", got, err)
	}
}

// A host --resolve names is reached directly: a proxy would look the
// name up itself. Other hosts still go through the proxy.
func TestResolvedHostsBypassTheProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	r := resolveRunner(t, Options{Proxy: "http://127.0.0.1:1", Resolve: []string{"api.example.test:" + port + ":127.0.0.1"}},
		map[string]string{"a.http": "# @name a\nGET http://api.example.test:" + port + "/\n\n###\n# @name b\nGET http://other.example.test:" + port + "/\n"})
	a, _ := r.Project.Lookup("a")
	if res, err := r.Run(context.Background(), a); err != nil || res.Response.Status != 200 {
		t.Errorf("the resolved host: %v", err)
	}
	b, _ := r.Project.Lookup("b")
	if _, err := r.Run(context.Background(), b); err == nil {
		t.Error("a host that is not resolved did not go through the proxy")
	}
}

// A response over TLS has its certificate for the selectors, also when
// --insecure skipped the check: they report what the server presented.
func TestCertificateSelectorsReadTheServersCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello\n")) }))
	defer srv.Close()
	r := resolveRunner(t, Options{Insecure: true}, map[string]string{"a.http": "# @name a\n# @assert certificate.daysLeft > 30\n# @assert certificate.subject contains Acme\n# @assert body.sha256 == 5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03\n# @capture expires = certificate.notAfter\nGET " + srv.URL + "/\n"})
	req, _ := r.Project.Lookup("a")
	res, err := r.Run(context.Background(), req)
	if err != nil || !res.OK {
		t.Fatalf("run: %v %+v", err, res.Asserts)
	}
	if !strings.HasPrefix(res.Captures["expires"], "20") || !strings.HasSuffix(res.Captures["expires"], "Z") {
		t.Errorf("notAfter = %q", res.Captures["expires"])
	}
	// Over plain HTTP there is none, and the assertion fails.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer plain.Close()
	r = resolveRunner(t, Options{}, map[string]string{"a.http": "# @name a\n# @assert certificate.daysLeft > 30\nGET " + plain.URL + "/\n"})
	req, _ = r.Project.Lookup("a")
	if res, err := r.Run(context.Background(), req); err != nil || res.OK {
		t.Errorf("no certificate passed: %v", err)
	}
}

// XPath selectors assert on and capture from an XML body.
func TestXPathSelectorsInARun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<rss><channel><title>Example news</title><item><guid>g-1</guid></item><item><guid>g-2</guid></item></channel></rss>`))
	}))
	defer srv.Close()
	r := resolveRunner(t, Options{}, map[string]string{"a.http": "# @name feed\n# @assert body.count(//item) == 2\n# @assert body/rss/channel/title == Example news\n# @assert body//item[2]/guid == g-2\n# @assert body//missing not exists\n# @capture first = body//item[1]/guid\nGET " + srv.URL + "/feed.xml\n"})
	req, _ := r.Project.Lookup("feed")
	res, err := r.Run(context.Background(), req)
	if err != nil || !res.OK || res.Captures["first"] != "g-1" {
		t.Fatalf("run: %v ok=%v asserts=%+v captures=%v", err, res.OK, res.Asserts, res.Captures)
	}
	// A path apic does not read is a validate error, before anything is sent.
	r = resolveRunner(t, Options{}, map[string]string{"a.http": "# @name bad\n# @assert body/a/following-sibling::b == 1\nGET " + srv.URL + "/\n"})
	found := false
	for _, d := range r.Project.Validate() {
		found = found || strings.Contains(d.Message, "not supported")
	}
	if !found {
		t.Errorf("validate accepted an axis: %+v", r.Project.Validate())
	}
}
