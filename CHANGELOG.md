# Changelog

What changed for people using apic, release by release. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the versions [Semantic Versioning](https://semver.org/): while apic is 0.x, a minor bump adds a command, a directive, a flag or an MCP tool, and a patch bump fixes something without changing what the binary accepts. Every release's notes on GitHub are its section here, so a change a user would notice gets a line under Unreleased in the pull request that makes it.

## [Unreleased]

## [0.8.0] - 2026-12-24

### Added

- `apic mock --dynamic` answers each request with a body made up from the response's schema, a different one each time, so a client is tried against every shape the document allows and not only its example: optional properties come and go, lists change length, each `enum` value and `oneOf` branch turns up, and numbers and strings keep to their limits and reach them. Every body is checked against the schema before it is sent, and the example is served where none can be made. `Prefer: dynamic=true` asks it of one request and `Prefer: dynamic=false` asks for the example back; `--seed` repeats a run, and the `--json` startup object gains `dynamic` and `seed`. The values are made up, not lifelike, and nothing is computed from the request.

## [0.7.0] - 2026-12-24

### Added

- `apic run --repeat <n>` runs the targets again and again on one session, and `--delay <duration>` pauses before each request after the first, in a flow, between passes and between `--data` rows. Both are bounded (1000 passes, ten minutes) and are flags only.
- `--resolve host:port:address` connects to an address of your choosing for a host, as curl's flag does, while the URL, the `Host` header and the TLS certificate check keep the host: for trying one server under the production name. It is a flag only, so a cloned project cannot redirect a request.
- New selectors for `# @assert` and `# @capture`: `body.sha256`, `body.md5` and `body.size` for the body's hash and length, and `certificate.daysLeft`, `.subject`, `.issuer`, `.notBefore` and `.notAfter` for the server's TLS certificate, so `# @assert certificate.daysLeft > 14` fails a run before a certificate expires.
- `# @import ./shared.http` gives a request file the `@name = value` variables of another, as httpyac's directive does, so a base URL is written once. Only variables come across, and only from a request file the project already loads: `apic validate` reports anything else as `bad-import`.
- `apic import` reads a HAR capture, as a browser's network panel or a proxy saves one: the API calls become named requests, one file per host, each asserting the status it got, without the page's assets and the browser's own headers. `--har-host` keeps one host.
- `apic import` reads an Insomnia export, the version 5 YAML collection and the version 4 JSON export: folders become files, the base environment becomes `$shared` and each sub-environment an environment.
- Both keep credentials out of the request files: `Authorization` and `Cookie` headers, and anything named like a secret, become variables whose values go to `http-client.private.env.json`.
- `apic run --jobs n` runs up to `n` targets at once and prints their results in the order given. Each target is a job apart from the others: it starts from a copy of the session and cookies and writes to neither, and a file's own requests still run in order.
- XPath selectors for XML and HTML bodies: `body//book[@id='b1']/title` is the text of the first node a path selects and `body.count(//book)` how many, for `# @assert` and `# @capture`. It is a part of XPath 1.0 (paths, `*`, `@attribute`, `text()` and simple predicates), read with the standard library: a document's DTD is not read, so no entity is expanded.
- TAP reports: `apic test --format tap` writes a test point per scenario, and `apic run --report results.tap` one per request, each failure with what failed under it and masked as the other reports are under `--redact`.

## [0.6.0] - 2026-12-22

One change may need action when upgrading, under Changed below: `apic mock` now refuses a request that breaks the OpenAPI document, where it used to answer anything. `--no-validate` brings the old answers back.

### Added

- `--openapi-base`, and `openapiBase:` in `apic.yaml`, say where the OpenAPI document's paths sit when the API is served under a prefix the document does not name, as a local stack serves `/_aws/execute-api/<id>/v0/beers` for `/v0/beers`. It takes a URL or a path and may hold `{{variables}}`, so `--openapi-base '{{baseUrl}}'` covers a prefix known only at run time without rewriting the document.
- A run with an OpenAPI document that checks nothing now says so. While no response has been checked, a result whose path matched none of the document's carries a warning starting `openapi: not checked: `, in the text output and in `warnings` in `--json`; `apic test` prints it once on stderr. Exit codes are unchanged.

### Changed

- `apic mock` now holds each request to the document before answering it, where it used to answer whatever it was sent: its path, query, header and cookie parameters, its body's content type and JSON schema, and that an operation with `security` was sent the credentials it names. A request that departs gets `401` when credentials are missing, else the `400` or `422` the operation documents (`400` when it documents neither), with a JSON body listing what broke. A run that passed against the mock with a request the document does not allow now fails; `apic mock --no-validate` answers as before. The `--json` startup object gains `validate`.

## [0.5.0] - 2026-12-22

One change may need action when upgrading, under Changed below: a project that installed the `api-design` and `api-security` skills keeps their old directories until they are deleted. Nothing else changes what an existing project does: responses are checked against an OpenAPI document only once `apic.yaml` or `--openapi` names one.

### Added

- Responses can be checked against the OpenAPI document that describes the API. `openapi: openapi.yaml` in `apic.yaml`, or `--openapi openapi.yaml` on any command that sends requests, checks every response's status, content type and JSON body against its operation and reports it beside the request's own assertions as `openapi GET /todos/{id}`; a response that departs from the document fails the request, exit 1. Nothing changes in the `.http` files, and a request whose path is not in the document is left alone. It applies to `apic run`, `apic test`, `apic ui`, the MCP tools and the editor; `--no-openapi` switches it off for one command. OpenAPI 3.0 and 3.1 are read. A document that cannot be used is the new `E216`.

### Changed

- The `api-design` and `api-security` skills are now `apic-design` and `apic-security`, so they no longer share a name with the generic `api-security` skill an agent may also have installed. `apic skill` and `apic skill install --skill` still accept the old names. A project that installed them before keeps the old directories under `.claude/skills` and `.agents/skills`: delete those and run `apic skill install --all` again.
- The course has a lesson on `apic mock`, lesson 10: serving an OpenAPI document as the API, asking it for any documented response with a `Prefer` header, and what a green run against it proves. It was a step of lesson 9. Lessons 10 to 13 are now 11 to 14, and their old addresses redirect.

## [0.4.0] - 2026-12-20

One change needs action when upgrading, under Security below: a script that verifies a release with `cosign` needs the new command, because the signature is now one Sigstore bundle. Nothing else changes what an existing project does: the lint rules are off until `apic.yaml` switches them on, and the new colour is only colour.

### Added

- The cookbook has a recipe for checking the events an API publishes, with [evic](https://hungovercoders.github.io/evic/): `evic init --apic` writes an `events.http` of step phrases, and a feature says which events a call caused and which it did not. apic itself is unchanged and knows nothing of evic.
- `apic validate` has lint rules, off until `apic.yaml` switches them on under `lint:`. `lint.rules` sets each to `warning`, `error` or `off`: `unnamed-request`, `no-assert` (a request that passes whatever comes back), `literal-secret` (a credential written into a header, an `# @auth` or a file variable), `literal-host` (a request line that spells out its host) and `unused-capture`. `lint.names` holds request names, and variable and capture names, to `kebab-case`, `snake_case`, `camelCase`, `PascalCase`, `SCREAMING_SNAKE_CASE` or a regular expression. Each reports under its own code at the text it is about, so `--json`, `--format github`, `--format sarif`, the editor and `validate_project` all carry it. A mistake in the section is the new `bad-lint`.
- `apic validate --strict` exits 2 when there are warnings, not only errors, and `ok` in `--json` is then `false`.
- Redaction can be asked for once instead of on every command: `redact: ci` in `apic.yaml` masks output as `--redact` does wherever the `CI` variable is set, `redact: always` everywhere, and `APIC_REDACT=1` for every command of a job. `--redact` and `--redact=false` beat both. `apic validate` reports a `redact` that is none of `always`, `ci` or `never` (`bad-redact`), and output stays redacted until it is fixed.

### Changed

- apic's colour is amber, where it was a purple-to-pink gradient. In the terminal that is the accent: the cursor and the file names in `apic ui`, the file names of `apic list`, the active environment of `apic env`, the carets `apic validate` puts under a mistake and the version. Warnings move from orange to yellow, so the two stay apart. Nothing changes in `--json` or with colour off. The site, the logo and the screenshots follow.

### Security

- `apic mcp --http` refuses a request a web page on another site sends, by its `Origin` and `Sec-Fetch-Site`, with `403`. On the loopback interface the server needs no token, so a page open in a browser on the same machine could otherwise try to have it run the project's requests. A client that is not a browser, and a page served from the machine itself, are not affected.
- `apic init` no longer writes through a symlink. A link left at one of the starter files' names, pointing at a file elsewhere, is skipped as an existing file, and `--force` replaces the link itself instead of overwriting what it points at.
- A release's signature is now one file, the Sigstore bundle `checksums.txt.sigstore.json`, in place of `checksums.txt.sig` and `checksums.txt.pem`: verify it with `cosign verify-blob --bundle`. Releases up to v0.3.0 keep their two files. [Verifying a release](https://apic.sh/verifying/) has both commands.
- apic is built with Go 1.26.12, which fixes four advisories in the standard library that apic's requests reach: three in `net/http` (GO-2026-7049, GO-2026-7051, GO-2026-7052) and one in `mime/multipart` (GO-2026-7039).
- `apic init` no longer switches the response history on: the `history: 10` line in the `apic.yaml` it writes is commented out, because a stored response body can hold a token or personal data. Uncomment it for `apic history` and `apic select`; both say so when they find it off. Existing projects and `apic demo` are unchanged.

## [0.3.0] - 2026-12-05

Three changes need action when upgrading, all under Security below: a project that uses `# @auth exec` needs `apic trust` run once (or `APIC_ALLOW_EXEC=1` in CI); `apic mcp` sends only to hosts the project's files name unless started with `--allow-host` or `--allow-any-host`; and `raw` over MCP needs `--allow-raw`.

### Added

- `apic validate` warns (`var-expansion`) about a file variable that refers to itself or fans out past what a run will expand, rather than leaving it to fail when a request uses it.
- `install.sh` reads `APIC_DOWNLOAD_BASE`, a mirror of the releases, as `install.ps1` already did.
- The Agent Skill is now a pack of three. `apic` briefs an agent on using apic as before; `api-design` on designing the HTTP API the requests call (resources and URLs, methods and status codes, problem-details errors, pagination, versioning, idempotency, caching, long-running work and the OpenAPI document, each decision proved by a request or an `apic mock`); and `api-security` on keeping it safe and showing it (the OWASP API Security Top 10 as checks, authentication, authorisation, input and resource limits, headers and CORS, secrets and logging, each a request or Gherkin scenario that fails while the control is missing). `apic skill <name>` prints one. The `apic` skill is about using apic, so `apic skill install` and `apic init` write it as before; the other two are opinions about your API, so `apic skill install --all` adds them (or `--skill <name>` picks exactly the skills wanted), `--user` writes the chosen skills under your home directory once for every project, and `apic skill --json` gained a `skills` array naming the pack. Each skill has evals under `skills/<name>/evals/` that `task agent:eval` runs with and without it.
- This changelog, on [apic.sh/changelog](https://apic.sh/changelog/) and attached to each release on GitHub as its notes, in place of a list of commits.
- `apic --version` prints what `apic version` does.

### Changed

- `# @retry`, `--retry` and `retry:` take at most 1000 attempts; more is `bad-retry` in `apic validate` and a usage error at run time.
- `apic env` labels a variable an environment inherits as `[$shared]` rather than with the environment's name.
- A request that resolved and then could not be sent reports the URL it tried (`GET http://localhost:8089/x`, and `request.url` in `--json`) rather than its template.
- `apic test`'s default output no longer ends each step with the Go function that implements it.
- `apic ui`'s response tab now sets what was sent apart from what came back: a `request` rule above the request line (and, with `H`, its headers and body), a `response` rule above the status, timings, headers and body, and a `checks` rule above the assertions and captures; the checks tab is divided the same way. The timings line breaks between words on a narrow pane instead of mid-word.
- `apic ui` puts a blank column either side of the divider between the request list and the detail pane, so neither runs into the line. The list keeps its status codes and timings in two aligned columns, drops a description before it drops a timing, and takes two fifths of the terminal (up to 52 columns) instead of a third. The tab strip shows the selected request's name whole or not at all.

### Fixed

- `apic demo` on a port other than the one its kept `http-client.env.json` points at says so, instead of leaving every request to fail (`warning` in `--json`).
- `apic demo` writes the same `.gitignore` as `apic init`, so the example project ignores its private env file, `.env` and `.apic/`.
- `apic import` says why nothing was generated when every file it would write already exists (as `api.http` does after `apic init`), names the directory to list when `-o` was given, and says which env file the requests will use.
- A file that starts with a byte order mark, as some Windows editors save it, parses as it would without one; its first line used to be misread.

### Security

- **Breaking:** `apic mcp` sends requests only to hosts the project's request and env files write out in a URL. The agent chooses a request's variables, the base URL among them, so it could be steered into sending the project's credentials elsewhere; a host that comes from a variable alone is now refused with E102, as is an auth token endpoint that is not named. `--allow-host <host[:port]>` adds one and `--allow-any-host` lifts the rule.
- **Breaking:** over MCP, `curl_request` with `raw` is refused with E203 unless the server was started with `--allow-raw`; it returned the project's live credentials to the agent. `apic curl` is unchanged.
- **Breaking:** `# @auth exec` now needs your approval as well as the project's. `auth.allowExec: true` in `apic.yaml` ships with a repository, so by itself it let a cloned project run commands as you. Run `apic trust` once in a project you trust (`--revoke` takes it back, `--show` reports it), or set `APIC_ALLOW_EXEC=1` in a CI job; until then a request with `# @auth exec` is refused with E105 and the message names the command. The approval is kept under your configuration directory, outside any project.
- `>> file` and `>>! file` refuse to save a response over the files apic, git or an agent are configured by (`apic.yaml`, the env files, `.mcp.json`, request and feature files, anything under `.git/`, `.apic/` and the like) or over an executable, so a request file cannot rewrite the project's configuration with what a server sends. `apic validate` reports such a target as `bad-save-path`.
- Expanding a variable is bounded: file variables that refer to each other more than 10,000 times, a value over 1 MiB, or a `{{$random.*}}` longer than 1 MiB are refused with E102 instead of using unbounded memory and time.
- A redirect to another host drops more than `Authorization` and `X-Api-Key`: any header whose value came from a secret or from `# @auth`, any header named like a credential, and the `Referer` (the first URL may carry an API key in its query). A 307 or 308 to another host is not followed when the request carried a secret and has a body.
- `--redact` masks the URL's `user:password@` and a secret value substituted into its path, as well as query values. `--report` files are written `0600`.
- `apic mock` and `apic import` refuse an OpenAPI document whose YAML aliases expand to millions of values, and an OAuth2 token response is read up to 1 MiB.

## [0.2.0] - 2026-10-27

### Added

- `apic mock <spec>` serves an OpenAPI 3 document as a stateless mock API on localhost, answering from the document's declared responses and examples, so the requests `apic import` wrote can be proved against the contract before the API exists. A `Prefer: code=404` header line asks for another documented response. It proves nothing about the real API: point `baseUrl` at that one when there is one.
- `apic mcp install` registers the MCP server in the project's `.mcp.json`, the project-scoped file Claude Code reads from the directory it starts in and the other clients accept in the same shape, with `--dir` and `--env` filled in from `-C` and `--env`. It merges with what the file holds, reports an identical entry as unchanged, refuses a file that is not a JSON object rather than overwriting it, and `--to .cursor/mcp.json` picks Cursor's own file.
- `apic init` writes the same `.mcp.json` into a new project, beside the Agent Skill; `--no-mcp` leaves it out, and an entry a team has changed is kept unless `--force`.
- Each release publishes apic to the [MCP registry](https://registry.modelcontextprotocol.io/) as `io.github.hungovercoders/apic`, the `ghcr.io/hungovercoders/apic` image running `apic mcp` with the project mounted at `/work`, so an MCP client that installs servers from a catalogue can find it.
- The `setup-apic` GitHub Action has a README, with a paragraph for an agent running in the job.

### Changed

- A plain (not `--json`) error written to a pipe or a log ends with one more line saying `--json` prints it as one object to branch on, since the reader there is more often a script or an agent than a person. A terminal never shows the line, and `apic ui`, which refuses `--json`, never prints it.

## [0.1.4] - 2026-10-25

### Added

- E201 unknown request and E204 unknown environment suggest the closest known names, in the message and as `suggestions` in the `--json` error object, and every error shows the catalogue's hint under it.
- `apic init` and `apic demo` take an empty directory as the target, and every command's `--help` has examples.
- In the terminal UI, `E` steps to the previous environment, and the arrow keys move through the list while a filter is being typed.
- The licence and third-party notices ship in every archive, package and the image.

### Changed

- The user docs moved to [apic.sh](https://apic.sh/), with the course, `llms.txt` and `llms-full.txt` for agents, and a privacy page.

### Fixed

- Ctrl-C cancels a run cleanly, with exit 3 and E305, instead of leaving a half-written session.
- The terminal UI stops reading the keyboard while an editor it opened runs, and passes `--wait` to VS Code; four rendering fixes, and VT output on the Windows console; keys the filter prompt ignores no longer reset the cursor.
- `apic list` lines up its columns across the files of a project and never pads the end of a line.

## [0.1.1] to [0.1.3] - 2026-10-10

The release pipeline only: the Homebrew cask's tap token reached goreleaser. The binary did not change.

## [0.1.0] - 2026-10-10

The first release: `.http` files run from the terminal, CI or an AI agent, with one static binary for Linux, macOS and Windows.

- `apic run` with environments from `http-client.env.json`, variables from flags, the shell, the private env file and `.env`, captured values that persist in `.apic/session.json`, `# @ref` dependencies, assertions, retries, polling, redirects that drop credentials and a per-host TLS setting; a file runs in order as a flow.
- `--json` output with a stable shape and exit codes 0, 1, 2 and 3, an error catalogue with a code, a hint and a URL for every error, and `--dry-run`, `--body-only`, `--body-limit` and `--redact`.
- Authentication: bearer, basic, AWS SigV4 from apic's own signer, OAuth2 client credentials, device code and authorisation code, and a command's output.
- `apic test` runs Gherkin features against the project's requests with a built-in vocabulary and `# @step` phrases.
- `apic list`, `describe`, `env`, `session`, `history`, `history diff`, `select`, `validate`, `fmt`, `curl`, `snippet` and `import` from OpenAPI 3, Postman collections and curl commands.
- `apic mcp`, an MCP server over stdio or HTTP, and `apic lsp`, a language server for any editor; the VS Code extension drives the binary.
- `apic ui`, a terminal UI with its own terminal layer, and `apic demo`, an offline API and project to try everything on.
- `apic skill` and `apic init` carry the Agent Skill that briefs an AI agent on all of the above.

[Unreleased]: https://github.com/hungovercoders/apic/compare/v0.8.0...HEAD
[0.8.0]: https://github.com/hungovercoders/apic/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/hungovercoders/apic/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/hungovercoders/apic/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/hungovercoders/apic/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/hungovercoders/apic/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/hungovercoders/apic/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/hungovercoders/apic/compare/v0.1.4...v0.2.0
[0.1.4]: https://github.com/hungovercoders/apic/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/hungovercoders/apic/compare/v0.1.2...v0.1.3
[0.1.1]: https://github.com/hungovercoders/apic/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/hungovercoders/apic/releases/tag/v0.1.0
