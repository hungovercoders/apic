# Security policy

apic handles credentials: API tokens, AWS keys, OAuth2 client secrets and
whatever else a `.http` file needs to authenticate. It reads them from files,
holds them in memory, caches them on disk and prints them to terminals and CI
logs. Bugs in any of that are worth reporting.

## Reporting a vulnerability

**Please do not open a public issue.**

Use GitHub's private advisory form:
<https://github.com/hungovercoders/apic/security/advisories/new>

It lets you share details with the maintainer without the report being public,
and it becomes the advisory if a fix ships.

Useful things to include: the apic version (`apic version`), what you did, what
happened, and what an attacker gets out of it. A `.http` file that reproduces it
is ideal — please redact your own credentials from it first.

You should get an acknowledgement within a week. apic is maintained by one
person in their own time, so please read that as a genuine best effort rather
than a service-level commitment.

## Scope

In scope, and the areas most worth looking at:

- **A credential reaching somewhere it should not.** Printed in output that is
  not masked, written to a file that is not `0600`, sent to a host that was not
  the one addressed, or handed to an AI agent over the MCP server.
- **`--redact` failing to redact.** It is meant to make output safe to store in
  a CI log.
- **The MCP server serving something it should not.** It exposes a project to
  an LLM; it should serve that project's `.http` files and nothing else.
- **Path traversal** out of the project root, via `< ./body-file` references,
  MCP resource URIs or `apic import` output paths.
- **Auth correctness** — the AWS SigV4 signer and the OAuth2 token cache are
  both hand-written.
- **The release pipeline**, including anything that would let someone else
  produce an artifact that verifies as ours.

Out of scope:

- Running an untrusted `.http` file. A `.http` file is executable input: it can
  make apic send any request anywhere. Treat a `.http` file the way you
  would treat a shell script. `# @auth exec` runs a command, so it needs both
  `auth.allowExec` in the project's `apic.yaml` and the approval of whoever
  runs it (`apic trust`, kept outside the project, or `APIC_ALLOW_EXEC`); a
  way to run a command without that approval is in scope.
- A request file reading what the process can: any environment variable
  (`{{$processEnv NAME}}`, `{{$env.NAME}}`) and any file inside the project
  (`< ./file`). That is the format, shared with REST Client; the site's
  [format page](https://apic.sh/format/#what-a-request-file-can-reach) says
  so. Reading a file outside the project is in scope.
- `--insecure`, which disables TLS verification because you asked it to.
- Vulnerabilities in a dependency with no path to reaching apic. CI runs
  `govulncheck`, which reports only what the binary actually calls; a finding it
  flags is in scope, one it dismisses generally is not.

## Verifying a release

Every release is signed, and each archive ships an SBOM. Checking a download
before you trust it is documented in
[verifying a release](https://apic.sh/verifying/).

## What apic does to protect credentials

Not a guarantee, but it is what the current design intends, and a gap between
this list and the behaviour is a bug worth reporting:

- The private env file, `.apic/session.json` and the cookie jar
  `.apic/cookies.json` are written `0600`, in a `0700` directory that
  gitignores itself. `apic init` gitignores every credential file
  it knows about.
- Response history (`history: N` in `apic.yaml`) is off unless the project
  sets it, because a response body can hold personal data or a token. The
  project `apic init` writes carries the line commented out; only
  `apic demo`, whose API is fake, sets `history: 10`. When it is on, each entry is stored the way `apic run --json`
  prints it, with sensitive headers masked and everything masked for a
  `--redact` run, `0600` under `.apic/history`. `apic history clear
  --every-env` removes it.
- Sensitive request headers (`Authorization`, `Cookie`, API-key headers) and
  sensitive response headers (`Set-Cookie`, `WWW-Authenticate`) are masked in
  output whether or not `--redact` is passed.
- `--redact` additionally masks both bodies, every header value, query values,
  the URL's `user:password@` and secrets substituted into its path,
  captured values and assertion values, keeping only status, timing and
  pass/fail — so a redacted run is safe to store but not useful for chaining.
  It is off unless asked for, because a script reading the output needs the
  values; `redact: ci` in `apic.yaml` asks for it wherever `CI` is set, and
  `APIC_REDACT=1` for a whole job.
- A captured token stays in `.apic/session.json`, in plain text, until it is
  replaced or `apic session clear` removes it. Anything running as the same
  user can read it. `--no-session` keeps it in memory only, which is the
  setting for production credentials and for a runner that keeps its
  workspace.
- When a redirect leaves the host originally addressed, the credential
  headers are dropped: the well-known ones, any whose value came from a
  secret or from `# @auth`, any named like a credential, and the `Referer`.
  A 307 or 308 to another host is not followed when the request carried a
  secret and has a body.
- A `>> file` cannot replace the project's configuration, its request files,
  anything under `.git/` or `.apic/`, or an executable.
- `apic curl --redact` emits shell placeholders rather than live credentials.
- The MCP server serves only the project's own `.http` files. It sends the
  project's requests, with the project's credentials, only to hosts the
  project's request and env files name, whatever variables its caller
  passes, unless it was started with `--allow-host` or `--allow-any-host`;
  and `curl_request` returns live credentials only on a server started with
  `--allow-raw`. The site's
  [agents page](https://apic.sh/agents/#what-the-server-hands-an-agent)
  spells this out.
- Over HTTP (`apic mcp --http`) the server binds the loopback interface
  unless a bearer token guards it; it refuses to listen on any other
  interface without `--token` or `APIC_MCP_TOKEN`, and answers every
  request without the token with `401`.
