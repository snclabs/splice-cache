# Contributing to SpliceCache

Thank you for considering a contribution. This page explains how to build and
test the project, the two rules that are not negotiable, and how changes are
reviewed. Conduct is covered by [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md);
vulnerabilities go through [SECURITY.md](SECURITY.md), not through issues.

## Two rules first

1. **No third-party modules.** SpliceCache is written against the Go standard
   library only. `go.mod` has no `require` directive, CI builds with the module
   proxy switched off, and the packaging script refuses to write the SBOM when
   the module graph lists anything but this module. A change that adds a
   dependency will not be merged. If the standard library lacks something,
   write the small part that is needed.
2. **Your own work.** Contribute only what you wrote yourself and have the
   right to submit under the Apache License 2.0. Do not paste code, tests,
   documentation or prose from other projects, from answers found online, or
   from material whose origin you cannot state, whatever its licence. If a
   contribution was produced with the help of a tool, you are still its author
   and answer for it.

## Build

You need Go 1.25 or later. Nothing is downloaded.

```sh
sh scripts/build.sh            # both binaries for this machine, into dist/<os>-<arch>/
sh scripts/build.sh --all      # the six supported targets
go build -o dist/host/ ./cmd/...   # a quick unstamped build (reports version 0.0.0-dev)
```

`make build`, `make test` and the other targets in the [Makefile](Makefile)
are thin wrappers around the same commands.

## Test

```sh
go vet ./...
go test ./...
gofmt -l .                     # must print nothing
```

Tests that need a real store server are skipped, and say `NOT RUN`, unless
they are told where to find one:

| Variable | Meaning |
|---|---|
| `SPLICECACHE_TEST_STORE_SERVER` | path of a store server binary. Tests start their own instances of it on free ports, with temporary data directories, and stop them. Needed for the persistence, restart, takeover and restore tests. |
| `SPLICECACHE_TEST_STORE_URL` | URL of a store server that is already running, for the store contract test. Use an instance that holds nothing you care about. |

```sh
SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server \
SPLICECACHE_TEST_STORE_URL=resp://127.0.0.1:6379/0 go test -count=1 ./...
```

End-to-end checks with the real binaries:

```sh
sh scripts/smoke.sh                    # demo server on free ports: questions, shutdown, restart, port conflict
sh scripts/e2e-standard.sh             # standard mode with a real store server (needs SPLICECACHE_TEST_STORE_SERVER)
sh scripts/set-version.sh --check      # VERSION, chart, manifests and changelog agree
```

Deployment files are checked by rendering only. Never run these checks
against a cluster you do not own:

```sh
helm lint deploy/helm/splicecache
kubectl kustomize deploy/kubernetes/overlays/standard
```

The race detector (`go test -race ./...`) needs cgo and a C compiler; CI runs
it.

## Style

- Go code is formatted with `gofmt`. No other formatter or linter
  configuration is imposed.
- Shell scripts are POSIX `sh` and must pass `sh -n`. PowerShell scripts
  contain ASCII characters only.
- Error messages say what happened and, where there is one, the command that
  fixes it. They never contain a secret or question text.
- A new configuration key needs a default, validation, a line in
  [configs/splicecache.example.yaml](configs/splicecache.example.yaml) and a
  row in [docs/operations/configuration.md](docs/operations/configuration.md).
- Metric labels come from small closed sets: never request ids, users,
  question text or keys.
- Documentation describes what exists. Every command in it must have been
  run; where something could not be executed, the text says so.

## Recording acceptance evidence

[docs/evidence/acceptance.md](docs/evidence/acceptance.md) is the record of
what has been verified. It uses three words, and their meaning is strict:

| Word | Meaning |
|---|---|
| `PASS` | the check was executed in the environment named in the row and met its criterion |
| `FAIL` | the check was executed and did not meet its criterion |
| `NOT_RUN` | the check was not executed in a real environment |

- **An unexecuted check is never reported as passing.** Not in the record,
  not in a pull request, not in a commit message.
- A check that passed only against a stand-in (a scripted engine, a fake
  clock, an in-process substitute) is `NOT_RUN` for the real environment, and
  the row says what it did run against.
- Each row names what was executed, on what, and where the output is: a test
  name, a script, a log file under `docs/evidence/`.
- Numbers come with their conditions: host, versions, client, sizes, how many
  runs, and what the measurement does not show.
- If a change invalidates earlier evidence, set the row back to `NOT_RUN`
  until it has been run again.

The same applies to pull requests: state what you ran and what you did not.

## Changes

- Open an issue first for anything larger than a fix, so the approach can be
  agreed before the work is done.
- Keep a pull request to one purpose. Add or update tests with the change; a
  bug fix starts with a test that fails without it.
- List user-visible changes under `## [Unreleased]` in
  [CHANGELOG.md](CHANGELOG.md).
- A change to a contract (HTTP API `v1`, configuration schema, data schema and
  key prefix, plan contract) must follow
  [docs/operations/versioning.md](docs/operations/versioning.md).
- Fill in the pull request template: what and why, how it was checked, and the
  compatibility checklist.

### Commit messages

- Subject line in the imperative, at most about 70 characters, no trailing
  period: `Refuse a late publish after the lease was lost`.
- A blank line, then a body that explains why the change is needed and what
  it does not cover. Wrap at about 72 characters.
- Reference the issue in the body (`Fixes #123`) where there is one.
- One logical change per commit; do not mix a refactoring with a behaviour
  change.

### Review

A maintainer reviews every pull request. CI does not start by itself; a
maintainer starts it by hand for the branch (Actions > ci > Run workflow),
and it must pass: formatting, `go vet`, tests on Linux, macOS and Windows,
the cross-builds, the version check and the rendering of the deployment
files. Review comments are about the change;
answer them with a commit or with a reason.

## Releases

Maintainers cut releases by following the checklist in
[docs/operations/versioning.md](docs/operations/versioning.md).
