# Docker Compose

The Compose file, the configuration and the secrets are generated together by
the server binary, so they always match the version you run:

```bash
splicecache-server init --profile standard --dir ./deploy     # or: demo, full
cd deploy
# set STORE_IMAGE in the generated environment file (see below), then:
splicecache-server check --config ./splicecache.yaml --profile compose
docker compose --profile standard up -d --wait
docker compose exec -T splicecache splicecache-cli doctor --strict
```

`init` never overwrites a file that already exists, and never prints a secret.
What it writes:

| File | Purpose |
|---|---|
| `compose.yaml` | Services for the three profiles: `demo` (server only, memory), `standard` (server + store server), `full` (+ model engine and embedding service, GPU) |
| environment file and `.env.example` | Image versions, published address and ports, CPU and memory limits per container |
| `splicecache.yaml` | Server configuration for the chosen profile |
| `catalog.yaml` | Services, regions, prices and documents; starts as the demonstration catalog |
| `semantic-policy.yaml` | Similarity threshold and the record of what it was tuned on |
| `store.conf` | Persistence settings of the store server (append-only file, no eviction, memory ceiling) |
| `secrets/` | Generated tokens, scope secret and the store password, readable by their owner only |
| `data/store/` | Data directory of the store server |
| `NEXT-STEPS.txt` | The exact commands for this directory |

## The store server image

The store server is an external key-value server that speaks RESP2 and
supports server-side scripts, sorted sets and an append-only file. SpliceCache
does not ship or choose one: set `STORE_IMAGE` in the generated environment
file to an exact version or digest of an image you have verified. The image
must accept the path of its configuration file as its only argument.
`check --profile compose` fails with `image of store` until it is set.

## Notes

- Only the API (7410) and diagnostics (7412) ports are published, on
  `127.0.0.1` by default. The store server, the model engine and the embedding
  service are reachable only inside the Compose network.
- Containers run as the user who ran `init` (`SPLICECACHE_UID` / `GID`), so
  they can read `secrets/` and write `data/`.
- `check --profile compose` runs before anything is started: it validates the
  configuration, secret files and their permissions, mounted paths, image
  pinning and host ports. It does not need the containers or their names to
  exist. Connectivity and model behaviour are checked afterwards by `doctor`.
- The application waits for the store server at startup and reports "not
  ready" until it answers, for up to `server.startup_wait_s`.
- A remote model engine instead of a local one: generate the `full` profile,
  point `inference.base_url` and `semantic.embeddings_url` at the remote
  services, and start the `standard` Compose profile.
- No GPU on the host: use the `standard` profile, or the remote-engine setup
  above.

The image is built from the `Dockerfile` at the repository root:

```bash
docker build -t ghcr.io/snclabs/splice-cache:$(cat VERSION) \
  --build-arg VERSION=$(cat VERSION) --build-arg COMMIT=$(git rev-parse --short HEAD) .
```

Status: the generated files are covered by tests (`internal/scaffold`), and
`check` was run against them. `docker compose up` itself has not been
executed on the authoring host, which has no Docker; the CI compose job is
where it runs first.
