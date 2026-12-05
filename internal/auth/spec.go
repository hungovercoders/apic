// Package auth applies authentication to outgoing requests, driven by the
// `# @auth <type> [args]` directive or the `auth.default` setting in
// apic.yaml. Supported types: none, bearer, basic,
// apikey, digest, aws, oauth2, exec.
package auth

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Spec is a parsed `# @auth` value. Args holds positional arguments and
// Options holds key=value arguments; both may still contain {{placeholders}}
// until the runner renders them.
type Spec struct {
	Type    string
	Args    []string
	Options map[string]string
	Raw     string
}

// Types lists the supported auth types with a one-line description.
var Types = map[string]string{ //nolint:gosec // help text naming the clientSecret and password options, not credentials
	"none":   "send no credentials (overrides a project default)",
	"bearer": "bearer <token>: Authorization: Bearer <token>",
	"basic":  "basic <user> <password>: HTTP basic auth",
	"apikey": "apikey <key> [header=X-Api-Key] [query=name] [prefix=..]: send the key as a header (default X-Api-Key, no prefix) or a query parameter",
	"digest": "digest <user> <password>: HTTP digest auth (RFC 7616), answering the server's challenge",
	"aws":    "aws [service=execute-api] [region=..] [profile=..]: AWS Signature V4 using the SDK credential chain",
	"oauth2": "oauth2 tokenUrl=.. clientId=.. [clientSecret=..] [grant=client_credentials|password|device_code|authorization_code] [scope=..] [username=..] [password=..] [audience=..] [deviceUrl=..] [authUrl=..] [redirectPort=..] [redirectUrl=http://localhost:<port>/<path>] [clientAuth=body|basic]",
	"exec":   "exec <command> [args..] [header=Authorization] [prefix=Bearer] [ttl=10m]: use a command's stdout as the token (needs auth.allowExec in apic.yaml and apic trust)",
}

// Parse splits an auth spec such as `basic {{user}} {{password}}` or
// `aws service=execute-api region=eu-west-2`.
func Parse(raw string) (*Spec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("@auth needs a type: one of %s", strings.Join(typeNames(), ", "))
	}
	fields, err := split(raw)
	if err != nil {
		return nil, fmt.Errorf("@auth %q: %w", raw, err)
	}
	s := &Spec{Type: strings.ToLower(fields[0]), Options: map[string]string{}, Raw: raw}
	if _, ok := Types[s.Type]; !ok {
		return nil, fmt.Errorf("@auth: unknown type %q (one of %s)", fields[0], strings.Join(typeNames(), ", "))
	}
	// Only aws, oauth2, exec and apikey take key=value options: a bearer
	// token or a basic password containing '=' (base64 padding, say) is a
	// value. exec and apikey keep an unknown k=v positional for the same
	// reason: a command word or an API key may contain '='.
	takesOptions := s.Type == "aws" || s.Type == "oauth2" || s.Type == "exec" || s.Type == "apikey"
	for _, f := range fields[1:] {
		if k, v, ok := strings.Cut(f, "="); ok && takesOptions && (s.Type != "exec" || isExecOption(k)) && (s.Type != "apikey" || isAPIKeyOption(k)) && isIdent(k) {
			s.Options[k] = v
			continue
		}
		s.Args = append(s.Args, f)
	}
	return s, s.check()
}

func (s *Spec) check() error {
	switch s.Type {
	case "none":
		if len(s.Args) > 0 || len(s.Options) > 0 {
			return fmt.Errorf("@auth none takes no arguments")
		}
	case "bearer":
		if len(s.Args) != 1 {
			return fmt.Errorf("@auth bearer needs exactly one argument: the token")
		}
	case "basic", "digest":
		if len(s.Args) != 2 {
			return fmt.Errorf("@auth %s needs two arguments: user and password", s.Type)
		}
	case "apikey":
		return s.checkAPIKey()
	case "aws":
		return s.checkAWS()
	case "oauth2":
		return s.checkOAuth2()
	case "exec":
		if len(s.Args) == 0 {
			return fmt.Errorf("@auth exec needs a command")
		}
	}
	return nil
}

func (s *Spec) checkAPIKey() error {
	if len(s.Args) != 1 {
		return fmt.Errorf("@auth apikey needs exactly one argument: the key (then header=, query= or prefix=)")
	}
	if s.Options["header"] != "" && s.Options["query"] != "" {
		return fmt.Errorf("@auth apikey: header= and query= are alternatives; give one")
	}
	return nil
}

func (s *Spec) checkAWS() error {
	if len(s.Args) > 0 {
		return fmt.Errorf("@auth aws takes only key=value options (service, region, profile)")
	}
	for _, k := range s.optionKeys() {
		if k != "service" && k != "region" && k != "profile" {
			return fmt.Errorf("@auth aws: unknown option %q", k)
		}
	}
	return nil
}

// oauth2Options are the keys @auth oauth2 accepts.
var oauth2Options = map[string]bool{
	"tokenUrl": true, "clientId": true, "clientSecret": true, "grant": true, "scope": true,
	"username": true, "password": true, "audience": true, "deviceUrl": true, "authUrl": true,
	"redirectPort": true, "redirectUrl": true, "clientAuth": true,
}

func (s *Spec) checkOAuth2() error {
	if len(s.Args) > 0 {
		return fmt.Errorf("@auth oauth2 takes only key=value options")
	}
	if s.Options["tokenUrl"] == "" {
		return fmt.Errorf("@auth oauth2 needs tokenUrl=")
	}
	if s.Options["clientId"] == "" {
		return fmt.Errorf("@auth oauth2 needs clientId=")
	}
	if err := s.checkGrant(); err != nil {
		return err
	}
	for _, k := range s.optionKeys() {
		if !oauth2Options[k] {
			return fmt.Errorf("@auth oauth2: unknown option %q", k)
		}
	}
	if ca := s.Options["clientAuth"]; ca != "" && ca != "body" && ca != "basic" {
		return fmt.Errorf("@auth oauth2: clientAuth must be body or basic")
	}
	return nil
}

// checkGrant checks the options the oauth2 grant needs.
func (s *Spec) checkGrant() error {
	switch g := s.grant(); g {
	case "client_credentials":
	case "password":
		if s.Options["username"] == "" || s.Options["password"] == "" {
			return fmt.Errorf("@auth oauth2 grant=password needs username= and password=")
		}
	case "device_code":
		if s.Options["deviceUrl"] == "" {
			return fmt.Errorf("@auth oauth2 grant=device_code needs deviceUrl=")
		}
	case "authorization_code":
		return s.checkAuthorizationCode()
	default:
		return fmt.Errorf("@auth oauth2: unknown grant %q (client_credentials, password, device_code or authorization_code)", g)
	}
	return nil
}

func (s *Spec) checkAuthorizationCode() error {
	if s.Options["authUrl"] == "" {
		return fmt.Errorf("@auth oauth2 grant=authorization_code needs authUrl=")
	}
	if p := s.Options["redirectPort"]; p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 0 || n > 65535 {
			return fmt.Errorf("@auth oauth2: redirectPort must be a port number, not %q", p)
		}
	}
	if u := s.Options["redirectUrl"]; u != "" {
		if _, _, err := redirectTarget(u); err != nil {
			return fmt.Errorf("@auth oauth2: %w", err)
		}
		if s.Options["redirectPort"] != "" {
			return fmt.Errorf("@auth oauth2: redirectUrl and redirectPort are alternatives; give one")
		}
	}
	return nil
}

func (s *Spec) grant() string {
	if g := s.Options["grant"]; g != "" {
		return g
	}
	return "client_credentials"
}

func isExecOption(k string) bool {
	return k == "header" || k == "prefix" || k == "ttl"
}

func isAPIKeyOption(k string) bool {
	return k == "header" || k == "query" || k == "prefix"
}

// APIKeyPlacement reports where an apikey spec puts the key: the header
// name (default X-Api-Key) or the query parameter, for describe and the
// curl export.
func (s *Spec) APIKeyPlacement() (header, query string) {
	if q := s.Options["query"]; q != "" {
		return "", q
	}
	if h := s.Options["header"]; h != "" {
		return h, ""
	}
	return "X-Api-Key", ""
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return true
}

func typeNames() []string {
	names := make([]string, 0, len(Types))
	for n := range Types {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// split tokenises on whitespace, honouring single and double quotes so that
// values with spaces can be written as key="a b".
func split(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inWord := false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote = c
			inWord = true
		case c == ' ' || c == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}

// Render returns a copy of the spec with fn applied to every argument and
// option value (used to substitute {{placeholders}}).
func (s *Spec) Render(fn func(string) (string, error)) (*Spec, error) {
	out := &Spec{Type: s.Type, Options: map[string]string{}, Raw: s.Raw}
	for _, a := range s.Args {
		v, err := fn(a)
		if err != nil {
			return nil, err
		}
		out.Args = append(out.Args, v)
	}
	for _, k := range s.optionKeys() {
		v, err := fn(s.Options[k])
		if err != nil {
			return nil, err
		}
		out.Options[k] = v
	}
	return out, nil
}

// Texts returns every string in the spec that may contain placeholders:
// the arguments in order, then the options by name, so describe lists
// their variables the same way every run.
func (s *Spec) Texts() []string {
	out := append([]string(nil), s.Args...)
	for _, k := range s.optionKeys() {
		out = append(out, s.Options[k])
	}
	return out
}

// optionKeys is the option names in sorted order. Go randomises map
// order, and anything a user sees (a variable list, which unknown option
// an error names, which placeholder a render fails on) must not change
// from run to run.
func (s *Spec) optionKeys() []string {
	keys := make([]string, 0, len(s.Options))
	for k := range s.Options {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
