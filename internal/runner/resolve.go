package runner

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// --resolve sends the connections for one host and port to an address
// of the caller's choosing, as curl's flag of that name does: the
// request still names the host, in its URL, its Host header and the
// certificate TLS checks, so a staging address can be tried under the
// production name. It is a flag and nothing else. A request file or an
// apic.yaml that could say where a hostname leads could send a token
// meant for one server to another.
//
// A host it names is connected to directly, whatever proxy is set.

// parseResolve reads --resolve values, "host:port:address", into the
// address to dial for each "host:port".
func parseResolve(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, v := range values {
		host, rest, ok := strings.Cut(v, ":")
		port, addr, ok2 := strings.Cut(rest, ":")
		n, err := strconv.Atoi(port)
		addr = strings.TrimSuffix(strings.TrimPrefix(addr, "["), "]")
		if !ok || !ok2 || host == "" || addr == "" || err != nil || n < 1 || n > 65535 || strings.ContainsAny(host+addr, "/@ \t") {
			return nil, usagef(CodeFlag, "--resolve %q: expected host:port:address, e.g. api.example.com:443:10.0.0.5", v)
		}
		out[net.JoinHostPort(strings.ToLower(host), port)] = net.JoinHostPort(addr, port)
	}
	return out, nil
}

// dialResolved dials as the default transport does, except that a host
// and port --resolve names are dialled at the address it gives.
func dialResolved(resolve map[string]string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, port, err := net.SplitHostPort(addr); err == nil {
			if to, ok := resolve[net.JoinHostPort(strings.ToLower(host), port)]; ok {
				addr = to
			}
		}
		return d.DialContext(ctx, network, addr)
	}
}

// direct sends a request for a host --resolve names straight to the
// address given, past any proxy: a proxy would look the name up itself,
// and the address would mean nothing.
func direct(resolve map[string]string, proxy func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		port := req.URL.Port()
		if port == "" {
			port = "80"
			if req.URL.Scheme == "https" {
				port = "443"
			}
		}
		if _, ok := resolve[net.JoinHostPort(strings.ToLower(req.URL.Hostname()), port)]; ok || proxy == nil {
			return nil, nil
		}
		return proxy(req)
	}
}
