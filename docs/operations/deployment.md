# Deployment

Every way to run SpliceCache 0.1.0, from a single binary to Kubernetes.

**What was executed.** The authoring host is Linux x86-64 without Docker, a
Kubernetes cluster, macOS or Windows. Sections 1 and 2 and the `init` and
`check` commands were run there. Everything involving Docker, Compose, a Helm
installation, `kubectl apply`, systemd, launchd or PowerShell is taken from
the files in [deploy/](../../deploy) and from what `splicecache-server init`
generates, and is marked *not executed*. Treat a first installation by any of
those routes as a test.

**Nothing is published.** There is no release archive and no container image
to download. Build from source; whether to publish is the repository owner's
decision. Where a file names the image `ghcr.io/snclabs/splice-cache:<version>`,
build that image yourself or substitute your own tag.

## Requirements

- To build: Go 1.25 or later (the binaries here were built with Go 1.27.5).
  The module has no third-party dependencies, so the build needs no network.
- To run: nothing but the binary. `splicecache-server` is about 9 MB,
  statically linked on Linux; a demo server that had answered a few questions
  reported a heap of about 2 MB.
- Standard and full mode: a **store server**, that is, an external key-value
  server that speaks RESP2 and supports server-side scripts and an
  append-only file. You choose, install and verify it. It must run with the
  append-only file on and must not evict keys on its own; the generated
  `store.conf` sets both. It can be a single server or a store cluster.
- Full mode: a model engine that speaks the chat-completions format, accepts
  an isolation salt and reports reused prompt tokens, and an embedding
  service. Not verified against a real engine.

No sizing guidance is given: nothing was benchmarked beyond the authoring host
(20 logical CPUs), and the measurements in [bench/results](../../bench/results)
describe that host only.

## Ports and modes

| Port | Listener | Notes |
|---|---|---|
| 7410 | HTTP API | binds to 127.0.0.1 unless configured otherwise |
| 7411 | RESP2, for command-line and scripted clients | off unless enabled; TLS with `resp.tls` |
| 7412 | diagnostics | `/livez`, `/readyz`, `/metrics` without a token; `/admin/v1/*` with one |

| Mode | Needs |
|---|---|
| `demo` | nothing. Memory only, no authentication, fictional prices. Not for real data |
| `standard` | a configuration file, a credentials file, a scope secret, a store server |
| `full` | the same, plus a model engine with verified prefix reuse and an embedding service |

## 1. The binary

```sh
sh scripts/build.sh                  # this machine: dist/<os>-<arch>/
sh scripts/build.sh --all            # linux, darwin, windows on amd64 and arm64
sh scripts/package.sh                # archives, SHA256SUMS and SBOM in dist/release/
```

Demo mode:

```sh
splicecache-server --mode demo
splicecache-server --mode demo --port 7510 --admin-port 7512 --resp-port 7511
```

A demo server writes a small file with a generated admin credential into the
user's configuration directory (`--runtime-dir` changes the place). The CLI
of the same user finds the server through it, so `splicecache-cli doctor` and
`shutdown` work without further options. Anyone who can reach the API port
may ask questions without a token; they act as a reader.

Stop it with `splicecache-cli shutdown --grace 30s`, Ctrl+C or SIGTERM.
Requests in progress get the grace period; a second signal exits at once. If
a port is taken the server exits with status 2 and names the port:

```text
splicecache-server: the API port 7510 on 127.0.0.1 is already in use (is another splicecache-server running?); stop it or choose another port with --port
```

## 2. Standard mode on a host

```sh
splicecache-server init --profile standard --layout host --dir ./deploy
cd deploy
splicecache-server check --config ./splicecache.yaml --profile local
```

`init` creates, and never overwrites:

| File | Content |
|---|---|
| `splicecache.yaml` | server configuration, with absolute paths for this directory |
| `catalog.yaml` | regions, services, prices and documents; starts as the demonstration catalog |
| `semantic-policy.yaml` | similarity threshold and what it was tuned on |
| `store.conf` | settings for the store server: append-only file flushed every second, a memory ceiling of 768 MB, no eviction, data in `data/store/`, and an include of the password file |
| `secrets/admin_token`, `secrets/reader_token` | one admin and one reader token |
| `secrets/splicecache_auth` | the credentials file, holding digests only |
| `secrets/splicecache_scope` | the scope secret |
| `secrets/store_password`, `secrets/store_auth.conf`, `secrets/store_url` | the store password, the same as a settings line for the store, and the URL the server connects to (`resp://...@127.0.0.1:6379/0`) |
| `compose.yaml`, `.env`, `.env.example` | for the Compose route; unused on a host |
| `NEXT-STEPS.txt` | the commands for this directory |

Start your store server with the generated settings, then the server:

```sh
<store server> ./store.conf
splicecache-server --config ./splicecache.yaml
```

`<store server>` stands for the binary of the store server you installed; it
must accept the path of its configuration file as its argument. To use a
store server that already runs, put its URL (`resp://[:password@]host:port/db`,
or `resps://` for TLS) into `secrets/store_url` instead.

Verify and operate:

```sh
splicecache-cli --credentials-file secrets/admin_token doctor --strict
splicecache-cli --credentials-file secrets/admin_token info
splicecache-cli --credentials-file secrets/reader_token ask "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
splicecache-cli --credentials-file secrets/admin_token shutdown --grace 30s
```

```text
PASS    * configuration          mode standard, schema 1
PASS    * credentials file       present, owner-only
PASS    * scope secret file      present, owner-only
PASS    * store reachable        remote
PASS    * store write and read   conditional write, read and delete in an isolated diagnostic scope
PASS    * store durability       appendonly=yes appendfsync=everysec
WARN      embedding              built-in lexical embedder: matches re-worded text, not synonyms
          fix: set semantic.embedder: http
SKIP      model engine           no engine configured
SKIP      model prefix reuse     no engine configured

mode standard, strict true (* = required in this mode)
```

If you changed the ports, tell the CLI: `--addr HOST:PORT` for the API and
`--admin-addr HOST:PORT` for diagnostics (or `SPLICECACHE_ADDR` and
`SPLICECACHE_ADMIN_ADDR`). The diagnostics address is not derived from the
API address; without it `health`, `doctor`, `invalidate`, `source`, `config`
and `shutdown` go to 127.0.0.1:7412.

`scripts/e2e-standard.sh` performs this whole sequence in a temporary
directory with a real store server, including stopping and restarting both
processes and a store outage. It passed (12 checks):

```sh
SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server sh scripts/e2e-standard.sh
```

Several server processes may share one store; they must read the same scope
secret. This was tested with two server instances in one test process, not as
separate OS processes or hosts. With a shared store the tenant limits
(`limits.tenant_concurrent`, `limits.tenant_rate_per_s`) are counted in the
store and hold across all servers (`limits.enforcement: auto`).

### Store cluster

*Not set up for this guide; covered by tests against a three-node cluster
(`TestStoreContractOnCluster`, `TestClusterRedirectionIsFollowed`,
`TestScenarioSequencesOnStoreCluster`).* The store may be a cluster that
partitions keys into 16384 hash slots. Put the address of any one node into
`secrets/store_url`, without a database number (a cluster has database 0
only). The server finds out by itself that it is talking to a cluster, sends
everything belonging to one scope to the node that owns its slot, follows
redirections and refreshes its table when slots move. Every node needs the
settings of `store.conf` (append-only file on, no eviction, a password), and
every node must be reachable from every SpliceCache server.
`splicecache-cli doctor` checks the durability settings of the node in the
URL only. The generated Compose file and the Kubernetes manifests start a
single store server; a cluster is yours to provide.

### Encrypting the listeners

With a certificate (`server.tls_cert_file`, `server.tls_key_file`) the API
listener serves HTTPS; `server.admin_tls: true` and `resp.tls: true` extend
it to the diagnostics and RESP2 listeners. The CLI options are `--tls`,
`--admin-tls`, `--resp-tls`, and `--ca-file FILE` for a private certificate
authority. Details: [security.md](security.md).

## 3. Host services

All *not executed*; each directory has its own README with the details.

| Platform | Files | Install |
|---|---|---|
| Linux, systemd | [deploy/systemd](../../deploy/systemd/README.md) | `sudo deploy/systemd/install.sh --bin-dir dist/linux-amd64`, then `sudo splicecache-server init --profile standard --layout host --dir /etc/splicecache`, `sudo deploy/systemd/install.sh --fix-permissions`, `sudo systemctl start splicecache` |
| macOS, launchd | [deploy/launchd](../../deploy/launchd/README.md) | `deploy/launchd/install.sh --bin-dir dist/darwin-arm64` for a per-user agent in demo mode; add `--config FILE` for a configuration |
| Windows | [deploy/windows](../../deploy/windows/README.md) | `.\windows\Start-SpliceCache.ps1`, `Status-SpliceCache.ps1`, `Stop-SpliceCache.ps1`. A background process of the current user, not a Windows service: it does not start at boot and is not restarted |

The systemd unit runs as an unprivileged account with a read-only file system
and ships with `MemoryMax=2G`. On macOS and Windows there is no memory limit
the server can read, so set `resources.max_memory` explicitly; see
[resource-limits.md](resource-limits.md).

## 4. Docker

*Not executed.* From the comments in the [Dockerfile](../../Dockerfile):

```sh
docker build \
  --build-arg VERSION="$(cat VERSION)" \
  --build-arg COMMIT="$(git rev-parse --short HEAD)" \
  --build-arg BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -t splicecache:"$(cat VERSION)" .
```

The image is built from `scratch`: the two binaries, CA certificates and an
account with uid 10001. Its default command is demo mode bound to 0.0.0.0
inside the container. Publish the ports on loopback when you run it; the
health check calls `splicecache-cli health`; stop with a timeout above the
grace period (`docker stop -t 45`). For standard mode mount a configuration
and its secret files and pass `--config /etc/splicecache/splicecache.yaml`,
which is what the Compose file below does.

## 5. Docker Compose

*Not executed.* `splicecache-server init` without `--layout host` writes a
`compose.yaml` with three profiles, and `check --profile compose` validates
the directory before anything starts (`init` and `check` were run):

```sh
splicecache-server init --profile standard --dir ./deploy
splicecache-server check --config ./deploy/splicecache.yaml --profile compose
```

Two images must be set in `.env` before the first start:

- `SPLICECACHE_IMAGE` is preset to `ghcr.io/snclabs/splice-cache:0.1.0`,
  which is not published. Build the image under that name, or set the
  variable to the tag you built:

  ```sh
  docker build --build-arg VERSION="$(cat VERSION)" -t "ghcr.io/snclabs/splice-cache:$(cat VERSION)" .
  ```

- `STORE_IMAGE` has deliberately no default. Set it to the image of a
  key-value server speaking RESP2 that you have verified, with an exact
  version or digest; the image must accept the path of its configuration file
  as its only argument. Until it is set, `check` reports:

  ```text
  FAIL  image of store - no image chosen
        fix: set the image variable in .env to a version you verified
  ```

| Profile | Services | Start |
|---|---|---|
| `demo` | `splicecache-demo` | `docker compose --profile demo up -d --wait` |
| `standard` | `splicecache`, `store` | `docker compose --profile standard up -d --wait` |
| `full` | `splicecache`, `store`, `engine`, `embed` | `docker compose --profile full up -d --wait` |

Then, in the deployment directory:

```sh
docker compose exec -T splicecache splicecache-cli doctor --strict
docker compose exec -T splicecache splicecache-cli info --json
docker compose --profile standard stop
docker compose --profile standard up -d --wait      # stored results survive
```

What the file sets: only the API and diagnostics ports are published, on
127.0.0.1 (`SPLICECACHE_PUBLISH`); the store, the engine and the embedding
service stay on the internal network; the SpliceCache containers run
read-only as a non-root user with all capabilities dropped; secrets are
mounted as files under `/run/secrets`; CPU and memory limits come from `.env`
(`SPLICECACHE_CPUS`, `SPLICECACHE_MEMORY`, `STORE_CPUS`, `STORE_MEMORY`). The
store's data is in `./data/store`, and its memory ceiling is the `maxmemory`
line of `store.conf`; keep it below `STORE_MEMORY`. More notes:
[deploy/compose/README.md](../../deploy/compose/README.md).

### Full profile

The `engine` and `embed` services need an NVIDIA GPU, a model engine image
you choose (`VLLM_IMAGE` in `.env`; no default) and the model folders
`models/instruct` and `models/embed`. The engine is started with prefix
caching and prompt-token details enabled, and the server does not become
ready until prefix reuse was observed on the live engine. `startup_wait_s` is
600 in this profile because model loading takes time.

### External engine (no GPU on this host)

Use a full-mode configuration with the standard Compose profile:

1. `splicecache-server init --profile full --dir ./deploy`
2. In `splicecache.yaml`, point `inference.base_url` and
   `semantic.embeddings_url` at the remote engine and embedding service.
3. Check the directory for the profile you will start. Without
   `--compose-profile`, `check` examines the services of the configured mode
   and reports the `engine` and `embed` services (no image chosen, empty
   model directory), which this variant never starts:

   ```sh
   splicecache-server check --config ./deploy/splicecache.yaml --profile compose --compose-profile standard
   ```

4. `docker compose --profile standard up -d --wait`, so only `splicecache`
   and `store` start.

The server still runs in full mode: it is not ready until prefix reuse was
verified on the remote engine.

## 6. Kubernetes with Helm

*Not installed on any cluster.* `helm lint` and `helm template` with every
example values file pass (Helm 4.3.3).

```sh
helm lint deploy/helm/splicecache
helm template splicecache deploy/helm/splicecache --namespace splicecache \
  -f deploy/helm/splicecache/examples/values-standard.yaml
```

Install commands, the Secrets to create first, store options, probes, upgrade
and rollback are in the [chart README](../../deploy/helm/splicecache/README.md).
Example values: `values-demo.yaml`, `values-standard.yaml`,
`values-standard-bundled-store.yaml`, `values-full.yaml`, `values-ha.yaml`.

## 7. Kubernetes with Kustomize

*Not applied to any cluster.* All three overlays render:

```sh
kubectl kustomize deploy/kubernetes/overlays/demo
kubectl kustomize deploy/kubernetes/overlays/standard
kubectl kustomize deploy/kubernetes/overlays/ha
```

See [deploy/kubernetes/README.md](../../deploy/kubernetes/README.md). Both
Kubernetes routes share these rules:

- More than one replica requires a store server. With in-process storage
  every pod has its own cache and an invalidation reaches one pod only.
- All replicas must mount the same scope secret.
- Liveness uses `/livez` (the process only); readiness uses `/readyz` (the
  store, and in full mode the engine). A store outage makes pods unready, not
  restarted.
- Do not route an Ingress or LoadBalancer to the diagnostics port.
- The image references must point at images you built or verified and pushed
  to a registry the cluster can reach.

## CPU-only hosts

Demo and standard mode need no GPU and call no model. In standard mode,
questions outside the built-in rules are refused with 422 `UNSUPPORTED_QUERY`
unless an engine is configured, and candidates are found with the built-in
lexical embedder unless you configure an embedding service. Full mode on a
CPU-only host means the external-engine variant above.

## Monitoring

Scrape configuration, alert rules and a dashboard are in
[deploy/observability](../../deploy/observability/README.md). Health:

```sh
splicecache-cli health           # exit 0 when ready; prints the reason when not
splicecache-cli health --live    # exit 0 while the process is alive
curl -sS http://127.0.0.1:7412/readyz
```

## After installing

1. `splicecache-cli doctor --strict` passes.
2. Replace the demonstration catalog with your own data
   ([examples/catalog](../../examples/catalog/catalog.example.yaml)).
3. Issue one credential per application ([security.md](security.md)).
4. Set limits ([resource-limits.md](resource-limits.md)) and monitoring.
5. Schedule backups and rehearse a restore ([backup-restore.md](backup-restore.md)).
