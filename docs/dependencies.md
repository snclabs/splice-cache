# Dependencies

What SpliceCache 0.1.0 consists of, what it is built with, and what it
connects to. The three lists are kept apart because they carry different
obligations: the first is this project's own code, the second ends up inside
the distributed binaries, the third is never part of them.

## (a) Code written for this project

Everything under `cmd/`, `internal/` and `bench/` belongs to this module and
was written for SpliceCache; the module imports nothing outside itself and
the Go standard library (list b).

| Package | What it is |
|---|---|
| `cmd/splicecache-server` | The server executable: `run`, `init`, `check`, `token`, `version` |
| `cmd/splicecache-cli` | The command-line client |
| `internal/api` | HTTP listeners, RESP2 listener (event loop and goroutine serving), credential table, listener lifecycle |
| `internal/cache` | Scope ids and entry keys, in-process duplicate suppression, local tier |
| `internal/canon` | Canonical encoding, text folding, hashing helpers |
| `internal/compose` | Aggregates and answer rendering |
| `internal/config` | Configuration loading, layering, validation, reload |
| `internal/core` | The executor, leaf operations, fast path, administration, doctor |
| `internal/engine` | Model engine contract, chat-completions adapter, isolation salt, prefix-reuse probe |
| `internal/graph` | Operation registry, plan and value types, plan normalization |
| `internal/local` | Runtime file shared by a demo server and the CLI |
| `internal/ops` | Metrics and their text output, windowed statistics, slow log, audit trail, logger, resource limits |
| `internal/planner` | Rule-based planner, lexicon, validation of model-written plans |
| `internal/resp` | RESP2 codec |
| `internal/scaffold` | `init`, `check` and `token` sub-commands and their templates |
| `internal/semantic` | Built-in lexical embedder, client for an embedding service, candidate index |
| `internal/source` | Versioned sources, catalog format, built-in demonstration catalog |
| `internal/store` | Store contract, in-process store, remote store with its RESP2 client (single server or cluster) and server-side scripts |
| `internal/storetest` | Test helper that starts real store servers for tests |
| `internal/verify` | Condition signature, declared synonyms |
| `internal/version` | Release and contract versions |
| `internal/yamlite` | Parser for the YAML subset of configuration and catalog files |
| `bench/loadgen`, `bench/respbench` | Measurement tools |

The server-side scripts of the remote store are part of
`internal/store/remote.go`; they are sent to the store server at run time and
are this project's code as well.

## (b) What the build uses

**The Go toolchain and its standard library, and nothing else.**

- `go.mod` has no `require` line. `go list -m all`, run in the repository
  root, prints exactly one line, the module itself:

  ```text
  $ go list -m all
  github.com/snclabs/splice-cache
  ```

- `go.mod` declares `go 1.25` as the language version. The binaries recorded
  in `evidence/` were built with Go 1.27.5, with `CGO_ENABLED=0`
  (`scripts/build.sh`), so no C library is linked.
- The standard library is compiled into every binary. That includes the
  packages the Go distribution itself carries under `vendor/golang.org/x/`
  inside the standard library (parts of `net`, `crypto`, `sys` and `text`,
  pulled in by `net/http` and `crypto/tls`). They ship with the toolchain and
  are not modules of this project.

**Licence.** Go, including its standard library and the packages it vendors,
is distributed under a BSD-3-Clause licence. That licence requires anyone passing on
binaries to reproduce its copyright notice, list of conditions and
disclaimer. A SpliceCache binary contains compiled standard-library code, so
**distributing the binaries carries the Go licence notice**. The repository's
`LICENSE` is the project's own (Apache License 2.0) and its `NOTICE` names
only the project. The owner should confirm, before a release, how the Go
notice is delivered with the binaries and archives (for example a
third-party notices file inside each archive and in the container image).
This has not been done in 0.1.0 as far as the repository shows.

**Tools around the build**, not part of the binaries: a POSIX shell for
`scripts/*.sh`; `sha256sum` or `shasum` for `scripts/package.sh`. The test
suite needs nothing beyond `go test`; the remote-store tests additionally
need a store server binary (list c) named by `SPLICECACHE_TEST_STORE_SERVER`
and are skipped or reported as not run without it. Running the tests under
Go's race detector needs a C compiler on the test host; the product itself
is built without one.

## (c) External services it connects to and never embeds

SpliceCache connects to these over open protocols as a client. None of them
is linked into, bundled with or required by the binaries; demo mode uses none
of them.

| Service | Used for | Protocol | Required in | Version tested |
|---|---|---|---|---|
| A store server speaking RESP2, single or as a cluster | The remote store: persistent, shared results (`storage.backend: remote`), and the shared tenant limits | RESP2 over TCP, optionally TLS (`resp://`, `resps://`). The server must support server-side scripts, sorted sets, absolute expiry and an append-only file. A cluster must partition keys into 16,384 slots by hash tag and announce its slot table and redirections in the usual RESP2 form | `standard`, `full` | Not named in the repository; the operator chooses and pins it. The remote-store tests ran against a real store server and a three-node store cluster (`evidence/acceptance.md`) |
| An embedding service | Vectors for similarity candidates (`semantic.embedder: http`) | HTTP, JSON: request `{"model", "input": [...]}`, reply `{"data": [{"embedding": [...]}]}` | optional; default embedder outside demo mode | Not tested |
| A model engine | Answers outside the built-in rules, evidence extraction, plans, synthesis (`inference.engine`) | HTTP, the chat-completions wire format; model list for the model revision; optionally a metrics page for prefix counters | `full`; optional in `standard` | Not tested (a scripted stand-in only) |

For each of these the operator is responsible for the product chosen, its
version, its licence and its configuration. The doctor
(`POST /admin/v1/doctor`, `splicecache-cli doctor`) checks at run time that
each configured service is reachable and behaves as needed.

Consumers of SpliceCache's own outputs, likewise not embedded: a metrics
scraper reading `GET /metrics`, and whatever collects the process log and the
audit trail.
