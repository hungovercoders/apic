package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The streamable HTTP transport, for an agent that is not on the same
// machine: a hosted agent, a shared development box, or a container that
// also runs the API under test. stdio stays the default. The server binds
// the loopback interface unless a bearer token guards it, because an MCP
// server runs the project's requests with the project's credentials and
// must not be reachable by whoever can route a packet to the host.

// CheckBind refuses an address outside the loopback interface unless a
// token guards the server.
func CheckBind(addr, token string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--http: %q is not host:port", addr)
	}
	if token != "" {
		return nil
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--http %s binds outside the loopback interface; set --token (or APIC_MCP_TOKEN) so only your agent can call it", addr)
}

// Handler serves the project over the MCP streamable HTTP transport,
// behind a bearer token when one is given.
func Handler(cfg Config, token string) (http.Handler, error) {
	srv, err := New(cfg)
	if err != nil {
		return nil, err
	}
	var h http.Handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, nil)
	if token != "" {
		h = requireToken(token, h)
	}
	return refuseOtherSites(h), nil
}

// refuseOtherSites answers 403 to what only a web page on another site
// would send. Without a token the server trusts whatever reaches the
// loopback interface, and the browser on this machine can: a page
// anywhere could ask it to run the project's requests, with the
// project's credentials. The browser says where such a request comes
// from, in Sec-Fetch-Site and Origin; a client that is not a browser
// sends neither and is not affected, and a page served from this
// machine (an MCP inspector, say) is let through. The SDK's handler
// already refuses a request whose Host is not this machine, which is how
// a page with a rebound name would arrive.
func refuseOtherSites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" || !localOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden: a web page on another site may not call apic mcp", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// localOrigin reports whether an Origin header is absent or names this
// machine or a private name: an IP address, localhost, or a name under
// .localhost or .internal, which no public DNS serves.
func localOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false // "null", from a sandboxed page, or nothing readable
	}
	name := strings.ToLower(u.Hostname())
	if net.ParseIP(name) != nil {
		return true
	}
	return name == "localhost" || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".internal")
}

// requireToken answers 401 to every request without the bearer token.
func requireToken(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="apic mcp"`)
			http.Error(w, "unauthorized: this apic mcp server needs its bearer token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ServeHTTP listens on addr and serves until ctx ends. ready, when set, is
// called with the bound address once the listener is up.
func ServeHTTP(ctx context.Context, cfg Config, addr, token string, ready func(string)) error {
	if err := CheckBind(addr, token); err != nil {
		return err
	}
	h, err := Handler(cfg, token)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if ready != nil {
		ready(ln.Addr().String())
	}
	hs := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { //nolint:gosec // the shutdown starts once ctx is done, so it needs its own deadline
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(shutdown)
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
