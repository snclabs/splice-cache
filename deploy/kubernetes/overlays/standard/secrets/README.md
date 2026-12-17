# Secrets for the standard overlay

The overlay refers to two Secrets by name. Create them in the `splicecache`
namespace before applying the overlay. Nothing in this repository contains
secret material, and nothing in this directory is read by Kustomize: it is a
working directory for the files you create.

Do not commit the files. The repository's `.gitignore` excludes everything in
`deploy/**/secrets/` except the README.

## Files to create

| File | Content | Secret | Key |
|---|---|---|---|
| `credentials` | Credentials file: one line per credential, `id role tenant group namespaces sha256:<hex>`. Holds digests, not tokens. | `splicecache-secrets` | `credentials` |
| `scope-secret` | Random string of at least 32 characters. | `splicecache-secrets` | `scope-secret` |
| `store_auth.conf` | One line, `requirepass <password>`. The bundled store server includes it from its configuration. Use only `A-Z a-z 0-9 . _ ~ -` in the password so that it needs no escaping in the URL. | `splicecache-store` | `store_auth.conf` |
| `store_url` | `resp://:<password>@splicecache-store:6379/0`. SpliceCache reads it. | `splicecache-store` | `store_url` |

Also created by the first command below, but not stored in the cluster:
`admin-token` and `my-app-token`, the plain tokens. Hand them to their users.

## Commands

Run these in this directory. `splicecache-server` is the server binary; it is
also the entrypoint of the container image.

```sh
# 1. Credentials. The plain tokens are written once to the --out files.
splicecache-server token --id ops-admin --role admin --namespaces '*' \
  --credentials-file credentials --out admin-token
splicecache-server token --id my-app --role reader --namespaces default \
  --credentials-file credentials --out my-app-token

# 2. Scope secret.
openssl rand -hex 32 > scope-secret

# 3. Password of the store server, as the two files that use it.
PASSWORD=$(openssl rand -hex 24)
printf 'requirepass %s\n' "$PASSWORD" > store_auth.conf
printf 'resp://:%s@splicecache-store:6379/0' "$PASSWORD" > store_url
unset PASSWORD

# 4. The namespace and the Secrets.
kubectl apply -f ../../../base/namespace.yaml
kubectl --namespace splicecache create secret generic splicecache-secrets \
  --from-file=credentials=credentials \
  --from-file=scope-secret=scope-secret
kubectl --namespace splicecache create secret generic splicecache-store \
  --from-file=store_auth.conf=store_auth.conf \
  --from-file=store_url=store_url
```

## Notes

- Every replica must read the same scope secret. It is an input to the
  identifiers under which entries are stored; changing it makes existing
  entries unreachable until they expire.
- The server re-reads the credentials file within seconds of the mounted file
  changing, so adding or removing a credential needs no restart. The scope
  secret and the store URL are read at start: after changing them run
  `kubectl --namespace splicecache rollout restart deployment/splicecache`.
- With a store server you operate yourself, keep its URL
  (`resp://[:password@]host:port/db`, or `resps://` for TLS) under
  `store_url`, leave out `store_auth.conf`, and remove `store.yaml`, the
  `store-image` entry and the `splicecache-store-config` generator from the
  overlay's `kustomization.yaml`.
- To use `splicecache-cli` commands that need a token inside a pod, add the
  plain admin token to `splicecache-secrets` under a key such as
  `admin-token`, add that key to the projected volume in
  `patch-deployment.yaml` with `path: admin-token`, and set the environment
  variable `SPLICECACHE_TOKEN_FILE=/run/secrets/splicecache/admin-token` on
  the container. `splicecache-cli health` works without a token.
