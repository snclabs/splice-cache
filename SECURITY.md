# Security policy

## Reporting a vulnerability

Report vulnerabilities **privately**, through the repository's private
vulnerability reporting:

1. Open <https://github.com/snclabs/splice-cache/security/advisories/new>
   (the repository's **Security** tab, then **Report a vulnerability**).
2. Describe the problem, the version (`splicecache-server version`), the mode
   and configuration it needs, and the steps to reproduce it.

Do not open a public issue, pull request or discussion for a vulnerability,
and do not include tokens, secret files or private data in a report. If
private reporting is unavailable to you, open a public issue that says only
that you have a security report and asks for a private contact; give no
details there.

The maintainers aim to acknowledge a report within a few working days, keep
the reporter informed, and agree on a disclosure date. A fix is released as a
new patch version and described in the changelog. Reporters are credited
unless they ask not to be. These are intentions of a small project, not a
service-level agreement.

## Supported versions

Only the latest release receives security fixes. Today that is the 0.1.x line.

| Version | Supported |
|---|---|
| latest release (0.1.x) | yes |
| anything older | no |

No release has been published yet; until one is, "latest" means the current
`main` branch.

## In scope

- Reading, listing or detecting another scope's data: results, candidates,
  statistics, request records or entries of another tenant, access group or
  namespace.
- Bypassing authentication, or acting above the role of a credential
  (`reader`, `operator`, `admin`).
- A stored result being reused although a condition that changes its meaning
  differs, or after the source it read was changed or invalidated.
- Secrets or question text reaching logs, metrics, request records or error
  messages when the configuration says they must not.
- Commands sent to the RESP listener reaching the store server.
- Crashes, hangs or unbounded memory or CPU use caused by a request that the
  documented limits should have stopped.
- Problems in the files under `deploy/` that weaken a deployment which follows
  the documentation: container, unit and chart settings.

## Out of scope

- Demo mode accepting unauthenticated requests. That is its documented
  behaviour; do not expose a demo server.
- The diagnostics listener serving `/livez`, `/readyz` and `/metrics` without a
  token, and a listener being unencrypted because its TLS setting
  (`server.tls_cert_file`, `server.admin_tls`, `resp.tls`) was left off.
  Both are documented; keep unencrypted ports on loopback or a private
  network.
- Vulnerabilities of the store server, the model engine, the embedding
  service, the container runtime or the orchestrator themselves. Report those
  to their maintainers. Tell us if SpliceCache makes one of them easier to
  exploit.
- Findings that require a credential with the `admin` role, access to the
  secret files, or the ability to edit the configuration or the catalog.
- Volumetric denial of service from the network.

## Hardening checklist

Operators: this is the short form of
[docs/operations/security.md](docs/operations/security.md).

- [ ] Run standard or full mode. Never put real data into a demo server.
- [ ] Keep the API listener on loopback or a private network, or put a
      TLS-terminating proxy in front of it (or set `server.tls_cert_file` and
      `server.tls_key_file`).
- [ ] Keep the diagnostics port (7412) and the RESP port (7411) off public
      networks. Do not route an Ingress or load balancer to them. Set
      `server.admin_tls` and `resp.tls` if tokens cross a network on them.
- [ ] Give every application its own credential with the lowest role that
      works, usually `reader`, limited to the namespaces it needs. Do not hand
      out `*`.
- [ ] Keep `admin` tokens out of application configuration. Use them from an
      operator's machine or a job, and rotate them when people leave.
- [ ] Keep the secret files readable by the server's account only. The server
      refuses files other users can read; do not work around that.
- [ ] Never commit `secrets/`, `.env` or token files.
- [ ] Use the same scope secret on every server that shares a store, and
      treat it like a key: whoever has it and store access can compute scope
      identifiers.
- [ ] Protect the store server: a password, no public address, TLS
      (`resps://`) when it is on another host.
- [ ] Leave `observability.log_raw_queries` off unless you have decided that
      question text may be kept in request records.
- [ ] Send the audit trail (`observability.audit_file`) somewhere the server's
      account cannot rewrite it.
- [ ] Set resource limits for the process and for every tenant
      ([docs/operations/resource-limits.md](docs/operations/resource-limits.md)).
- [ ] Pin image versions or digests; do not run a floating tag.
- [ ] After restoring a backup, raise `auth.policy_epoch` before serving
      ([docs/operations/backup-restore.md](docs/operations/backup-restore.md)).
- [ ] When a token leaks, remove its line from the credentials file at once
      ([docs/operations/incident-response.md](docs/operations/incident-response.md)).
