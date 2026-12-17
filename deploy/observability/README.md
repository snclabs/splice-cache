# Observability for SpliceCache

Files for monitoring SpliceCache with Prometheus and Grafana.

| File | Purpose |
|---|---|
| `prometheus-scrape.yaml` | Example scrape configuration for the diagnostics port. |
| `prometheus-alerts.yaml` | Alerting rules, as a plain Prometheus rule file. |
| `grafana-dashboard.json` | A Grafana dashboard. |

With the Prometheus Operator and the Helm chart you do not need the first two
files: set `serviceMonitor.enabled` and `prometheusRule.enabled` in the chart
instead. The alerts are the same.

## Where the metrics are

SpliceCache serves Prometheus metrics at `GET /metrics` on its diagnostics
port (7412 by default), without authentication. The port speaks plain HTTP
unless `server.admin_tls` is on. The same
port serves `/livez`, `/readyz` and the token-protected `/admin/v1/*`, so keep
it cluster-internal; the deployment assets in this repository give it a
separate `ClusterIP` Service. `observability.metrics: false` in the server
configuration turns the endpoint off.

## Metrics

Counters:

| Metric | Labels | Meaning |
|---|---|---|
| `splicecache_requests_total` | `interface`, `status` | Requests by interface and cache outcome. `status` is `full`, `partial`, `miss`, `bypass` or `error`. |
| `splicecache_nodes_total` | `action` | Plan nodes by how they were satisfied: `reuse_exact`, `reuse_semantic`, `compute`, `join`, `aggregate`, `compute_unowned`. `compute_unowned` means another server owned the computation and was slow, so this server computed the result itself; the request is answered and the result is not stored. |
| `splicecache_reuse_rejected_total` | `reason` | Reuse candidates rejected, by reason. |
| `splicecache_reuse_verified_total` | `kind`, `outcome` | Reused results recomputed as a sample and compared. `kind` is `exact` or `semantic`; `outcome` is `match` or `mismatch`. Counted only when `observability.verify_sample_rate` is above 0. |
| `splicecache_store_errors_total` | `op` | Store operations that failed, by operation. `op="publish"` is a failed write of a result. `op="limits"` means shared tenant limits could not be counted in the store; the server counted on its own for that request. |
| `splicecache_publish_refused_total` | `reason` | Results not published because a condition no longer held. |
| `splicecache_engine_calls_total` | `kind`, `outcome` | Model and embedding calls. |
| `splicecache_entries_removed_total` | `cause` | Entries removed: `expired`, `evicted` (by housekeeping), `evicted_on_write` (to make room for a new result in a full namespace), `invalidated`, `source_updated`. |
| `splicecache_auth_failures_total` | `interface` | Rejected credentials. |
| `splicecache_model_cached_tokens_total` | | Prompt tokens the engine reported as reused. |
| `splicecache_model_prompt_tokens_total` | | Prompt tokens sent to the engine. |

Histogram:

| Metric | Meaning |
|---|---|
| `splicecache_request_duration_seconds` | Request latency. It has no labels besides `le`, so latency cannot be broken down by cache status. |

Gauges:

| Metric | Meaning |
|---|---|
| `splicecache_in_flight` | Requests being served. |
| `splicecache_queued` | Requests waiting to be admitted. |
| `splicecache_flights` | Computations in progress. |
| `splicecache_scopes` | Scopes seen by this process. |
| `splicecache_index_vectors` | Vectors in the candidate index. |
| `splicecache_degraded` | Number of dependencies currently degraded: the store (`store`), writes to the store (`store_writes`), the embedding service (`embedding`), the model engine (`engine`). |
| `splicecache_cache_bytes` | Bytes held by the in-process store. Exported with memory storage only. |
| `splicecache_local_tier_bytes` | Bytes held by the local tier. Exported when a local tier is in use (remote storage). |
| `splicecache_uptime_seconds` | Seconds since the process started. |

## Scraping

`prometheus-scrape.yaml` holds a job named `splicecache` in two variants:
Kubernetes service discovery of the diagnostics Service, and fixed targets.
The dashboard and the alert file select that job name. If you rename the job,
change `job="splicecache"` in `prometheus-alerts.yaml`; the dashboard has a
`Job` variable and needs no change.

## Alerts

`prometheus-alerts.yaml` contains three groups.

| Alert | Fires when | Severity |
|---|---|---|
| `SpliceCacheTargetDown` | An instance cannot be scraped for 5 minutes. | critical |
| `SpliceCacheHighErrorRatio` | More than 5% of requests end with status `error`, for 10 minutes. | warning |
| `SpliceCacheHighLatencyP95` | The 95th percentile latency is above 2 seconds, for 10 minutes. | warning |
| `SpliceCacheStoreErrors` | Any store operation keeps failing for 10 minutes. | warning |
| `SpliceCacheStoreWritesFailing` | Writing results to the store (`op="publish"`) keeps failing for 5 minutes. | critical |
| `SpliceCachePublishRefused` | More than 0.1 results per second are refused by the store's conditions, for 15 minutes. | warning |
| `SpliceCacheReuseVerificationMismatch` | A sampled reuse verification found a stored result that differs from its recomputation, in the last 15 minutes. | critical |
| `SpliceCacheDependencyDegraded` | An instance reports a degraded dependency for 5 minutes. | warning |
| `SpliceCacheReuseRejectionSpike` | Reuse rejections exceed three times their average of the previous 6 hours and 0.2 per second, for 15 minutes. | warning |

All thresholds and durations are starting points. They were chosen to be
reasonable defaults, not derived from measurements; tune them to your traffic
before relying on them. In particular:

- The latency threshold depends on whether requests reach a model engine.
- A background rate of publish refusals is expected while sources change.
- The reuse rejection alert compares against the previous 6 hours, so its
  baseline is unreliable until Prometheus has collected a few hours of data.

`SpliceCacheStoreErrors` covers every `op`, including `limits`: while it
fires for `limits`, tenant limits are enforced per server instead of across
the deployment. There is no alert on `compute_unowned`; the dashboard shows
its rate.

Not covered: there is no metric for index rebuild lag today. The degraded
dependency alert and the reuse rejection alert are the signals available for
an index that is stale or unusable.

## Dashboard

Import `grafana-dashboard.json` in Grafana (Dashboards, New, Import) and pick
your Prometheus data source. The data source is a dashboard variable, so
nothing in the file refers to a specific data source.

Variables: `Data source`, `Job` (from `splicecache_uptime_seconds`) and
`Instance` (multiple values, all by default).

Panels:

- Overview: request rate, share of full hits, share of errors, node reuse
  ratio, degraded dependencies, number of instances.
- Requests: rate by cache status, latency (p50, p95, p99 from the histogram),
  in flight and queued, rate by interface.
- Reuse: plan nodes by action, node reuse ratio, reuse rejections by reason,
  reuse verification by outcome, computations without ownership
  (`compute_unowned`), model tokens (cached and prompt) and the cached share.
- Store: store errors by operation, publish refusals by reason, entries
  removed by cause, cache bytes, index vectors and scopes.
- Dependencies and access: degraded dependencies, model and embedding calls,
  authentication failures, uptime.

The dashboard uses only the metrics listed above. Ratio panels show no data
while there is no traffic, because they divide by a rate of zero.

The dashboard JSON uses the `timeseries` and `stat` panels and schema version
39. It has not been imported into a running Grafana as part of this
repository's checks; if your Grafana version reports a migration on import,
accept it.
