---
title: "How apic compares"
description: "How apic compares with Taskfile and curl, REST Client and the JetBrains HTTP Client, ijhttp, Kulala.nvim, httpyac, Bruno, Hurl and Postman, honestly, with links to the migration guides."
---
apic is deliberately narrow: run `.http` files anywhere, for humans and
agents, from one static binary. This page is an honest look at where that
lands against the tools you might otherwise use. To move a project across,
see the migration guides: from [Postman](migrate/postman.md),
[Bruno](migrate/bruno.md), [Hurl](migrate/hurl.md),
[httpyac](migrate/httpyac.md), and [curl and Taskfile](migrate/curl.md).

## The short answer

- **You have curl commands in a Taskfile, a Makefile or a wiki.** apic replaces them: the requests move into `.http` files and gain environments, a kept token, assertions and `--json`. [More](#against-taskfile--curl).
- **You send `.http` files from VS Code, JetBrains or Neovim.** Keep doing that. apic runs the same files in the terminal, in CI and for agents; it is a partner, not a replacement. [More](#against-vs-code-rest-client-and-jetbrains-http-client).
- **You use httpyac.** It is the closest tool and the richer one. Choose apic where Node is not welcome, or where an agent needs state between calls and an MCP server. [More](#against-httpyac).
- **You use Bruno or Postman.** They are full products with a GUI and scripting. Choose apic if you want plain files your editor already understands, and one binary that an agent or a CI job can run. [Bruno](#against-bruno), [Postman](#against-postman).
- **You use Hurl.** It is the closest single binary and stronger on protocol detail. Choose apic for the `.http` format, editor support, a session that persists and MCP. [More](#against-hurl).

## Summary

"Editors" is VS Code REST Client and the JetBrains HTTP Client inside the
IDE; `ijhttp` is JetBrains' command-line runner for the same files, and
[Kulala.nvim](https://github.com/mistweaverco/kulala.nvim) runs them in
Neovim. The other tools' cells follow their own documentation as of
September 2026; they move fast, so a correction is a welcome pull request.

| | apic | Taskfile + curl | Editors | ijhttp | Kulala.nvim | httpyac | Bruno | Hurl |
|---|---|---|---|---|---|---|---|---|
| Runs with nothing installed but a binary | yes | curl is everywhere | editor only | needs a JVM (or Docker) | needs Neovim and curl | needs Node | needs Node for the CLI | yes |
| Request files editors can send with a click | yes (`.http`) | no | yes (`.http`) | yes (`.http`) | yes (`.http`) | yes (`.http`) | Bruno app / extension (`.bru`) | no |
| Environments | env files, `.env`, shell, `--var` | shell vars | env files | env files | env files, `.env` | env files, `.env` | yes | `--variables-file` |
| Capture and reuse values | yes, and persisted between runs | shell plumbing | in-editor only | JS handlers, in one run | request references and scripts, in the editor | yes, in one run | JS scripts, in one run | yes, in one run |
| Assertions | yes: JSONPath filters, XPath over XML and HTML, types, length, JSON Schema, body hashes, certificate expiry | none | none (JetBrains: JS) | JS (`client.test`) | JS or Lua | yes, plus JS | yes | yes |
| Structured output for programs | JSON per request, NDJSON for flows, stable error codes | curl's | no | JUnit report | no | `--json`, JUnit | reports (JSON, JUnit, HTML) | JSON report |
| Discovery (`list`, `describe`) | yes | `task --list` | file tree | no | in the editor | no | GUI | no |
| Never prompts | yes | yes | n/a | yes | n/a | picker unless `--all`/`--name` | yes | yes |
| MCP server for agents | yes | no | no | no | no | no | no | no |
| Gherkin features without a Cucumber runtime | yes (`apic test`) | no | no | no | no | no | no | no |
| Data-driven runs | yes (`run --data`) | shell loop | no | no | no | `@loop` | CSV and JSON in the CLI | no |
| OpenAPI import | yes | no | no | no | no | no | yes | no |
| Postman, Insomnia and HAR import | yes (`apic import`: Postman with environments and simple tests, Insomnia with environments, a HAR capture with its credentials moved to variables) | no | no | no | no | no | yes | no |
| curl export and import | yes, plus HTTPie, PowerShell, Python, JavaScript and Go snippets | is curl | yes | no | yes | extension | GUI | no |
| Scripting | no | shell | JetBrains JS | JavaScript | JavaScript, Lua | JavaScript | JavaScript | no |
| Auth helpers | AWS SigV4 (no SDK), OAuth2 (client credentials, password, device code, authorization code with PKCE; JetBrains `Security.Auth` and `$auth.token`), digest, API key, basic, bearer, exec | via curl flags | some | basic, digest, OAuth2 (`Security.Auth`) | via curl, OAuth2 (`Security.Auth`) | OAuth2 (all flows), AWS, basic, digest | OAuth2, AWS, basic, digest | basic, AWS, digest |
| Cookie jar | yes (opt-in, per environment) | via curl flags | some | yes | via curl | yes | yes | yes |
| Proxy | yes (`--proxy`, `proxy:` and `noProxy:` in apic.yaml, `HTTP(S)_PROXY`) | `-x` | IDE settings | `--proxy` | via curl | yes | yes | `-x` |
| Client certificates, private CAs | yes (`tls:` in apic.yaml, flags, JetBrains `SSLConfiguration`) | via curl flags | JetBrains | `SSLConfiguration` | via curl | yes | yes | yes |
| Multipart uploads with file parts | yes | `curl -F` | yes | yes | yes | yes | yes | yes |
| HTTP version on the request line | yes (HTTP/1.1, HTTP/2) | `--http2` | JetBrains | yes | via curl | yes | no | `--http2` |
| GraphQL, gRPC, WebSocket | GraphQL; the rest are [not planned](#deliberately-not-planned) | curl for GraphQL | GraphQL (JetBrains: all three) | GraphQL, WebSocket | GraphQL, gRPC, WebSocket | GraphQL, gRPC, WS, MQTT, AMQP | yes | GraphQL |
| GUI | terminal UI (`apic ui`) and a VS Code extension | no | the editor | no | Neovim | VS Code extension | yes | no |

What is coming is tracked in the
[epics on GitHub](https://github.com/hungovercoders/apic/issues?q=is%3Aissue+label%3Aepic):
[distribution](https://github.com/hungovercoders/apic/issues/1),
[the docs](https://github.com/hungovercoders/apic/issues/2) and
[the VS Code extension](https://github.com/hungovercoders/apic/issues/3).

## Size

A stripped apic binary is about 16 MB, in the same range as `task` or `yq`
and well below `gh`, `kubectl` or `terraform`. The largest pieces are the
MCP SDK and the Gherkin runner; the OpenAPI importer, the AWS signing and
the terminal UI's event loop are written in-tree to keep them small.

## Against Taskfile + curl

This is what apic replaces. You keep Task if you like it
([taskfile.md](taskfile.md)); the requests move out of shell strings into
`.http` files. You gain environments, a persisted token, assertions,
`--json`, `list`/`describe`, and files an editor can send. You lose
nothing: `apic curl` gives the curl back.

## Against VS Code REST Client and JetBrains HTTP Client

apic uses their format, so this is not either/or. The editors give humans
the click experience; apic gives the same files to the terminal, CI and
agents. What the editors have that apic does not: JetBrains' JavaScript response
handlers, and the in-editor response viewer. apic reads the common subset
and ignores what it does not know, so a file with editor-only features still
parses: a `> {% … %}` response handler or a `< {% … %}` pre-request script is
skipped rather than sent, and `apic validate` lists what was skipped. A
`>> ./file` line, which both editors use to save the response, works the
same under apic, and so do JetBrains' `SSLConfiguration` and
`Security.Auth` blocks in the env files and `{{$auth.token("name")}}`.

## Against ijhttp

`ijhttp` is the JetBrains HTTP Client on the command line: the same files,
the same env files, JavaScript handlers and a JUnit report, which makes it
the most faithful way to run a JetBrains project in CI. It needs a JVM or
the Docker image, keeps no state between invocations, and has no
discovery, JSON output or agent integration. apic runs the same files
without the JavaScript (handlers are skipped and `apic validate` says
so), and reads `SSLConfiguration`, `Security.Auth` and `$auth.token`
from the same env files. A project can use both: the IDE and `ijhttp` for
the scripted checks, apic for agents and the terminal.

## Against Kulala.nvim

Kulala.nvim is the `.http` client for Neovim: it sends through curl,
reads the JetBrains env files, chains requests by reference, runs
JavaScript or Lua scripts, and reaches gRPC and WebSocket through
`grpcurl` and `websocat`. It is an editor experience, like REST Client
is for VS Code. apic is not a replacement for it but a partner: the same
files run under apic in CI and for agents, and apic's editor notes for
Neovim are in [editors.md](editors.md).

## Against httpyac

httpyac is the closest existing tool: it runs the same `.http` files, reads
the same `http-client.env.json` and `.env`, and ships a VS Code extension.
It is far richer: JavaScript blocks and handlers, `@loop`,
every OAuth2 flow, AWS and digest auth, GraphQL, gRPC, WebSocket, MQTT and
AMQP, JUnit output, and a plugin system. Its `# @ref`, `# @forceRef` and `# @import`
mean the same thing in apic. If Node is acceptable everywhere you run requests, take it
seriously.

apic differs in the ways that matter for agents and locked-down machines: it
is one binary with no Node; captured values and tokens persist between
invocations; it never opens an interactive picker; it has `list`,
`describe` and the missing-variable hints; and it has an MCP server, curl
export and OpenAPI import in the CLI. The two can share one project:
httpyac in the editor, apic for agents and CI.

## Against Bruno

Bruno is a full product: a GUI, JavaScript pre and post request scripts,
OAuth2 flows, secret manager integrations, GraphQL, gRPC and WebSocket, CI
reporters, and Postman import. If you want all of that, use Bruno.

apic's advantages are specific:

- **No Node.** The `bru` CLI is an npm package. apic is one binary.
- **Editor-native files.** `.bru` needs Bruno or its extension. `.http` is
  understood by JetBrains out of the box, by VS Code with REST Client and
  by Neovim with Kulala.
- **State between invocations.** `bru run` is stateless; a token set in one
  run is gone in the next. apic's session keeps captures per environment,
  which is what an agent issuing one command at a time needs.
- **Built for agents.** `list`, `describe`, missing-variable hints, a stable
  JSON object per request, and an MCP server in the box.

If Node is already everywhere and your team lives in the Bruno app, apic's
edge is thin. A small MCP wrapper around `bru` would get you part of the
agent story.

## Against Hurl

Hurl is the closest single-binary alternative: a plain-text format with
assertions and captures, fast, well tested, and richer than apic in
protocol details. The contract checks Hurl users write (`isInteger`,
`count == 3`, a JSON Schema) have apic equivalents: `isInteger`,
`length == 3`, `matchesSchema`. If you do not care about the
`.http` format, editor support, persisted sessions or MCP, Hurl is a fine
choice.

apic differs in three ways: the files are standard `.http` and clickable in
editors; captures persist between runs; and there is a discovery and MCP
layer for agents. Hurl also runs a file top to bottom only, where apic can
address one named request. Both retry a request until its assertions pass
(Hurl's `[Options] retry:`, apic's `# @retry`).

## Against Postman

Postman is a hosted product with collaboration, mocking, monitoring and a
cloud workspace. apic is a local file runner: the one of those it has is
mocking, and only the stateless kind, where `apic mock openapi.yaml` serves
a document's declared responses on localhost so the requests `apic import`
wrote from it can run before the API exists; Postman's mock servers are
hosted and remember what was sent. The rest of the overlap is only "send a
request with variables and check the result", and there apic's answer is
plain files in git, no account, no runtime.
`apic import collection.postman.json` brings a collection across: folders,
requests, variables, environments, auth and the simple `pm.test` checks;
pre-request scripts and the rest of the test scripts are listed as notes,
since apic has no scripting. Their usual jobs have homes: a computed value
comes from `--var` or `APIC_VAR_*`, a token from `# @auth` or a `# @ref`
request, a check from `# @assert`.

An Insomnia export comes across the same way, with
`apic import insomnia-export.yaml`, and so does what a browser recorded:
`apic import session.har` turns a HAR capture's API calls into named
requests, with every credential it holds moved to the private env file.

## What apic does not do yet

So you are not surprised later:

- OAuth2 is the four common grants (client credentials, password, device
  code, authorization code with PKCE), AWS SigV4, digest, API keys, basic
  and command-provided tokens; see [auth.md](auth.md). Implicit and
  hybrid flows are not there, and the browser flow is for a person at a
  terminal, never an agent.
- A GraphQL query is sent the way the editors write it (the `GRAPHQL`
  method or `X-REQUEST-TYPE: GraphQL`, becoming a JSON POST), but there is
  no GraphQL schema tooling.
- Reports are limited to what `apic test` emits (pretty, progress, cucumber
  JSON, JUnit, HTML, TAP) and `run --json` or `run --report` (HTML or TAP).
- Installing is Homebrew on macOS and Linux, `go install`, the install
  scripts for Linux, macOS and Windows, `.deb`, `.rpm` and `.apk` packages, a
  Docker image, a release archive or the
  [GitHub Action](getting-started.md#7-put-it-in-ci), each shown in
  [getting started](getting-started.md#1-install). There is no
  apt, yum or apk repository, and Scoop, winget and the mise, aqua and asdf
  registries are still on the
  [distribution epic](https://github.com/hungovercoders/apic/issues/1).

## Deliberately not planned

These come up often enough to answer once. Each would make apic a
different tool, so they are not on any roadmap, and each has an escape
hatch:

| Not planned | Why | Instead |
|---|---|---|
| Scripting and response handlers | The moment a request file can compute things, it stops being a file an editor can send and a reader can trust. | `--json` into a shell script or `jq`; `# @capture` and `# @assert` for the common jobs; `# @auth exec` for credentials that come from a tool. |
| Custom step definitions | The vocabulary plus `# @step` phrases on requests is the whole language, which keeps features runnable by anyone with the binary and no project code. | A `# @step` phrase on a request, or a shell script around `apic run --json`. |
| gRPC | Another protocol with its own schema and tooling; apic is an HTTP runner. | `grpcurl`, or Kulala.nvim and httpyac, which drive it. |
| WebSocket | A conversation rather than a request and a response, which the `.http` model and the one-result-per-request JSON do not fit. | `websocat`, or the tools above. |
| MQTT and AMQP | Messaging, not HTTP. | The broker's own client, or httpyac. |
| A GUI beyond the terminal UI and the VS Code extension | The editors already are the GUI for `.http` files; apic's job is everywhere else. | `apic ui`, the [VS Code extension](editors.md), or any editor that reads `.http`. |
| A hosted workspace | apic is plain files in git with no account; collaboration is the repository. | Git, pull requests and CI with the [GitHub Action](getting-started.md#7-put-it-in-ci). |
| A stateful mock | The moment a `POST` changes what a later `GET` returns, the mock needs storage, identity and reset rules, and stops being the spec read back. | `apic demo` for a stateful fake with a known shape; a real backend otherwise. |
| Consumer-driven contract testing | A contract each consumer writes and a broker that shares it is a workflow between teams, with its own files and service. apic's contract testing is the provider's side: [responses checked against the OpenAPI document](cli.md#checking-responses-against-an-openapi-document). | `--openapi` where the document is the contract; [Pact](https://pact.io/) where each consumer writes its own. |
| Recording and proxying | A mock that records a real API is a capture tool with credentials in the middle of it, which changes what apic has to be careful about. | Point the env file at the real base URL; the mock is only for before the backend exists. |
| Templated responses, latency and faults | Bodies computed from the request, delays and injected errors are scripting by another door, which is already the first row of this table. | [`apic mock --dynamic`](cli.md#dynamic-responses) for a different body each time, made from the schema alone; a `Prefer:` header to pick a different documented response; `GET /slow` and `GET /status/{code}` on `apic demo` for timing and failure cases. |

<small>Postman, Bruno, Hurl, httpyac, Kulala.nvim, JetBrains, IntelliJ, Visual Studio Code and the other products named on this page are trademarks of their respective owners. apic is an independent project, not affiliated with or endorsed by any of them.</small>
