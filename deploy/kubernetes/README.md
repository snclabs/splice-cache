# Kubernetes manifests for SpliceCache (Kustomize)

Plain manifests for people who do not use Helm. They are built with
Kustomize, which is part of `kubectl` (`kubectl kustomize`, `kubectl apply
-k`). The Helm chart in `deploy/helm/splicecache` covers the same ground with
more options.

```
deploy/kubernetes/
  base/                 one server in demo mode
  overlays/demo/        the base, sized down
  overlays/standard/    remote storage, authentication, a single store server
  overlays/ha/          standard plus replicas, autoscaler, disruption budget, network policies
```

Everything is created in the namespace `splicecache` with fixed names:
Deployment and API Service `splicecache`, diagnostics Service
`splicecache-diagnostics`, store server `splicecache-store`.

## Render without touching a cluster

```sh
kubectl kustomize deploy/kubernetes/overlays/demo
kubectl kustomize deploy/kubernetes/overlays/standard
kubectl kustomize deploy/kubernetes/overlays/ha
```

`kubectl kustomize` only reads the files and prints the result.

## Demo

In-process storage, no authentication, nothing persisted. For trying
SpliceCache out.

```sh
kubectl apply -k deploy/kubernetes/overlays/demo
kubectl --namespace splicecache rollout status deployment/splicecache

kubectl --namespace splicecache exec deploy/splicecache -- splicecache-cli health
kubectl --namespace splicecache port-forward service/splicecache 7410:7410
curl http://127.0.0.1:7410/v1/ping
```

## Standard

Remote storage and required authentication. Results are kept on a store
server: an external key-value server that speaks RESP2 and supports
server-side scripts, sorted sets and an append-only file.

1. Set the image of the store server under `images` in
   `overlays/standard/kustomization.yaml`. There is no default: the entry
   there is a placeholder that cannot be pulled. Use the image of a RESP2
   key-value server that you have verified with SpliceCache; its entrypoint
   must accept the path of a configuration file as its only argument.
2. Create the Secrets `splicecache-secrets` and `splicecache-store` as
   described in `overlays/standard/secrets/README.md`. The overlay refers to
   them by name; it contains no secret material and generates none.
3. Edit `overlays/standard/splicecache.yaml`: replace the placeholder
   `semantic.embeddings_url` and `semantic.embedding_model` with your
   embedding service, or switch the embedder as the comment there explains.
4. Apply:

```sh
kubectl apply -k deploy/kubernetes/overlays/standard
kubectl --namespace splicecache rollout status statefulset/splicecache-store
kubectl --namespace splicecache rollout status deployment/splicecache
```

The store server in this overlay is one instance with an append-only file on
a volume claim, `maxmemory-policy noeviction` and a password that it reads
from a file mounted from the Secret. It has no replication and no failover.
The pod runs as user and group 10001 with a read-only root filesystem and is
probed with a TCP check on port 6379; adjust `store.yaml` if your image needs
other ids. To use a store server you operate yourself, keep its URL in the
`splicecache-store` Secret and remove `store.yaml`, the `store-image` entry
and the `splicecache-store-config` generator from
`overlays/standard/kustomization.yaml`.

Full mode (a model engine with verified prefix reuse) is not a separate
overlay. Start from the standard overlay, set `mode: full` and the
`inference` section in `splicecache.yaml` (`engine`, `base_url`, `model`,
`prefix_cache: required`). A pod in full mode does not become ready until
prefix reuse was verified on the engine.

## HA

The standard overlay plus:

- an autoscaler (3 to 10 replicas, CPU target 70%), which owns the replica
  count: the overlay removes `spec.replicas` from the Deployment so that
  applying it again does not reset the count;
- a PodDisruptionBudget (`maxUnavailable: 1`);
- topology spread over zones and nodes;
- NetworkPolicies for the server and for the store server.

```sh
kubectl apply -k deploy/kubernetes/overlays/ha
```

Before applying:

- Set the store image, create the Secrets and edit the configuration as for
  the standard overlay (the HA overlay builds on its files).
- Review `overlays/ha/networkpolicy.yaml`. The selectors marked "placeholder"
  (monitoring namespace, embedding service namespace and port) describe a
  typical layout and must be replaced with yours. The policies take effect
  only when the network plugin enforces NetworkPolicy.
- The autoscaler needs the metrics API.
- The store server is still the single instance from the standard overlay.
  For a deployment that must survive its loss, use a highly available store
  server; `overlays/ha/kustomization.yaml` contains commented patches
  that drop the bundled instance.

### Why more than one replica needs remote storage

With in-process storage (demo mode, or `storage.backend: memory`) every pod
keeps its own separate cache: a result stored by one pod is not visible to
the others, and an invalidation reaches only the pod that received it. Run
more than one replica only with remote storage. With remote storage the
tenant limits are counted in the store and shared by all replicas
(`limits.enforcement: auto`). All replicas must also read
the same scope secret, because it is an input to the identifiers under which
entries are stored; mounting one Secret into every pod, as these manifests
do, guarantees that.

## What the manifests set, and why

- Security: the pods run as user and group 10001, non-root, with
  a read-only root filesystem, all capabilities dropped, no privilege
  escalation and the `RuntimeDefault` seccomp profile. The namespace is
  labelled to enforce the `restricted` Pod Security Standard.
- Secrets are mounted as files under `/run/secrets/splicecache/` with mode
  `0440` and `fsGroup: 10001`. The server refuses secret files that other
  users can read.
- `enableServiceLinks: false`: the pods do not use the service-discovery
  variables Kubernetes can inject. The server reads `SPLICECACHE_MODE`,
  `SPLICECACHE_VERSION` and variables of the form
  `SPLICECACHE_<SECTION>__<KEY>` as configuration overrides and ignores other
  variables.
- Probes: startup and liveness call `/livez` (the process only), readiness
  calls `/readyz` (dependencies), both on the diagnostics port 7412. If you
  set `server.admin_tls: true` (diagnostics over TLS, which also needs
  `server.tls_cert_file` and `server.tls_key_file`), add `scheme: HTTPS` to
  the three probes in `base/deployment.yaml`.
- Shutdown: `terminationGracePeriodSeconds: 45`, which is
  `server.graceful_shutdown_s` (30) plus a margin. Change both together.
- Resources: the server derives its own caps from the container limits.
  `resources.max_memory: auto` uses 90% of the memory limit as the process
  memory limit. `resources.cpu_threads: 0` leaves the number of scheduler
  threads to the Go runtime, which follows the CPU limit.
- The diagnostics port has its own `ClusterIP` Service. Do not route an
  Ingress or a LoadBalancer to it: `/metrics` needs no token.
- A change of `splicecache.yaml` changes the hash in the generated ConfigMap
  name, so applying the overlay again starts a rolling update.

## Changing things

- Image version: `images` in `base/kustomization.yaml` (and the
  `app.kubernetes.io/version` label next to it). Keep both equal to the
  repository's `VERSION` file. To pin another version in an overlay, add an
  `images` entry there.
- Configuration: edit the `splicecache.yaml` of the overlay. The keys are the
  server's configuration keys; the server rejects unknown ones at start. To
  check a file before applying it, run
  `splicecache-server check --config <file>`; outside a pod the secret files
  it names do not exist, so only the `configuration` findings are meaningful.
- Exposure: put an Ingress or a Gateway route in front of the `splicecache`
  Service, port 7410, and terminate TLS there. The manifests do not include
  one because it depends on the cluster.
- Monitoring: see `deploy/observability/` for a scrape configuration, alert
  rules and a dashboard.

## Remove

```sh
kubectl delete -k deploy/kubernetes/overlays/standard
```

This deletes the namespace and everything in it, including the Secrets you
created there and the volume claim of the bundled store server.
