# Offline installation

Installing SpliceCache on hosts without access to the internet.

The server itself needs no network beyond what you configure. It is one
statically linked binary without third-party modules; it never downloads
anything and sends no telemetry. In demo mode it makes no outbound connection
at all. In standard and full mode it connects only to the addresses in its
configuration: the store server, and, if configured, the embedding service
and the model engine.

No release archive or image has been published, so "carry the release" below
means: build it on a connected machine, verify it, carry it across.

## 1. On a connected machine: build what you will carry

```sh
sh scripts/build.sh --all       # six targets into dist/<os>-<arch>/
sh scripts/package.sh           # dist/release/
```

Building needs the Go toolchain and nothing else: the module has no
dependencies to fetch, so the build works with the module proxy switched off.

`dist/release/` then holds:

| File | Content |
|---|---|
| `splicecache-<version>-linux-amd64.tar.gz`, `-linux-arm64.tar.gz`, `-darwin-amd64.tar.gz`, `-darwin-arm64.tar.gz` | both binaries, `LICENSE`, `NOTICE`, `README.md`, `README.ko.md`, `CHANGELOG.md`, and the service files for that system (`systemd/` or `launchd/`) |
| `splicecache-<version>-windows-amd64.zip`, `-windows-arm64.zip` | the same with `.exe` binaries and the `windows/` scripts |
| `SHA256SUMS` | SHA-256 of every archive, of the SBOM and of `BUILD-INFO.txt` |
| `splicecache-<version>.spdx.json` | SBOM (SPDX 2.3): SpliceCache and the Go standard library it is linked with |
| `BUILD-INFO.txt` | version, commit, build date, Go version, targets |

## 2. What to carry

| Item | Needed for | Notes |
|---|---|---|
| The archive for the target system, `SHA256SUMS`, the SBOM, `BUILD-INFO.txt` | every installation | |
| Your configuration, catalog and semantic policy files | standard, full | or generate them on the target with `splicecache-server init` |
| The store server | standard, full | its installation package for the target system, or an image tarball; chosen and verified by you |
| A SpliceCache image tarball | container installations | you build it; see below |
| The Helm chart directory `deploy/helm/splicecache`, or `deploy/kubernetes` | Kubernetes | plain files from the repository |
| Model files (`models/instruct`, `models/embed`) and the engine image tarball | full mode with a local engine | large; verify their checksums as well |
| The files in `deploy/observability` | monitoring | optional |

Secrets are not carried. Generate them on the target with
`splicecache-server init` or `splicecache-server token`.

### Image tarballs

*Not executed on the authoring host, which has no container runtime.* Build
the image from the repository, pin a tag, and save it:

```sh
docker build --build-arg VERSION="$(cat VERSION)" -t splicecache:"$(cat VERSION)" .
docker save -o splicecache-"$(cat VERSION)".tar splicecache:"$(cat VERSION)"
sha256sum splicecache-"$(cat VERSION)".tar >> IMAGES.SHA256SUMS
```

Do the same for the store server image and, for full mode, the engine image
you verified. On the target:

```sh
sha256sum -c IMAGES.SHA256SUMS
docker load -i splicecache-0.1.0.tar
```

Then make the deployment refer to the loaded image and never pull: set
`SPLICECACHE_IMAGE=splicecache:0.1.0` and `STORE_IMAGE` in the Compose `.env`,
or `image.repository`, `image.tag` and `image.pullPolicy: IfNotPresent` in the
chart values after pushing the image to a registry inside your network.

## 3. On the target: verify before installing

```sh
sha256sum -c SHA256SUMS
```

```text
splicecache-0.1.0-linux-amd64.tar.gz: OK
...
```

Any line that does not say `OK` means the file changed on the way; do not
install it. Compare `BUILD-INFO.txt` with what the people who built it
recorded. Then unpack and check that the binary reports the version you
expect:

```sh
tar -xzf splicecache-0.1.0-linux-amd64.tar.gz
./splicecache-0.1.0-linux-amd64/splicecache-server version
```

```text
splicecache-server 0.1.0 (commit 2f3bb53, built 2026-12-16T19:07:51Z, go1.27.5 linux/amd64)
data schema 1, config schema 1, API v1
```

`SHA256SUMS` proves that the files are the ones that were packaged, not who
packaged them. The archives are not signed; carry the checksum file by a path
you trust.

## 4. Install

With the binaries unpacked, every route in [deployment.md](deployment.md)
works without a network:

```sh
./splicecache-server --mode demo                       # nothing else needed
./splicecache-cli ping
```

For standard mode on a host:

```sh
./splicecache-server init --profile standard --layout host --dir ./deploy
./splicecache-server check --config ./deploy/splicecache.yaml --profile local
```

and continue with the generated `NEXT-STEPS.txt`. The archive also contains
the host-service files: `systemd/install.sh` on Linux, `launchd/install.sh` on
macOS, the `windows/*.ps1` scripts on Windows.

## 5. Things that would otherwise reach out

| Setting | Why it matters offline |
|---|---|
| Compose `.env`: `SPLICECACHE_IMAGE`, `STORE_IMAGE`, `VLLM_IMAGE` | must name images already loaded on the host, or Compose tries to pull |
| Chart `image.repository`, `image.pullPolicy` | point at an internal registry |
| `semantic.embedder: http`, `semantic.embeddings_url` | an address inside your network; or use `embedder: builtin`, which calls nothing |
| `inference.base_url` | an address inside your network; or `engine: none` |
| Dashboards and alert rules | load them from the carried files |

The server has no update check and no licence check. An air-gapped host
upgrades the same way it was installed: build, verify, carry, replace the
binary, restart. Compare the contract versions first
([versioning.md](versioning.md)).

## 6. Record what was installed

Keep with the installation: the `SHA256SUMS` and `BUILD-INFO.txt` that were
verified, the SBOM, the output of `splicecache-server version --json`, and the
checksums of images and model files. That is what an auditor, or the next
upgrade, will ask for.
