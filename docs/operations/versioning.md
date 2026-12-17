# Versioning policy

SpliceCache carries two kinds of version numbers:

- one **release version**, which changes with every release, and
- several **contract versions**, each of which changes only when the contract
  it names changes.

They are kept apart so that the question "can I upgrade or roll back between
these two releases?" is answered by comparing contract versions, not by
guessing from the release number.

Statements below describe release 0.1.0. Anything that has not been exercised
yet is marked *not exercised*.

## Release version

The release version follows Semantic Versioning 2.0.0: `MAJOR.MINOR.PATCH`,
optionally with a pre-release suffix such as `-rc.1`. Build metadata (`+...`)
is not used, because the version is also an image tag and part of file names.

The single source is the `VERSION` file at the repository root. Everything
else is derived from it:

| Place | How it gets the version |
| --- | --- |
| Binaries | `scripts/build.sh` and the `Dockerfile` stamp it at link time, together with the commit and the build date |
| Release archives, SBOM, `BUILD-INFO.txt` | `scripts/package.sh` reads `VERSION` and refuses binaries built as another version |
| Helm chart (`deploy/helm/splicecache/Chart.yaml`, when present) | `scripts/set-version.sh` writes `version` and `appVersion` |
| `CHANGELOG.md` (when present) | `scripts/set-version.sh` adds the dated release heading |
| Git tag | `vX.Y.Z`; the release workflow fails if the tag and `VERSION` differ |

`scripts/set-version.sh --check` verifies that these agree. CI runs it on
every push and pull request.

A build that was not stamped reports `0.0.0-dev`.

Where to read it:

```sh
splicecache-server version --json    # release, commit, build date, API, data and config schema
splicecache-cli version              # client and server release, and the server's schemas
splicecache-cli info --json          # .version holds every number on this page
```

### What changes which number

While the major version is 0, the product is in initial development: a minor
release may contain incompatible changes. They are listed in `CHANGELOG.md`.
From 1.0.0 on, the rules are:

| Bump | When |
| --- | --- |
| **Major** | A change that breaks a client or an operator who followed the documentation: removing or changing the meaning of something in the HTTP API `v1`; no longer accepting configuration files with the previous `version:`; removing or changing the meaning of a command, option, exit code or default port of `splicecache-server` or `splicecache-cli`; removing a supported platform. |
| **Minor** | Backward-compatible additions: new API routes or response fields, new configuration keys that have defaults, new commands or options, new metrics. Also any change of the data schema, plan contract, policy or index layout number: these do not break an interface, but stored results from before the upgrade are not reused, so the cache starts cold. Such a change is always named in the changelog. |
| **Patch** | Fixes, including security fixes, and internal improvements that change none of the contracts and none of the contract versions. Stored results stay usable in both directions between patch releases of the same minor version. |

## Contract versions

The contract versions are constants in `internal/version/version.go`. A
release reports all of them (`splicecache-cli info --json`, field `version`).

| Contract | Value in 0.1.0 | What it covers | Where it is visible |
| --- | --- | --- | --- |
| HTTP API | `v1` | paths, request and response fields under `/v1/` and `/admin/v1/` | the URL path |
| Configuration schema | `1` | keys and value types of the configuration file | top-level `version: 1` in the file |
| Data schema | `1` | layout of stored results and of store keys | part of every entry key; default key prefix `sc:v1` (`storage.prefix`) |
| Plan contract | `1` | the structured plan exchanged with planners | `plan_version` in a plan document |
| Policy | `1` | the verification policy generation | recorded on each stored entry; shown by `splicecache-cli cache inspect` |
| Index layout | `1` | layout of the derived semantic index | recorded on each indexed entry |

### What happens on a mismatch

| Contract | Behaviour |
| --- | --- |
| Configuration schema | The server does not start. It prints `configuration schema N is not supported by this build (expects 1)` and exits with status 2. It never falls back to demo mode or to defaults. Unknown keys stop the server in the same way. |
| HTTP API | A release serves the path generations it implements; 0.1.0 serves `v1` only. Serving a later generation next to `v1` during a transition is the intended approach; *not exercised*, since only one generation exists. |
| Data schema | The schema number is an input of every entry key, and the default key prefix names it. A release therefore only finds results written under its own data schema; results written under another schema are never read, whichever release wrote them. They are not converted. They stay in the store until they expire, or until they are dropped by starting a new generation (below). *Not exercised across releases*, since only schema 1 exists. |
| Plan contract | A plan document whose `plan_version` differs is rejected as invalid (`plan_version N is not supported`); the request is not answered from that plan. |
| Policy | In 0.1.0 the number is recorded on each entry and reported. Nothing compares it yet, because only one policy generation exists. |
| Index layout | The number is an input of the semantic lookup identity, so index records of another layout are not matched. `splicecache-cli index rebuild --scope current` re-embeds entries whose recorded layout or embedding model differs. *Not exercised across releases.* |

### Upgrade and rollback

Compare the contract versions of the two releases (compatibility table
below).

- **All contract versions equal.** Upgrade and rollback in either order.
  Stored results are shared. With `storage.backend: remote`, processes of
  both releases can run against the same store server during the switch.
  *Not exercised*: 0.1.0 is the only release.
- **Data schema, policy or index layout differ.** Both directions work, but
  each release only reuses results written under its own numbers, so the cache
  starts cold after the switch. After a rollback, the results the newer
  release wrote are incompatible data for the older one: they are ignored, not
  read. To remove them at once instead of waiting for them to expire, start a
  new generation of the namespace. The first command previews the effect and
  prints a plan id, the second applies it:

  ```sh
  splicecache-cli invalidate --source "*" --dry-run
  splicecache-cli invalidate --apply PLAN_ID
  ```

  Results from before the new generation are no longer reused. *Not exercised
  across releases.*
- **Configuration schema differs.** Convert the configuration file before
  starting the other release; validate it with
  `splicecache-server check --config FILE` using the binary of the release
  that will run.
- **HTTP API generation removed.** Only in a major release; clients must move
  first.

## Container image tags

| Tag | Policy |
| --- | --- |
| `ghcr.io/snclabs/splice-cache:<version>` | One tag per release, for example `:0.1.0`. Pushed by the release workflow, and only when the repository variable `PUBLISH_IMAGE` is `true`. |
| `:latest` and other floating tags | Not pushed by the release workflow and not recommended. Pin the exact version, or the digest, in every deployment so that an upgrade or rollback is a deliberate change. |

The image carries the release version and commit in its labels
(`org.opencontainers.image.version`, `org.opencontainers.image.revision`) and
in the binaries. A release tag is not meant to be moved after publication; a
fix is a new patch release.

No image has been published yet.

## Helm chart: `version` and `appVersion`

The chart in `deploy/helm/splicecache` is released together with the product.
`scripts/set-version.sh` sets both fields to the release version and
`--check` fails when either differs:

- `appVersion` is the release the chart deploys; it selects the image tag.
- `version` is the version of the chart itself.

Because both follow `VERSION`, a change to the chart alone ships with the next
patch release instead of getting a chart-only version.

## Branches and tags

| Name | Purpose |
| --- | --- |
| `main` | Development. Every commit passes CI. `VERSION` holds the next release or the one just released. |
| `release/X.Y` | Maintenance of a minor line, created when a fix is needed for `X.Y` after `main` has moved on. Only fixes go here; they become patch releases `X.Y.Z`. |
| `vX.Y.Z` | Tag of a release, on the commit whose `VERSION` is `X.Y.Z`. Pre-releases are tagged `vX.Y.Z-rc.N` with the same string in `VERSION`. |

CI runs for pushes to `main` and `release/**` and for pull requests. Pushing
a `v*` tag starts the release workflow.

## Release checklist

1. Decide the number from the rules above. If a contract version in
   `internal/version/version.go` changed since the last release, say so in
   the changelog and add a row to the compatibility table below.
2. Set the version. This updates `VERSION`, the chart (when present) and adds
   the dated heading to `CHANGELOG.md` (when present), turning the notes under
   `## [Unreleased]` into the notes of this release:

   ```sh
   scripts/set-version.sh X.Y.Z
   ```

3. Review the changelog section, then verify locally:

   ```sh
   scripts/set-version.sh --check
   go vet ./... && go test ./...
   scripts/build.sh --all
   scripts/package.sh
   scripts/smoke.sh
   ```

   `scripts/package.sh` writes the archives, `SHA256SUMS`, the SBOM and
   `BUILD-INFO.txt` to `dist/release/`.
4. Commit, open a pull request, and merge it once CI passes.
5. Tag the merged commit and push the tag:

   ```sh
   git tag -a vX.Y.Z -m "SpliceCache X.Y.Z"
   git push origin vX.Y.Z
   ```

6. The release workflow checks that the tag equals `VERSION`, runs the tests,
   builds and packages the six targets and creates a **draft** GitHub release
   with the archives, `SHA256SUMS`, `splicecache-X.Y.Z.spdx.json` and
   `TEST-SUMMARY.txt`.
7. Review the draft: download an archive, check it against `SHA256SUMS`, run
   `splicecache-server version`. Then publish the release by hand.
8. The image is pushed only if `PUBLISH_IMAGE` is `true`. Whether to publish
   images is the repository owner's decision.

The model-engine acceptance job (`gpu-acceptance` in the CI workflow) is
started by hand and is not part of this sequence; run it before a release
that changes engine handling.

Steps 5 to 8 are *not exercised*: no tag has been pushed and the release
workflow has not run. Use a pre-release tag for its first run.

## Compatibility table

One row per release. Two releases can share stored results when their data
schema, policy and index layout are equal; they accept the same configuration
file when their configuration schema is equal.

| Release | HTTP API | Configuration schema | Data schema (key prefix) | Plan contract | Policy | Index layout | Built with | Notes |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0.1.0 | `v1` | 1 | 1 (`sc:v1`) | 1 | 1 | 1 | Go 1.27, `CGO_ENABLED=0`, no third-party modules | First release line; not tagged or published yet. No earlier release to upgrade from. |
