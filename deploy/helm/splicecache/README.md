# splicecache Helm chart

Runs the SpliceCache server on Kubernetes.

| | |
|---|---|
| Chart version and server version | see `Chart.yaml` (`version`, `appVersion`) |
| Image | `ghcr.io/snclabs/splice-cache`, tag `appVersion` by default |
| Kubernetes | 1.27 or newer |
| Helm | 3 or 4 (`apiVersion: v2`); checked with Helm 4.3.3 |

## What the chart creates

- A Deployment of the server, a ServiceAccount and a ConfigMap holding
  `splicecache.yaml`.
- A Service for the API (port 7410; the RESP2 port 7411 only when enabled).
- A separate, cluster-internal Service for the diagnostics listener (port
  7412: `/livez`, `/readyz`, `/metrics`, `/admin/v1/*`). The Ingress never
  routes to it.
- Optional: Ingress, HorizontalPodAutoscaler, PodDisruptionBudget,
  NetworkPolicy, ServiceMonitor, PrometheusRule, a Secret built from values,
  and one bundled store server for evaluation.
- A `helm test` pod that runs `splicecache-cli health`.

## Modes

`config.mode` selects how the server runs.

| Mode | Storage | Authentication | Needs |
|---|---|---|---|
| `demo` (chart default) | in the memory of the pod | not required | nothing |
| `standard` | remote (a store server) | required | Secret, store server, embedding service URL |
| `full` | remote (a store server) | required | Secret, store server, embedding service URL, model engine URL with prefix reuse |

The store server is an external key-value server that speaks RESP2 and
supports server-side scripts, sorted sets and an append-only file.

Demo mode is for trying SpliceCache out. It keeps nothing across a restart
and accepts unauthenticated requests. In full mode a pod does not become
ready until prefix reuse was verified on the model engine.

## Install

All commands assume the repository root as the working directory and the
namespace `splicecache`.

### Demo

```sh
helm install splicecache deploy/helm/splicecache \
  --namespace splicecache --create-namespace \
  -f deploy/helm/splicecache/examples/values-demo.yaml

kubectl --namespace splicecache rollout status deployment/splicecache
helm test splicecache --namespace splicecache
```

### Standard or full mode

1. Create the Secret with the credentials file and the scope secret
   ([Secrets](#secrets)).
2. Create the Secret with the URL of the store server
   ([Store server](#store-server)).
3. Copy one of the example files, replace the placeholder host names, and
   install:

```sh
helm install splicecache deploy/helm/splicecache \
  --namespace splicecache --create-namespace \
  -f my-values.yaml
```

Example values files, in `examples/`:

| File | Purpose |
|---|---|
| `values-demo.yaml` | Demo mode, one small pod. |
| `values-standard.yaml` | Standard mode, external store server, external embedding service. |
| `values-standard-bundled-store.yaml` | Standard mode with the bundled single store server. The image in it is a placeholder. |
| `values-full.yaml` | Full mode: model engine and embedding service, `prefix_cache: required`. |
| `values-ha.yaml` | Three or more replicas, autoscaler, disruption budget, topology spread, NetworkPolicy, ServiceMonitor, PrometheusRule. |

The chart stops rendering with a message when the values cannot work, for
example when a mode that requires authentication has no Secret, when no store
server is configured for standard or full mode, or when more than one replica is
requested with in-process storage.

## Secrets

The server reads secrets from files, never from the ConfigMap. The chart
mounts them read-only under `/run/secrets/splicecache/` with mode `0440` and
sets `fsGroup: 10001`, because the server refuses secret files that other
users can read.

| File in the pod | Configuration key set by the chart | Source |
|---|---|---|
| `credentials` | `auth.credentials_file` | `secrets.keys.credentials` |
| `scope-secret` | `auth.scope_secret_file` | `secrets.keys.scopeSecret` |
| `storage-url` | `storage.url_file` | the store Secret, see [Store server](#store-server) |
| `inference-api-key` | `inference.api_key_file` | `secrets.keys.inferenceApiKey` (optional) |
| `semantic-api-key` | `semantic.api_key_file` | `secrets.keys.semanticApiKey` (optional) |
| `admin-token` | none; `SPLICECACHE_TOKEN_FILE` points at it | `secrets.keys.adminToken` (optional) |

### Create the Secret (recommended)

The chart does not generate tokens. The credentials file holds one line per
credential, `id role tenant group namespaces sha256:<hex>`; it stores digests,
not tokens. Create it with `splicecache-server token`, which is the entrypoint
of the container image and can be run wherever the binary is available:

```sh
mkdir -m 700 splicecache-secrets && cd splicecache-secrets

# An administrator. The plain token is written to ./admin-token, once.
splicecache-server token --id ops-admin --role admin --namespaces '*' \
  --credentials-file credentials --out admin-token

# An application that only reads.
splicecache-server token --id my-app --role reader --namespaces default \
  --credentials-file credentials --out my-app-token

# The scope secret: at least 32 characters.
openssl rand -hex 32 > scope-secret

kubectl --namespace splicecache create secret generic splicecache-secrets \
  --from-file=credentials=credentials \
  --from-file=scope-secret=scope-secret
```

Then set `secrets.existingSecret: splicecache-secrets`.

Hand the plain token files to their users and delete them; the server only
needs the digests.

Optional keys in the same Secret:

- `--from-file=admin-token=admin-token` together with
  `secrets.keys.adminToken: admin-token` makes a plain admin token available
  inside the pod, so that `kubectl exec deploy/splicecache -- splicecache-cli
  doctor --strict` can authenticate. Leave it out if you do not want a plain
  token in the cluster; `splicecache-cli health` works without one.
- API keys of the model engine and of the embedding service, with
  `secrets.keys.inferenceApiKey` and `secrets.keys.semanticApiKey` set to the
  key names.

### Secret from values

With `secrets.create: true` the chart builds the Secret from
`secrets.credentials`, `secrets.scopeSecret` and the optional values. The
content then is part of the Helm release data and of whatever stores your
values file. Use it for evaluation only.

### Rotation

- Credentials: update the `credentials` key of the Secret. The kubelet
  refreshes the mounted file and the server re-reads it within seconds of the
  file changing; no restart is needed.
- Scope secret, store URL, API keys: these are read at start. After changing
  an existing Secret run `kubectl rollout restart deployment/splicecache`.
  The chart cannot detect changes of Secrets it did not create.
- A new scope secret changes the identifiers under which entries are stored.
  Entries written with the old one are no longer found and expire by their
  time to live.

## Store server

Standard and full mode keep results on a store server: an external key-value
server that speaks RESP2 and supports server-side scripts, sorted sets and an
append-only file. Configure exactly one of the two options.

### External store server (recommended)

Keep the URL, `resp://[:password@]host:port/db` or `resps://...` for TLS, in
a Secret. Percent-encode special characters in the password.

```sh
printf '%s' 'resp://:PASSWORD@store.example.internal:6379/0' > store_url
kubectl --namespace splicecache create secret generic splicecache-store \
  --from-file=store_url=store_url
```

```yaml
externalStore:
  existingSecret: splicecache-store
  urlKey: store_url
```

A store cluster works as well as a single store server. Put the URL of any
one node in the Secret. A cluster has database 0 only, so leave the database
number out of the URL or use `/0`. SpliceCache learns the other nodes from
that node and connects to each of them at the address the cluster announces:
every node must be reachable from the pods, and allowed in
`networkPolicy.egress.externalStore` when network policies are on. The
bundled store server stays a single instance.

What SpliceCache expects from the store server (from every node of a
cluster):

- The append-only file enabled (`appendonly yes`, `appendfsync everysec`).
  `splicecache-cli doctor` reads these settings from the store server and
  reports them as the check "store durability". In full mode the readiness
  gate runs the same checks strictly: with the append-only file off, pods
  stay unready.
- `maxmemory-policy noeviction`. SpliceCache removes entries itself and
  reports a refused write as an error; the store server must not evict
  entries on its own.

### Bundled store server (evaluation)

`store.enabled: true` adds one store server as a StatefulSet with a headless
Service and a volume claim. It has no replication and no failover.

The chart has no default image. `store.image.repository` and
`store.image.tag` are required; rendering stops with a message when they are
missing. Use the image of a RESP2 key-value server that you have verified
with SpliceCache. The chart makes these assumptions about the image:

- Its entrypoint accepts the path of a configuration file as its only
  argument. The container is started with `args: ["/etc/store/store.conf"]`
  and no `command`.
- It understands the directives the chart writes into `store.conf`: `port`,
  `dir`, `appendonly`, `appendfsync`, `maxmemory`, `maxmemory-policy`,
  `include` and, in the included file, `requirepass`.
- It runs as a non-root user with a read-only root filesystem, writing only
  to `/data` and `/tmp`. `store.podSecurityContext` sets user, group and
  `fsGroup` 10001; change the ids if the image needs others.

The configuration is `appendonly yes`, `appendfsync everysec`,
`maxmemory-policy noeviction` and `dir /data`. The password is not in the
ConfigMap: `store.conf` includes `/run/secrets/store/auth.conf`, a file
mounted from the Secret. The pod is probed with a TCP check on port 6379.
Keep `store.maxmemory` below `store.resources.limits.memory`, with room for
the rewrite of the append-only file.

Either give the password in values (`store.auth.password`; the chart then
creates the Secret with `store_password`, `store_auth.conf` and `store_url`),
or create the Secret yourself with the two keys the pods read. The Service of
the store server is named `<release name>-store` when the release name
contains `splicecache`, otherwise `<release name>-splicecache-store`:

```sh
PASSWORD=$(openssl rand -hex 24)
printf 'requirepass %s\n' "$PASSWORD" > store_auth.conf
printf 'resp://:%s@splicecache-store:6379/0' "$PASSWORD" > store_url
kubectl --namespace splicecache create secret generic splicecache-store \
  --from-file=store_auth.conf=store_auth.conf \
  --from-file=store_url=store_url
```

```yaml
store:
  enabled: true
  image:
    repository: <your registry>/<store server image>
    tag: "<tag>"
  auth:
    existingSecret: splicecache-store
```

The volume claim of the StatefulSet is not deleted by `helm uninstall`.

## Replicas

More than one replica requires remote storage. With in-process storage
(`demo` mode, or `storage.backend: memory`) every pod keeps its own separate
cache: a result stored by one pod is not visible to the others, and an
invalidation only reaches the pod that received it. The chart therefore
refuses `replicaCount > 1` and `autoscaling.enabled` with in-process storage.

Tenant limits (`config.limits.tenant_concurrent`, `tenant_rate_per_s`,
`tenant_burst`) follow `config.limits.enforcement`. With the default `auto`
and remote storage they are counted in the store and shared by all replicas;
with in-process storage each pod counts on its own. `server` forces per-pod
counting, `cluster` asks for shared counting. If the store cannot count at
some moment, the pod counts on its own for that request and records
`splicecache_store_errors_total{op="limits"}`.

All replicas must use the same scope secret. The scope secret is an input to
the identifiers under which entries are stored; pods with different secrets
would not find each other's entries. Using one Secret for the release, as the
chart does, guarantees this. Separate releases that share one store database
and are meant to share entries need the same scope secret as well.

## Resource limits and the server's own caps

The server limits itself from the container limits, so
`resources.limits` is the place to size it.

| Kubernetes setting | Server setting | Effect |
|---|---|---|
| `resources.limits.memory` | `config.resources.max_memory: auto` | The server reads the container memory limit and uses 90% of it as its process memory limit. Without a memory limit there is no cap. |
| (derived) | `config.resources.cache_memory: auto` | Half of the process memory limit. It is the budget of the in-process store (`storage.backend: memory`). |
| `resources.limits.cpu` | `config.resources.cpu_threads: 0` | `0` leaves the number of scheduler threads to the Go runtime, which follows the container CPU limit. A positive number fixes it. |

Notes:

- With remote storage each pod also keeps a local tier of
  `config.storage.local_tier_bytes` (server default 268435456, 256 MiB). Keep
  the memory limit comfortably above it.
- `config.resources.max_connections` (server default 10000) caps the open
  connections of the API listener and of the RESP2 listener.
- Explicit sizes are possible, for example `max_memory: 3GiB`; `"0"` removes
  a cap.
- At start the server logs one `resources` line with the applied values
  (`cpu_threads`, `memory_limit_bytes`, `memory_limit_source`,
  `cache_memory_bytes`, `max_connections`). Check it after changing limits.

## Probes and shutdown

- Startup and liveness probes call `/livez` on port 7412. It reflects the
  server process only, never a dependency, so a store or engine outage does
  not restart pods. `probes.startup.failureThreshold` x
  `probes.startup.periodSeconds` (default 60 x 5 s) is the time the process
  gets to open its listener.
- The readiness probe calls `/readyz`. It is false until the store answers
  and, in full mode, until prefix reuse was verified on the model engine.
  A pod that is not ready receives no traffic but is not restarted. To see
  the reason: `kubectl exec deploy/splicecache -- splicecache-cli health`.
- On SIGTERM the server stops gracefully within
  `config.server.graceful_shutdown_s` (default 30).
  `terminationGracePeriodSeconds` defaults to that value plus 15.
- `config.server.admin_tls: true` serves the diagnostics listener over TLS
  with the same certificate as the API; it needs `tls_cert_file` and
  `tls_key_file`. The chart then sets `scheme: HTTPS` on the three probes
  (the kubelet does not verify the certificate), scrapes with `https` in the
  ServiceMonitor (set `serviceMonitor.tlsConfig`), and passes `--admin-tls`
  to the client in the `helm test` pod. That client verifies the
  certificate: it must be valid for the name of the diagnostics Service and
  issued by a certificate authority the image trusts; otherwise set
  `tests.enabled: false`. Inside a server pod, run the client with
  `--admin-tls` and an `--admin-addr` the certificate is valid for.
- `config.resp.tls: true` serves the RESP2 listener over TLS with the server
  certificate; it needs `tls_cert_file` and `tls_key_file` too. The RESP2
  port of the API Service (`service.respPort`) then carries TLS, and clients
  must connect with TLS.
- The API is plain HTTP unless `config.server.tls_cert_file` and
  `tls_key_file` are set (mount the certificate with `extraVolumes`).
  Otherwise terminate TLS in front of the server, for example at the
  Ingress. The server logs a warning about listening without TLS outside
  demo mode; inside a pod that is expected.

## Environment variables

The server reads `SPLICECACHE_MODE`, `SPLICECACHE_VERSION` and variables of
the form `SPLICECACHE_<SECTION>__<KEY>` (two underscores) as configuration
overrides; they take precedence over the file. Use `extraEnv` for that, for
example `SPLICECACHE_LIMITS__MAX_CONCURRENT`. Other variables are ignored by
the server. The chart sets `SPLICECACHE_ADDR`, `SPLICECACHE_ADMIN_ADDR` and,
where a token file is available, `SPLICECACHE_TOKEN_FILE` for the client
inside the pod. It also sets `enableServiceLinks: false`, because the pods do
not use the service-discovery variables Kubernetes can inject.

## Network exposure

- `service.type` and `ingress.*` only concern the API port.
- The diagnostics Service is always `ClusterIP`. `/metrics`, `/livez` and
  `/readyz` need no token; `/admin/v1/*` needs a bearer token with the
  operator or admin role.
- With `networkPolicy.enabled: true` the API port accepts the peers in
  `networkPolicy.ingress.apiFrom` (default: pods of the release namespace),
  the diagnostics port accepts the peers in
  `networkPolicy.ingress.diagnosticsFrom` and the chart's test pod, and
  egress is limited to DNS, the store server and the destinations you list for the model
  engine and the embedding service. The policies only take effect when the
  network plugin enforces NetworkPolicy. The default DNS rule targets pods
  labelled `k8s-app: kube-dns` in `kube-system`; adjust
  `networkPolicy.egress.dns.to` if your cluster resolves names differently,
  for example through a node-local cache.

## Monitoring

`serviceMonitor.enabled` and `prometheusRule.enabled` create
`monitoring.coreos.com/v1` resources when the cluster reports that API. With
`helm template`, or with tools that render without cluster access, either
pass `--api-versions monitoring.coreos.com/v1` or set `force: true`.

The alert thresholds under `prometheusRule.thresholds` are starting points,
not measured recommendations. A dashboard, the same alerts as a plain rule
file and a scrape configuration for setups without the Prometheus Operator
are in `deploy/observability/`.

## Upgrade

```sh
helm upgrade splicecache deploy/helm/splicecache \
  --namespace splicecache -f my-values.yaml
```

- A change of anything under `config` changes the checksum annotation of the
  pod template, so the pods are replaced by a rolling update.
- With one replica the update still starts the new pod before the old one
  stops (`maxSurge: 1`, `maxUnavailable: 0`). With in-process storage the new
  pod starts with an empty cache.
- Selector labels are the name and the instance only; they do not change
  between chart versions, so upgrades never need a Deployment to be deleted.

## Rollback

```sh
helm history splicecache --namespace splicecache
helm rollback splicecache <revision> --namespace splicecache
```

A rollback restores the previous chart, values and image. Whether the data in
the store server is still usable is decided by the data schema, see below.

## Versions

Three numbers matter. They change independently.

| Number | Where | Meaning |
|---|---|---|
| Chart `version` | `Chart.yaml` | Version of these templates. |
| `appVersion` | `Chart.yaml` | Version of the server; the default image tag. Override with `image.tag` or `image.digest`. |
| Data schema | built into the server | Layout of stored records and store keys. Currently `1`; its keys start with `sc:v1` (`config.storage.prefix`). |

- `version` and `appVersion` are kept equal to the repository's `VERSION`
  file by `scripts/set-version.sh`. Do not edit them by hand.
- `config.version` is the configuration file schema (currently `1`). It is
  not the server version.
- Releases with the same data schema can be upgraded and rolled back against
  the same store data. The server never reads records written under another
  data schema; such records expire by their time to live.
- `splicecache-server version` prints the release, the data schema and the
  configuration schema of an image:
  `kubectl exec deploy/splicecache -- splicecache-server version`.

## Uninstall

```sh
helm uninstall splicecache --namespace splicecache
```

Not removed: Secrets you created yourself, and the volume claim of the
bundled store server (`kubectl --namespace splicecache get pvc`). Delete them
separately when the data is no longer needed.

## Values

### General

| Key | Default | Description |
|---|---|---|
| `nameOverride` | `""` | Replaces the chart name in resource names and in `app.kubernetes.io/name`. |
| `fullnameOverride` | `""` | Replaces the whole computed resource name prefix. |
| `commonLabels` | `{}` | Labels added to every resource. |
| `image.repository` | `ghcr.io/snclabs/splice-cache` | Image repository. |
| `image.tag` | `""` | Image tag. Empty: the chart's `appVersion`. |
| `image.digest` | `""` | Image digest (`sha256:...`). Used instead of the tag when set. |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy. |
| `imagePullSecrets` | `[]` | Image pull Secrets, as a list of `{name: ...}`. |
| `replicaCount` | `1` | Number of pods. More than one requires remote storage. Ignored when the autoscaler is enabled. |
| `strategy` | rolling update, `maxSurge: 1`, `maxUnavailable: 0` | Deployment update strategy. |
| `revisionHistoryLimit` | `5` | Old ReplicaSets kept for rollback. |

### Server configuration (`config`)

Everything under `config` is rendered into `splicecache.yaml`. The keys are
the server's own configuration keys; keys that are left out keep the server
default of the mode. The table lists the keys present in `values.yaml`. Any
other key of the server configuration can be added in the same section; the
comments in `values.yaml` and `values.schema.json` list them all.

| Key | Default | Description |
|---|---|---|
| `config.version` | `1` | Configuration schema version. |
| `config.mode` | `demo` | `demo`, `standard` or `full`. |
| `config.server.bind` | `0.0.0.0` | Listen address inside the pod. |
| `config.server.port` | `7410` | API port; also the container port. |
| `config.server.admin_port` | `7412` | Diagnostics port; also the container port. |
| `config.server.graceful_shutdown_s` | `30` | Seconds in-flight requests get after SIGTERM. Other keys: `admin_bind`, `max_request_bytes`, `request_timeout_ms`, `startup_wait_s`, `tls_cert_file`, `tls_key_file`, `admin_tls`. |
| `config.resp.enabled` | `false` | Enables the RESP2 listener and adds its port to the pod and the API Service. |
| `config.resp.port` | `7411` | RESP2 port. Other keys: `bind`, `event_loop`, `io_threads`, `tls`. |
| `config.auth` | `{}` | Keys: `required`, `policy_epoch`. |
| `config.storage` | `{}` | Keys: `backend`, `url`, `prefix`, `timeout_ms`, `pool_size`, `default_ttl_s`, `max_entry_bytes`, `max_namespace_bytes`, `lease_ttl_ms`, `read_consistency`, `bounded_staleness_ms`, `local_tier_bytes`, `response_cache`. |
| `config.planner` | `{}` | Keys: `max_depth`, `max_nodes`, `max_parallel`, `max_replans`. |
| `config.semantic` | `{}` | Keys: `enabled`, `embedder`, `embeddings_url`, `embedding_model`, `top_k`, `min_similarity`, `policy_file`, `require_condition_check`, `timeout_ms`. |
| `config.inference` | `{}` | Keys: `engine`, `base_url`, `model`, `metrics_url`, `prefix_cache`, `isolate_by_scope`, `timeout_ms`, `max_tokens`, `prompt_revision`. |
| `config.catalog` | `{}` | Keys: `file`. |
| `config.limits` | `{}` | Keys: `max_concurrent`, `queue_limit`, `tenant_concurrent`, `tenant_rate_per_s`, `tenant_burst`, `enforcement`, `max_query_bytes`, `conversation_ttl_s`, `preview_ttl_s`, `leaf_retries`, `wait_for_leader_ms`, `plan_memo_entries`, `trace_buffer_size`, `slowlog_buffer_size`. |
| `config.resources.max_memory` | `auto` | Process memory limit: `auto`, `"0"` or a size. |
| `config.resources.cache_memory` | `auto` | Budget of the in-process store: `auto`, `"0"` or a size. |
| `config.resources.cpu_threads` | `0` | `0`: the Go runtime follows the container CPU limit. Positive: fixed number of threads. |
| `config.observability.log_format` | `json` | `text` or `json`. Other keys: `metrics`, `log_raw_queries`, `trace_ttl_s`, `slowlog_ms`, `verify_sample_rate`, `audit_file`. |

Keys the chart sets itself, overriding values: `server.runtime_dir`
(`/run/splicecache`, an emptyDir), `auth.credentials_file`,
`auth.scope_secret_file`, `storage.backend` and `storage.url_file` (when a
store server is configured), `inference.api_key_file`, `semantic.api_key_file`.

#### Semantic policy file

`config.semantic.policy_file` names an optional file that holds the frozen
similarity settings in one reviewed place. The chart does not render it.
Create it yourself, keep it in a ConfigMap and mount it:

```yaml
# semantic-policy.yaml
version: 1
min_similarity: 0.82
top_k: 8
require_condition_check: true
# Groups of words your domain treats as the same. Each word is rewritten to
# the first word of its group before comparison. A word may appear in one
# group only. Write each group as a flow list, as shown.
synonyms:
  - [connection, link, session]
  - [slower, longer, increased]
tuned_on: "describe the data the threshold was tuned on"
frozen_at: ""
```

```sh
kubectl --namespace splicecache create configmap splicecache-semantic-policy \
  --from-file=semantic-policy.yaml
```

```yaml
config:
  semantic:
    policy_file: /etc/splicecache-policy/semantic-policy.yaml
extraVolumes:
  - name: semantic-policy
    configMap:
      name: splicecache-semantic-policy
extraVolumeMounts:
  - name: semantic-policy
    mountPath: /etc/splicecache-policy
    readOnly: true
```

The file accepts the keys `version`, `min_similarity`, `top_k`,
`require_condition_check`, `synonyms`, `tuned_on` and `frozen_at`; the server
rejects any other key. `min_similarity`, `top_k` and
`require_condition_check` override the values under `config.semantic`.
`synonyms` is a list of word lists with at least two words each; changing
the groups starts a fresh candidate index. The chart cannot see changes of
this ConfigMap: after editing it run
`kubectl rollout restart deployment/splicecache`.

`config.inference.base_url` is the base of an OpenAI-compatible API including
its version path, for example `http://host:8000/v1`.
`config.semantic.embeddings_url` is the full URL of the embeddings endpoint.

### Secrets

| Key | Default | Description |
|---|---|---|
| `secrets.existingSecret` | `""` | Existing Secret holding the keys named under `secrets.keys`. Recommended. |
| `secrets.create` | `false` | Create the Secret from the values below. Evaluation only. |
| `secrets.credentials` | `""` | Content of the credentials file. With `create` only. |
| `secrets.scopeSecret` | `""` | Scope secret, at least 32 characters. With `create` only. |
| `secrets.inferenceApiKey` | `""` | Model engine API key. With `create` only. |
| `secrets.semanticApiKey` | `""` | Embedding service API key. With `create` only. |
| `secrets.adminToken` | `""` | Plain admin token for the in-pod client. With `create` only. |
| `secrets.keys.credentials` | `credentials` | Key of the credentials file. |
| `secrets.keys.scopeSecret` | `scope-secret` | Key of the scope secret. |
| `secrets.keys.inferenceApiKey` | `""` | Key of the model engine API key. Empty: not mounted. |
| `secrets.keys.semanticApiKey` | `""` | Key of the embedding service API key. Empty: not mounted. |
| `secrets.keys.adminToken` | `""` | Key of a plain admin token. Empty: not mounted. |

### Store server

| Key | Default | Description |
|---|---|---|
| `externalStore.existingSecret` | `""` | Existing Secret holding the URL of the store server. |
| `externalStore.urlKey` | `store_url` | Key of the URL in that Secret. |
| `store.enabled` | `false` | Deploy the bundled single store server. |
| `store.image.repository` | `""` | Image repository of the store server. Required when enabled; no default. |
| `store.image.tag` | `""` | Image tag of the store server. Required when enabled; no default. |
| `store.image.pullPolicy` | `IfNotPresent` | Image pull policy of the store server. |
| `store.auth.existingSecret` | `""` | Existing Secret holding the URL and the authentication file. |
| `store.auth.urlKey` | `store_url` | Key of the connection URL. |
| `store.auth.authConfKey` | `store_auth.conf` | Key of the authentication file (`requirepass <password>`). |
| `store.auth.passwordKey` | `store_password` | Key under which a chart-created Secret also keeps the bare password. |
| `store.auth.password` | `""` | Password when no existing Secret is given: at least 16 characters from `A-Z a-z 0-9 . _ ~ -`. |
| `store.database` | `0` | Logical database in the chart-created URL. |
| `store.maxmemory` | `384mb` | The `maxmemory` directive. Empty: not set. |
| `store.extraConfig` | `""` | Extra lines for `store.conf`. |
| `store.persistence.enabled` | `true` | Keep the data on a volume claim. `false`: emptyDir. |
| `store.persistence.storageClass` | `""` | Storage class. Empty: cluster default. |
| `store.persistence.accessModes` | `[ReadWriteOnce]` | Access modes of the claim. |
| `store.persistence.size` | `8Gi` | Size of the claim. |
| `store.resources` | requests 100m / 512Mi, limit 512Mi memory | Requests and limits of the store server. |
| `store.podSecurityContext` | non-root, uid/gid/fsGroup 10001, `RuntimeDefault` seccomp | Pod security context of the store server. |
| `store.securityContext` | no privilege escalation, read-only root, all capabilities dropped | Container security context of the store server. |
| `store.terminationGracePeriodSeconds` | `60` | Seconds the store server gets to stop. |
| `store.podAnnotations` | `{}` | Annotations of the store pod. |
| `store.podLabels` | `{}` | Labels of the store pod. |
| `store.nodeSelector` | `{}` | Node selector of the store pod. |
| `store.tolerations` | `[]` | Tolerations of the store pod. |
| `store.affinity` | `{}` | Affinity of the store pod. |
| `store.priorityClassName` | `""` | Priority class of the store pod. |

### Pod

| Key | Default | Description |
|---|---|---|
| `serviceAccount.create` | `true` | Create a ServiceAccount. |
| `serviceAccount.name` | `""` | Its name. Empty: the release's computed name, or `default` when not created. |
| `serviceAccount.annotations` | `{}` | Annotations of the ServiceAccount. |
| `serviceAccount.automount` | `false` | Mount the ServiceAccount token. The server does not call the Kubernetes API. |
| `podAnnotations` | `{}` | Annotations of the server pods. |
| `podLabels` | `{}` | Extra labels of the server pods. |
| `podSecurityContext` | non-root, uid/gid/fsGroup 10001, `RuntimeDefault` seccomp | Pod security context. |
| `securityContext` | no privilege escalation, read-only root, all capabilities dropped | Container security context. |
| `resources` | requests 250m / 1Gi, limits 2 CPU / 1Gi | Requests and limits; see [Resource limits](#resource-limits-and-the-servers-own-caps). |
| `terminationGracePeriodSeconds` | `null` | Null: `config.server.graceful_shutdown_s` + 15. |
| `probes.startup` | period 5 s, timeout 3 s, 60 failures | Startup probe timing (`/livez`). |
| `probes.liveness` | period 10 s, timeout 3 s, 3 failures | Liveness probe timing (`/livez`). |
| `probes.readiness` | period 5 s, timeout 3 s, 3 failures, 1 success | Readiness probe timing (`/readyz`). |
| `lifecycle` | `{}` | Container lifecycle hooks. |
| `extraArgs` | `[]` | Extra arguments for `splicecache-server`. |
| `extraEnv` | `[]` | Extra environment variables. |
| `extraEnvFrom` | `[]` | Extra `envFrom` sources. |
| `extraVolumes` | `[]` | Extra volumes. |
| `extraVolumeMounts` | `[]` | Extra volume mounts. |
| `nodeSelector` | `{}` | Node selector. |
| `tolerations` | `[]` | Tolerations. |
| `affinity` | `{}` | Affinity. |
| `priorityClassName` | `""` | Priority class. |
| `topologySpreadConstraints` | `[]` | Topology spread constraints. A constraint without `labelSelector` gets the selector of the server pods. |

### Network

| Key | Default | Description |
|---|---|---|
| `service.type` | `ClusterIP` | Type of the API Service. |
| `service.port` | `7410` | API Service port. |
| `service.respPort` | `7411` | RESP2 Service port; only with `config.resp.enabled`. Carries TLS with `config.resp.tls`. |
| `service.annotations` | `{}` | Annotations of the API Service. |
| `service.labels` | `{}` | Extra labels of the API Service. |
| `diagnosticsService.port` | `7412` | Port of the diagnostics Service (always `ClusterIP`). |
| `diagnosticsService.annotations` | `{}` | Annotations of the diagnostics Service. |
| `diagnosticsService.labels` | `{}` | Extra labels of the diagnostics Service. |
| `ingress.enabled` | `false` | Create an Ingress for the API. |
| `ingress.className` | `""` | Ingress class. |
| `ingress.annotations` | `{}` | Ingress annotations. |
| `ingress.hosts` | `[]` | Hosts: `{host, paths: [{path, pathType}]}`. Paths default to `/`, `Prefix`. |
| `ingress.tls` | `[]` | TLS entries: `{secretName, hosts}`. |
| `networkPolicy.enabled` | `false` | Create NetworkPolicies. |
| `networkPolicy.ingress.apiFrom` | all pods of the release namespace | Peers allowed to the API port. Empty list: nobody. |
| `networkPolicy.ingress.diagnosticsFrom` | `[]` | Peers allowed to the diagnostics port. |
| `networkPolicy.egress.enabled` | `true` | Restrict egress. |
| `networkPolicy.egress.dns.to` | `kube-dns` pods in `kube-system` | DNS peers. |
| `networkPolicy.egress.dns.ports` | `[53]` | DNS ports (UDP and TCP). |
| `networkPolicy.egress.externalStore.to` | `[]` | Peers of an external store server. |
| `networkPolicy.egress.externalStore.ports` | `[]` | Ports of an external store server. |
| `networkPolicy.egress.inference.to` | `[]` | Peers of the model engine. |
| `networkPolicy.egress.inference.ports` | `[]` | Ports of the model engine. |
| `networkPolicy.egress.embeddings.to` | `[]` | Peers of the embedding service. |
| `networkPolicy.egress.embeddings.ports` | `[]` | Ports of the embedding service. |
| `networkPolicy.egress.extraRules` | `[]` | Extra egress rules in NetworkPolicy syntax. |

For each egress target a rule is rendered when `to` or `ports` is not empty.
An empty `to` with ports allows those ports to any destination.

### Scaling and availability

| Key | Default | Description |
|---|---|---|
| `autoscaling.enabled` | `false` | Create a HorizontalPodAutoscaler. Requires remote storage. |
| `autoscaling.minReplicas` | `2` | Minimum replicas. |
| `autoscaling.maxReplicas` | `6` | Maximum replicas. |
| `autoscaling.targetCPUUtilizationPercentage` | `70` | CPU target in percent of the request. Null: none. |
| `autoscaling.targetMemoryUtilizationPercentage` | `null` | Memory target in percent of the request. Null: none. |
| `autoscaling.metrics` | `[]` | Extra metrics in `autoscaling/v2` syntax. |
| `autoscaling.behavior` | `{}` | Scaling behaviour in `autoscaling/v2` syntax. |
| `podDisruptionBudget.enabled` | `false` | Create a PodDisruptionBudget. |
| `podDisruptionBudget.minAvailable` | `null` | Minimum available pods. Takes precedence over `maxUnavailable` when set. |
| `podDisruptionBudget.maxUnavailable` | `1` | Maximum unavailable pods. |

### Monitoring

| Key | Default | Description |
|---|---|---|
| `serviceMonitor.enabled` | `false` | Create a ServiceMonitor for `/metrics` on the diagnostics Service. |
| `serviceMonitor.force` | `false` | Render it even when the cluster does not report the API. |
| `serviceMonitor.namespace` | `""` | Namespace. Empty: the release namespace. |
| `serviceMonitor.labels` | `{}` | Extra labels. |
| `serviceMonitor.interval` | `30s` | Scrape interval. |
| `serviceMonitor.scrapeTimeout` | `10s` | Scrape timeout. |
| `serviceMonitor.tlsConfig` | `{}` | TLS settings of the scrape. Needed with `config.server.admin_tls`. |
| `serviceMonitor.relabelings` | `[]` | Target relabelings. |
| `serviceMonitor.metricRelabelings` | `[]` | Metric relabelings. |
| `prometheusRule.enabled` | `false` | Create a PrometheusRule with the alerts. |
| `prometheusRule.force` | `false` | Render it even when the cluster does not report the API. |
| `prometheusRule.namespace` | `""` | Namespace. Empty: the release namespace. |
| `prometheusRule.labels` | `{}` | Extra labels. |
| `prometheusRule.selector` | `""` | Label matchers used in every expression. Empty: the namespace and job the ServiceMonitor produces. |
| `prometheusRule.thresholds.errorRatio` | `0.05` | Share of requests with status `error`. |
| `prometheusRule.thresholds.latencyP95Seconds` | `2` | 95th percentile latency in seconds. |
| `prometheusRule.thresholds.publishRefusedPerSecond` | `0.1` | Publish refusals per second. |
| `prometheusRule.thresholds.reuseRejectionFactor` | `3` | Reuse rejections: factor over the average of the previous 6 hours. |
| `prometheusRule.thresholds.reuseRejectionMinPerSecond` | `0.2` | Reuse rejections: minimum rate before the alert applies. |
| `prometheusRule.alertLabels` | `{}` | Extra labels on every alert. |
| `prometheusRule.extraGroups` | `[]` | Extra rule groups. |

### Tests

| Key | Default | Description |
|---|---|---|
| `tests.enabled` | `true` | Render the `helm test` pod. |

## Checking the chart without a cluster

```sh
helm lint deploy/helm/splicecache
helm lint deploy/helm/splicecache -f deploy/helm/splicecache/examples/values-standard.yaml
helm template splicecache deploy/helm/splicecache \
  -f deploy/helm/splicecache/examples/values-ha.yaml \
  --api-versions monitoring.coreos.com/v1
```

To check the rendered server configuration with the server itself, extract
`splicecache.yaml` from the rendered ConfigMap and run
`splicecache-server check --config splicecache.yaml`. Outside a pod the
secret files it names do not exist, so only the `configuration` findings are
meaningful.
