# Security

How SpliceCache 0.1.0 authenticates callers, keeps their data apart, handles
secrets and what it writes down. To report a vulnerability see
[SECURITY.md](../../SECURITY.md).

## Modes

| | demo | standard, full |
|---|---|---|
| Token required | no | yes; the server does not start with `auth.required: false` |
| Caller without a token | acts as a `reader` in any namespace | refused, 401 `UNAUTHENTICATED` |
| Scope secret | random, new at every start | from `auth.scope_secret_file` (at least 32 characters) |
| Admin credential | generated at start, written to a file only the same user can read, picked up by the CLI automatically | from the credentials file |

Demo mode is for trying the product on one machine. Do not expose it and do
not put real data into it.

## Roles

A credential has exactly one role. Roles are ordered; each includes the ones
before it.

| Role | May |
|---|---|
| `reader` | ask and plan (`/v1/ask`, `/v1/plan`) in cache modes `normal` and `only`; read request records, entries, info, ping, statistics and the slow log of its own namespaces |
| `operator` | also: cache modes `bypass` and `refresh`; server-wide statistics; preview an invalidation; read a source; rebuild the candidate index; run the doctor; trigger a sweep; `config check` |
| `admin` | also: apply an invalidation; change a source; `config reload`; shutdown |

A request above the caller's role is refused with 403 (`FORBIDDEN`, or
`CACHE_MODE_FORBIDDEN` for a cache mode). The CLI exits with status 3 for 401
and 403.

`/livez`, `/readyz` and `/metrics` on the diagnostics listener need no token.

## Credentials

The credentials file has one line per credential:

```text
# id role tenant group namespaces sha256:<digest of the token>
admin admin default default * sha256:<64 hex characters>
app reader default default default sha256:<64 hex characters>
```

- A token is `sct_` followed by 48 random hexadecimal characters. The file
  stores only its SHA-256 digest, so the file alone cannot be used to log in.
- `namespaces` is a comma-separated list, or `*` for any namespace. The first
  entry is the namespace used when a request names none. A namespace name may
  hold letters, digits, `-`, `_` and `.`.
- Tokens travel as `Authorization: Bearer <token>` over HTTP and as the
  argument of `AUTH` on the RESP listener.

Issue a credential:

```sh
splicecache-server token --id ops --role operator --tenant default --group default \
  --namespaces default --credentials-file secrets/splicecache_auth --out secrets/ops.token
```

```text
credential "ops" (operator) added to secrets/splicecache_auth; token written to secrets/ops.token
A running server picks the new credential up within a few seconds.
```

The token is written once, to a file only its owner can read (or printed once
with `--print`). The server checks the credentials file every three seconds
and reloads it when it changed; `splicecache-cli config reload` does the same
at once. If the new content is malformed, the table in use stays and the
error is logged.

**Withdraw** a credential by deleting its line. It stops working within
seconds, without a restart, and a request that was in progress under it is
refused with 403 `CREDENTIAL_REVOKED` before its answer is released.
**Rotate** by deleting the line and issuing the credential again; `token`
refuses to add an id that is already present.

## Scopes

Everything a caller stores or reads lives in a scope. The scope identifier is
a keyed hash, under the scope secret, of:

- the **tenant** and the **access group** of the credential,
- `auth.policy_epoch`,
- the **namespace** of the request.

Tenant and group are taken from the server's credential record, never from
the request. A caller chooses only the namespace, and only among those the
credential lists (otherwise 403 `NAMESPACE_FORBIDDEN`). The scope identifier
is part of every entry key and of every key in the store, so:

- two tenants, or two access groups of one tenant, never share results,
  candidates, statistics, request records or source revisions, even for
  identical questions in namespaces of the same name;
- a request record or entry of another scope is answered exactly like one
  that does not exist (404 `NOT_FOUND`);
- a scope identifier can be neither guessed nor chosen by a client, because
  the secret is part of it;
- raising `auth.policy_epoch` moves every scope to a fresh, empty generation.

Consequences for operators:

- Every server that shares a store must use the same scope secret, or the
  servers will not find each other's entries.
- Changing the scope secret makes everything stored so far unreachable.
- Source changes made through the API (`source set`) belong to the namespace
  they were made in. Another namespace still sees the catalog's revision.
- With `limits.enforcement: cluster` (the default with a store server), the
  counters of the tenant limits live in the store. Tenant names are not
  written there; each counter is named by a keyed digest of the tenant under
  the scope secret.

With a model engine and `inference.isolate_by_scope: true`, every engine call
carries a salt derived from the scope, the model revision and the prompt
revision, so the engine's reuse of computed prompt prefixes stays inside one
scope. `doctor --strict` tests that boundary on the live engine; that test
has not been run against a real engine yet.

## Secrets are files

No secret is written in the configuration file or passed on a command line.
Each `*_file` key names a file holding one secret:

| Key | Holds |
|---|---|
| `auth.credentials_file` | credential digests |
| `auth.scope_secret_file` | the scope secret |
| `storage.url_file` | the store URL, including its password |
| `inference.api_key_file`, `semantic.api_key_file` | bearer keys of the engine and the embedding service |
| `server.tls_key_file` | the TLS private key |

On Linux and macOS the server refuses a secret file that users outside its
owner and group can read (`... is readable by other users; run: chmod 600 ...`).
Group read access is allowed because container platforms mount secrets that
way. On Windows file modes do not express this; restrict the `secrets` folder
with an access control list, as `init` advises.

`splicecache-server init` generates all secrets with owner-only access and
prints none of them. `storage.url` (the URL inline) is accepted, but a URL
with a password there produces a warning.

The CLI reads its token from `--credentials-file` or from the file named by
`SPLICECACHE_TOKEN_FILE`, never from an argument.

## What is written down

The server keeps four kinds of records. None contains a token or a secret.

| Record | Where | Content |
|---|---|---|
| Process log | standard error, `text` or `json` | start-up summary (version, mode, addresses, store kind, limits), dependency degraded or recovered, rejected credentials file, a stored result that failed sampled verification, shutdown. There is no per-request line. |
| Audit trail | `observability.audit_file`, or the process log | one JSON line per event with time, event and actor (the credential id) |
| Request records | memory, and the store for `observability.trace_ttl_s` | what `explain <request_id>` shows: time, interface, planner, cache counts, work counts, per-node action, reason, label, source revision and entry id, stage timings, and a short hash of the normalized question |
| Slow log | memory | time, duration, status, request id, node counts, slowest stage |

**Question text** is not in any of them by default. With
`observability.log_raw_queries: true` it is added to request records. Metrics
carry only labels from small fixed sets (interface, status, action, reason,
operation), never users, questions, keys or request ids.

Stored results are data, not logs, and necessarily contain content: the
arguments of the operation, the value, passages quoted from documents, and,
for results that can be found by resemblance, the topic text they were asked
with. They live in the store under their scope and expire with their
lifetime. Anyone with direct access to the store server can read them.

Audit events:

| Event | When | Fields besides time and actor |
|---|---|---|
| `auth.failure` | a token was presented and rejected | interface; remote address, except on the RESP listener's event loop (Linux), which records none |
| `invalidation.apply` | an invalidation plan was applied | namespace, source, removed |
| `source.update` | a source row or document was replaced | namespace, source, revision |
| `index.rebuild` | a candidate index was rebuilt | namespace, vectors |
| `config.reload` | a reload was applied | applied, restart_required |
| `config.reload.rejected` | the file on disk was invalid | problems |
| `shutdown` | shutdown was requested through the API | grace_s |

```text
{"actor":"unknown","audit":"auth.failure","interface":"http","remote":"127.0.0.1","ts":"2026-12-16T19:36:42.167597373Z"}
{"actor":"admin","audit":"shutdown","grace_s":5,"ts":"2026-12-16T19:36:42.172430215Z"}
```

HTTP requests without any token are counted
(`splicecache_auth_failures_total`) but not written to the audit trail.

## Network exposure

| Listener | Default | Guidance |
|---|---|---|
| API, 7410 | 127.0.0.1, plain HTTP | Expose it only behind TLS: a proxy in front, or `server.tls_cert_file` and `server.tls_key_file`. Outside demo mode the server warns when it listens beyond loopback without TLS. |
| RESP, 7411 | off; plain when enabled | Without `resp.tls` a token sent with `AUTH` is readable on the wire: loopback or a private network only. Set `resp.tls` before it crosses a network. |
| Diagnostics, 7412 | the API's address, plain HTTP | `/metrics`, `/livez`, `/readyz` are open; `/admin/v1/*` takes a token. Loopback, or a cluster-internal Service; never an Ingress or a load balancer. Set `server.admin_tls` if admin tokens cross a network, and give the listener its own address with `server.admin_bind` if the API must listen more widely. |
| Store server | not SpliceCache's | A password, no public address, and `resps://` when it is on another host. |

The generated Compose file publishes the API and diagnostics ports on
127.0.0.1 only and keeps the store, the engine and the embedding service on
an internal network. The Kubernetes manifests give the diagnostics port a
separate cluster-internal Service.

The RESP listener accepts six commands (`AUTH`, `PING`, `QUIT`, `SPLICE.ASK`,
`SPLICE.STATS`, `SPLICE.EXPLAIN`). Outside demo mode only `AUTH`, `PING` and
`QUIT` work before authentication. Nothing received there is forwarded to the
store server. A client that sends commands without reading the replies is
not read from while about 1 MiB of replies waits for it, and still receives
every reply; idle connections are closed after `resources.idle_timeout_s`;
connections beyond `resources.max_connections` are closed at once.

### TLS

All three listeners can be encrypted with one certificate. Each is switched
on separately, and each is plain until it is.

| Listener | Setting | CLI option |
|---|---|---|
| API | `server.tls_cert_file` and `server.tls_key_file` (TLS 1.2 or later; set both) | `--tls` |
| Diagnostics | `server.admin_tls: true` | `--admin-tls` |
| RESP2 | `resp.tls: true` | `--resp-tls` |

- `admin_tls` and `resp.tls` use the certificate of the API listener and need
  its two keys; without them the server refuses to start
  (`resp.tls: needs server.tls_cert_file and server.tls_key_file`).
- Without `admin_tls`, tokens for `/admin/v1/*` cross the diagnostics
  listener unencrypted; without `resp.tls`, so does the token sent with
  `AUTH`.
- With `resp.tls` the listener is served with one goroutine per connection
  (the startup log shows `resp_io=goroutines+tls`); the event loop is for
  plain sockets. The throughput figures in `bench/results` were measured
  without TLS.
- The CLI verifies certificates against the system's trusted roots.
  `--ca-file FILE` (PEM) trusts a private certificate authority, or a
  self-signed certificate, for all three options:

  ```sh
  splicecache-cli --tls --admin-tls --resp-tls --ca-file tls.crt ping
  splicecache-cli --tls --admin-tls --resp-tls --ca-file tls.crt health
  splicecache-cli --tls --admin-tls --resp-tls --ca-file tls.crt raw PING
  ```

  Each option belongs to one address: `--tls` to API commands (`ping`,
  `info`, `ask`, `plan`, `explain`, `stats`, `slowlog`, `cache`),
  `--admin-tls` to diagnostics commands (`health`, `doctor`, `invalidate`,
  `source`, `index`, `config`, `shutdown`), `--resp-tls` to `raw`.
- Terminating TLS in a proxy in front of the server is the alternative for
  the API, and is what the deployment files assume.
- The connection to the store server uses TLS when its URL starts with
  `resps://`.

## Checklist

The operator's hardening checklist is in [SECURITY.md](../../SECURITY.md).
