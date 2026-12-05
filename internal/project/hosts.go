package project

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hungovercoders/apic/internal/env"
)

// reURLHost finds the authority of an http or https URL in a file's text.
// A placeholder is not a host, so `https://{{host}}/` names nothing.
var reURLHost = regexp.MustCompile(`(?i)\b(https?)://([^/\s"'<>?#{}\\]+)`)

// NamedHosts is every host the project's own files write out in an http or
// https URL: the request files and the env files (`http-client.env.json`,
// its private twin and `.env`). Each is in the form HostKey gives.
//
// It is what the project can be said to have asked to talk to. A server
// that sends the project's requests for someone else (apic mcp) uses it to
// refuse a host that only its caller named.
func (p *Project) NamedHosts() map[string]bool {
	hosts := map[string]bool{}
	paths := []string{env.PublicFile, env.PrivateFile, env.DotEnvFile}
	for _, f := range p.Files {
		paths = append(paths, filepath.FromSlash(f.Path))
	}
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(p.Root, rel)) //nolint:gosec // the project's own request and env files
		if err != nil {
			continue
		}
		for _, m := range reURLHost.FindAllStringSubmatch(string(data), -1) {
			if u, err := url.Parse(strings.ToLower(m[1]) + "://" + m[2]); err == nil && u.Hostname() != "" {
				hosts[HostKey(u)] = true
			}
		}
	}
	return hosts
}

// HostKey is a URL's host as NamedHosts records it: lower case, with the
// port unless it is the scheme's default, and without any user name.
func HostKey(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if port == "" || (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		return host
	}
	return host + ":" + port
}
