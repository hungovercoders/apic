package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// Cache stores tokens between invocations (backed by the apic session).
type Cache interface {
	Get(key string) (string, bool)
	Set(key, value string) error
}

// Env is what Apply needs from the caller.
type Env struct {
	Cache     Cache
	Client    *http.Client // used for token endpoints
	AllowExec bool
	// ExecTrusted is the user's own approval of the project (apic trust, or
	// APIC_ALLOW_EXEC): AllowExec comes from a file the project ships, so
	// by itself it would let a cloned repository approve itself.
	ExecTrusted bool
	Stderr      io.Writer // device-code and browser sign-in prompts
	Now         func() time.Time
	// Interactive says a person is at a terminal, so a grant that needs a
	// browser may start one; false under --json, in MCP and in tests.
	Interactive bool
	// OpenBrowser opens a URL for the person; nil means the system's
	// opener. Tests inject one that visits the URL themselves.
	OpenBrowser func(url string) error
}

func (e *Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Apply adds credentials to req according to a rendered spec. body is the
// request body as sent (needed for AWS payload hashing).
func Apply(ctx context.Context, s *Spec, req *http.Request, body []byte, env *Env) error {
	switch s.Type {
	case "none":
		return nil
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+s.Args[0])
	case "basic":
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(s.Args[0]+":"+s.Args[1])))
	case "apikey":
		key := s.Options["prefix"] + s.Args[0]
		if header, query := s.APIKeyPlacement(); query != "" {
			// Appended to the query as written: rebuilding it would
			// reorder and re-encode what the file says.
			pair := url.QueryEscape(query) + "=" + url.QueryEscape(key)
			if req.URL.RawQuery == "" {
				req.URL.RawQuery = pair
			} else {
				req.URL.RawQuery += "&" + pair
			}
		} else {
			req.Header.Set(header, key)
		}
	case "digest":
		// Answered on the wire by a DigestTransport, since the server's
		// challenge is only known once the request has been sent; the
		// runner wraps the client's transport for a digest spec.
		return nil
	case "aws":
		return applyAWS(ctx, s, req, body, env)
	case "oauth2":
		tok, err := oauth2Token(ctx, s, env)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	case "exec":
		return applyExec(ctx, s, req, env)
	default:
		return fmt.Errorf("unknown auth type %q", s.Type)
	}
	return nil
}

func applyAWS(ctx context.Context, s *Spec, req *http.Request, body []byte, env *Env) error {
	settings, err := resolveAWS(ctx, s)
	if err != nil {
		return err
	}
	service := s.Options["service"]
	if service == "" {
		service = "execute-api"
	}
	SignSigV4(req, body, settings.Creds, service, settings.Region, env.now())
	return nil
}

func applyExec(ctx context.Context, s *Spec, req *http.Request, env *Env) error {
	if !env.AllowExec {
		return fmt.Errorf("@auth exec is disabled: set `auth:\n  allowExec: true` in apic.yaml to let request files run %q", strings.Join(s.Args, " "))
	}
	if !env.ExecTrusted {
		return fmt.Errorf("@auth exec needs your approval: this project asks to run %q; if you trust it, run `apic trust` once (or set APIC_ALLOW_EXEC=1 where nobody can, such as CI)", strings.Join(s.Args, " "))
	}
	header := s.Options["header"]
	if header == "" {
		header = "Authorization"
	}
	prefix, hasPrefix := s.Options["prefix"]
	if !hasPrefix {
		prefix = "Bearer"
	}
	key := "$exec:" + hashKey(strings.Join(s.Args, "\x00"))
	var ttl time.Duration
	if t := s.Options["ttl"]; t != "" {
		d, err := time.ParseDuration(t)
		if err != nil {
			return fmt.Errorf("@auth exec: bad ttl %q", t)
		}
		ttl = d
	}
	var token string
	if ttl > 0 && env.Cache != nil {
		if raw, ok := env.Cache.Get(key); ok {
			if c, err := decodeToken(raw); err == nil && c.ExpiresAt.After(env.now()) {
				token = c.AccessToken
			}
		}
	}
	if token == "" {
		// The command comes from the project's own .http file and only runs
		// when apic.yaml opts in with auth.allowExec and the user has approved
		// the project; see the gate above.
		cmd := exec.CommandContext(ctx, s.Args[0], s.Args[1:]...) //nolint:gosec // operator-supplied by design, gated by auth.allowExec; nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("@auth exec %s: %w: %s", s.Args[0], err, strings.TrimSpace(stderr.String()))
		}
		token = strings.TrimSpace(string(out))
		if token == "" {
			return fmt.Errorf("@auth exec %s: command printed nothing", s.Args[0])
		}
		if ttl > 0 && env.Cache != nil {
			if err := env.Cache.Set(key, encodeToken(cachedToken{AccessToken: token, ExpiresAt: env.now().Add(ttl)})); err != nil {
				return err
			}
		}
	}
	if prefix != "" {
		token = prefix + " " + token
	}
	req.Header.Set(header, token)
	return nil
}

func hashKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
