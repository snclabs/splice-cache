# 0001 - Go with the standard library only

Status: accepted, in force for 0.1.0.

## Context

SpliceCache has to be installable as a single file on Linux, macOS and
Windows, on amd64 and arm64, with no runtime, interpreter or shared library to
install first. It sits on the request path and holds credentials for a store
and a model engine, so an operator must be able to see exactly what code runs.

The server needs a handful of things that are usually taken from libraries: a
configuration file format, a client for the remote store, a wire codec for its
own second listener, metrics output, and readiness-driven network I/O.

## Options considered

**A. Go with third-party modules for each of these.** Not chosen. Each module
brings its own transitive modules, licences and release cadence into the
binary, and each implements far more than the subset used here. A full YAML
implementation, for example, includes anchors, tags and type inference rules
that a configuration file of scalars, maps and lists does not need and that
make "what does this file mean" harder to answer.

**B. A language with a managed runtime, or Go with C libraries through cgo.**
Not chosen. The first needs a runtime on every host. The second needs a C
toolchain per target and gives up building all six targets from one machine
with one command.

**C. Go, standard library only, with small purpose-built implementations of
the missing pieces.** Chosen.

## Decision

`go.mod` declares the module and a Go version and nothing else. Binaries are
built with `CGO_ENABLED=0` for six targets (`scripts/build.sh --all`).

Written for this project instead of imported:

| Piece | Package | Scope |
|---|---|---|
| Configuration and catalog file parser | `internal/yamlite` | A subset of YAML: block maps and sequences, single-line flow lists and maps, quoted and plain scalars, literal blocks, comments |
| RESP2 codec | `internal/resp` | Encoding and decoding of the five RESP2 types; command parsing with limits |
| Client for the remote store | `internal/store/remoteconn.go` | Connection pools, pipelining, authentication, optional TLS (`resps://`), script execution by digest, slot routing and redirection handling for a store cluster |
| Metrics output | `internal/ops` | Counter families with fixed label strings, one histogram, gauges, written in the plain-text exposition format (`text/plain; version=0.0.4`) |
| Readiness-driven I/O for the RESP listener | `internal/api/evloop_linux.go` | epoll through `syscall`, Linux only |
| Built-in embedder | `internal/semantic` | Hashed character n-grams; no model, no network |

Everything else is the standard library: `net/http` (including method and
wildcard route patterns), `encoding/json`, `crypto/sha256`, `crypto/hmac`,
`crypto/tls`, `runtime/debug`, `reflect` for configuration decoding.

## Consequences

Gained:

- One static file per target; `go list -m all` prints one line (this module).
- The dependency review of a release is the Go toolchain version and this
  repository.
- All six targets cross-compile from one host.

Costs:

- These pieces are maintained here. A defect or a security problem in the
  parser, the codec or the store client is ours to find and fix.
- **The YAML subset is deliberately small.** Anchors, aliases and tags are
  rejected with an error naming the line. Duplicate keys and tab indentation
  are rejected. Flow collections must fit on one line. A file holds one
  document: a leading `---` is allowed, a second document is refused. A
  configuration written with features outside the subset does not load.
- **The store client implements what the store layer needs and no more.** It
  speaks RESP2, pools connections, pipelines, runs scripts by digest, and
  routes by slot on a store cluster, following the cluster's redirections. It
  does not read from replicas and has no publish/subscribe support.
- The metrics output supports what the server emits and nothing more.
- The event loop exists for Linux only; other platforms serve the RESP
  listener with one goroutine per connection
  ([0011](0011-resp-listener-event-loop.md)).
- The race detector needs a C compiler on the test host even though the
  product does not; the suite was run under it for the acceptance record
  (`../evidence/acceptance.md`, "Concurrency safety").

## How it is tested

- `internal/yamlite`: `TestParse`, `TestParseRejectsWhatItDoesNotSupport`
  (anchor, alias, duplicate key, bad indentation, open flow list),
  `TestOnlyOneDocument`,
  `TestEmptyDocument`.
- `internal/resp`: `TestCommandRoundTrip`,
  `TestParseCommandWaitsForACompleteCommand`, `TestInlineCommands`,
  `TestLimitsAndMalformedInput`, `TestReadValue`.
- Store client: `TestStoreContract` in `internal/store/contract_test.go` runs
  the same assertions against the in-process store and, when a store server
  is configured for the test run, against the remote store through this
  client.
- Metrics output: `TestHTTPErrorsAreStructured` in
  `internal/api/api_test.go` reads `/metrics`, checks that the expected metric
  families are present and that no label carries a request id or a tenant
  name.
- Module list: `go list -m all` (output quoted in
  [`../dependencies.md`](../dependencies.md)).
- Cross-build of the six targets: `../evidence/cross-build.log`.
