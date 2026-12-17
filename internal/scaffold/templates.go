// Package scaffold implements `splicecache-server init`, `check` and `token`:
// generating a deployment directory, validating it before anything starts,
// and issuing credentials.
package scaffold

const configHeader = `# SpliceCache configuration (schema version 1).
#
# Precedence: command-line options, then SPLICECACHE_* environment variables
# (nested keys use a double underscore: SPLICECACHE_SERVER__PORT), then this
# file, then built-in defaults. Unknown keys stop the server before it starts.
# Secrets are never written here: each *_file key names a file holding one.
`

const configDemo = configHeader + `version: 1
mode: demo            # built-in rules, fictional prices, memory only; nothing survives a restart

server:
  bind: {{BIND}}
  port: 7410
  admin_port: 7412    # /livez, /readyz, /metrics and /admin/v1/*

resp:
  enabled: false      # RESP2 listener for existing command-line clients
  port: 7411

resources:
  max_memory: auto    # auto follows the container limit; or e.g. 512MiB; 0 removes the cap
  cache_memory: auto  # budget of the in-process store; auto is half of max_memory
  cpu_threads: 0      # 0 uses every CPU the process is allowed
  max_connections: 10000
`

const configProduction = configHeader + `version: 1
mode: {{MODE}}

server:
  bind: {{BIND}}      # {{BIND_NOTE}}
  port: 7410
  admin_port: 7412            # /livez, /readyz, /metrics and /admin/v1/*: keep it off public networks
  max_request_bytes: 262144
  request_timeout_ms: 60000
  graceful_shutdown_s: 30
  startup_wait_s: {{STARTUP_WAIT}}         # how long to wait for dependencies (model loading) before reporting not ready
  # tls_cert_file: {{ETC}}/tls.crt   # terminate TLS here, or in front of the server
  # tls_key_file: {{ETC}}/tls.key

resp:
  enabled: false
  port: 7411

auth:
  required: true
  credentials_file: {{SECRETS}}/splicecache_auth
  scope_secret_file: {{SECRETS}}/splicecache_scope
  policy_epoch: 1             # raise to cut every scope off from what it stored before

storage:
  backend: remote             # an external key-value server speaking RESP2
  url_file: {{SECRETS}}/store_url
  prefix: "sc:v1"
  timeout_ms: 250
  pool_size: 32
  default_ttl_s: 3600
  max_entry_bytes: 1048576
  max_namespace_bytes: 536870912
  lease_ttl_ms: 15000
  read_consistency: strict    # strict confirms source revisions on every request; bounded trusts a recent view
  bounded_staleness_ms: 100   # only used when read_consistency is bounded
  local_tier_bytes: 268435456 # in-process copies of entries already read from the store

planner:
  max_depth: 4
  max_nodes: 32
  max_parallel: 4
  max_replans: 1

semantic:
  enabled: true
  embedder: {{EMBEDDER}}           # builtin is lexical; http calls an embedding service
{{EMBED_LINES}}  top_k: 8
  policy_file: {{ETC}}/semantic-policy.yaml
  require_condition_check: true

inference:
  engine: {{ENGINE}}
{{ENGINE_LINES}}  isolate_by_scope: true
  prompt_revision: p1         # change whenever prompts change, so earlier model results are not reused

catalog:
  file: {{ETC}}/catalog.yaml

limits:
  max_concurrent: 256         # computations running at once on this server
  queue_limit: 1024           # computations allowed to wait; beyond this callers get 429
  tenant_concurrent: 64
  tenant_rate_per_s: 0        # 0 disables per-namespace rate limiting
  tenant_burst: 0
  max_query_bytes: 8192

resources:
  max_memory: auto            # auto follows the container limit; or e.g. 2GiB; 0 removes the cap
  cache_memory: auto
  cpu_threads: 0
  max_connections: 10000
  max_entries_per_namespace: 0
  max_namespaces: 10000
  read_timeout_ms: 30000
  write_timeout_ms: 120000
  idle_timeout_s: 120

observability:
  metrics: true
  log_raw_queries: false      # question text stays out of logs and traces unless this is true
  log_format: json
  trace_ttl_s: 900
  slowlog_ms: 250
`

const semanticPolicy = `# Semantic reuse policy.
#
# A stored result found by resemblance is only a candidate. It is reused when
# its similarity reaches min_similarity AND every answer-changing condition
# (numbers, negation, time range, subject, aspect, direction, and the other
# content words) matches.
#
# Choose min_similarity on a development set for your embedding model, language
# and domain, then freeze it here before measuring on evaluation data. Record
# what it was tuned on so a later change is a decision, not an accident.
#
# synonyms: groups of words your domain treats as the same. Each word is
# rewritten to the first word of its group before comparison, so declared
# equivalents meet; nothing beyond these groups is assumed. A word may appear
# in one group only. Changing the groups starts a fresh candidate index.
version: 1
min_similarity: 0.82
top_k: 8
require_condition_check: true
synonyms: []
# synonyms:
#   - [연결, 접속, connection]
#   - [길어진, 늘어난, 증가한]
tuned_on: "not tuned yet - built-in starting value"
frozen_at: ""
`

const storeConf = `# Settings of the store server that keeps SpliceCache results.
# SpliceCache removes entries itself and treats a refused write as an error it
# reports; the store must never evict behind its back.
appendonly yes
appendfsync everysec
dir {{STORE_DIR}}
maxmemory 768mb
maxmemory-policy noeviction
# The password lives in a separate owner-only file.
include {{STORE_AUTH}}
`

const envExample = `# Copy to .env and adjust. Docker Compose reads .env from this directory.

# SpliceCache image. Pin an exact version; never run "latest" in production.
SPLICECACHE_IMAGE=ghcr.io/snclabs/splice-cache:{{VERSION}}

# User the containers run as. It must be able to read ./secrets and write ./data.
SPLICECACHE_UID={{UID}}
SPLICECACHE_GID={{GID}}

# Addresses published on the host. Loopback by default: put a TLS-terminating
# proxy in front before exposing the API to other machines.
SPLICECACHE_PUBLISH=127.0.0.1
SPLICECACHE_PORT=7410
SPLICECACHE_ADMIN_PORT=7412

# Resource limits per container.
SPLICECACHE_CPUS=2
SPLICECACHE_MEMORY=1g
STORE_CPUS=1
STORE_MEMORY=1g

# Image of the store server: a key-value server that speaks RESP2 and supports
# server-side scripts, sorted sets and an append-only file. Set an exact
# version or digest you have verified; there is deliberately no default. The
# image must accept the path of its configuration file as its only argument.
# Its memory ceiling ("maxmemory") is set in store.conf; keep it below
# STORE_MEMORY to leave room for rewriting the append-only file.
STORE_IMAGE=

# --- full profile only -------------------------------------------------------
# Model engine image: set an exact tag or digest that you have verified with
# your GPU driver. There is deliberately no default.
VLLM_IMAGE=
# Host directory holding the model folders "instruct" and "embed".
MODEL_DIR=./models
ENGINE_EXTRA_ARGS=
EMBED_EXTRA_ARGS=
`

const composeYAML = `# SpliceCache with its dependencies.
#
#   docker compose --profile demo up -d --wait        # try it; memory only
#   docker compose --profile standard up -d --wait    # + persistent store
#   docker compose --profile full up -d --wait        # + local model engine and embeddings (GPU)
#
# Only the API and diagnostics ports are published, on loopback. The store, the
# model engine and the embedding service stay on the internal network.
name: splicecache

x-app: &app
  image: ${SPLICECACHE_IMAGE:-ghcr.io/snclabs/splice-cache:{{VERSION}}}
  user: "${SPLICECACHE_UID:-10001}:${SPLICECACHE_GID:-10001}"
  read_only: true
  restart: unless-stopped
  security_opt: ["no-new-privileges:true"]
  cap_drop: [ALL]
  tmpfs: ["/tmp"]
  stop_grace_period: 45s
  environment:
    SPLICECACHE_SERVER__RUNTIME_DIR: /tmp/splicecache
  healthcheck:
    test: ["CMD", "splicecache-cli", "health"]
    interval: 5s
    timeout: 3s
    retries: 5
    start_period: ${SPLICECACHE_START_PERIOD:-30s}
  deploy:
    resources:
      limits:
        cpus: "${SPLICECACHE_CPUS:-2}"
        memory: ${SPLICECACHE_MEMORY:-1g}

services:
  splicecache-demo:
    <<: *app
    profiles: [demo]
    command: ["--mode", "demo", "--bind", "0.0.0.0"]
    ports:
      - "${SPLICECACHE_PUBLISH:-127.0.0.1}:${SPLICECACHE_PORT:-7410}:7410"
      - "${SPLICECACHE_PUBLISH:-127.0.0.1}:${SPLICECACHE_ADMIN_PORT:-7412}:7412"

  splicecache:
    <<: *app
    profiles: [standard, full]
    command: ["--config", "/etc/splicecache/splicecache.yaml"]
    environment:
      SPLICECACHE_SERVER__RUNTIME_DIR: /tmp/splicecache
      SPLICECACHE_TOKEN_FILE: /run/secrets/admin_token
    ports:
      - "${SPLICECACHE_PUBLISH:-127.0.0.1}:${SPLICECACHE_PORT:-7410}:7410"
      - "${SPLICECACHE_PUBLISH:-127.0.0.1}:${SPLICECACHE_ADMIN_PORT:-7412}:7412"
    volumes:
      - ./splicecache.yaml:/etc/splicecache/splicecache.yaml:ro
      - ./catalog.yaml:/etc/splicecache/catalog.yaml:ro
      - ./semantic-policy.yaml:/etc/splicecache/semantic-policy.yaml:ro
    secrets: [splicecache_auth, splicecache_scope, store_url, admin_token]
    networks: [backend]
    depends_on:
      store:
        condition: service_started

  # The store server. The application waits for it at startup and reports
  # "not ready" until it answers, so no health check is needed here.
  store:
    image: ${STORE_IMAGE:-set-STORE_IMAGE-in-.env}
    profiles: [standard, full]
    user: "${SPLICECACHE_UID:-10001}:${SPLICECACHE_GID:-10001}"
    restart: unless-stopped
    security_opt: ["no-new-privileges:true"]
    cap_drop: [ALL]
    command: ["/etc/store/store.conf"]
    volumes:
      - ./store.conf:/etc/store/store.conf:ro
      - ./data/store:/data
    secrets: [store_auth]
    networks: [backend]
    deploy:
      resources:
        limits:
          cpus: "${STORE_CPUS:-1}"
          memory: ${STORE_MEMORY:-1g}

  # Local model engine. Prefix reuse and per-request reused-token reporting
  # must both be on; "splicecache-cli doctor --strict" verifies them against
  # the running engine instead of trusting these flags.
  engine:
    image: ${VLLM_IMAGE:-set-VLLM_IMAGE-in-.env}
    profiles: [full]
    restart: unless-stopped
    command: >-
      --model /models/instruct --served-model-name splicecache-instruct
      --host 0.0.0.0 --port 8000
      --enable-prefix-caching --enable-prompt-tokens-details ${ENGINE_EXTRA_ARGS:-}
    volumes:
      - ${MODEL_DIR:-./models}:/models:ro
    networks: [backend]
    healthcheck:
      test: ["CMD", "python3", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8000/health')"]
      interval: 10s
      timeout: 5s
      retries: 60
      start_period: 120s
    deploy:
      resources:
        reservations:
          devices:
            - driver: nvidia
              count: all
              capabilities: [gpu]

  embed:
    image: ${VLLM_IMAGE:-set-VLLM_IMAGE-in-.env}
    profiles: [full]
    restart: unless-stopped
    command: >-
      --model /models/embed --served-model-name splicecache-embed
      --host 0.0.0.0 --port 8080 ${EMBED_EXTRA_ARGS:-}
    volumes:
      - ${MODEL_DIR:-./models}:/models:ro
    networks: [backend]
    healthcheck:
      test: ["CMD", "python3", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/health')"]
      interval: 10s
      timeout: 5s
      retries: 60
      start_period: 120s
    deploy:
      resources:
        reservations:
          devices:
            - driver: nvidia
              count: all
              capabilities: [gpu]

networks:
  backend:
    internal: false

secrets:
  splicecache_auth:
    file: ./secrets/splicecache_auth
  splicecache_scope:
    file: ./secrets/splicecache_scope
  store_url:
    file: ./secrets/store_url
  store_auth:
    file: ./secrets/store_auth.conf
  admin_token:
    file: ./secrets/admin_token
`

const nextSteps = `SpliceCache deployment directory ({{PROFILE}} profile, {{LAYOUT}} layout)
========================================================================

Files
  splicecache.yaml        server configuration
  catalog.yaml            services, regions, prices and documents (starts as the demo catalog)
  semantic-policy.yaml    similarity threshold and its provenance
  compose.yaml, .env      containers, images and resource limits
  store.conf              persistence settings of the store server
  secrets/                generated secrets, readable by their owner only - never commit them
  data/store/             the store server's append-only file

Credentials
  secrets/admin_token     admin token for splicecache-cli (use: --credentials-file secrets/admin_token)
  secrets/reader_token    read-only token for applications
  secrets/splicecache_auth holds only digests of those tokens.
  Add more with:
    splicecache-server token --id NAME --role reader --tenant TENANT --group GROUP \
      --namespaces NS --credentials-file secrets/splicecache_auth --out secrets/NAME.token

Before starting
  1. Review .env: image versions, published address, resource limits.
  2. Replace catalog.yaml with your own data, or keep the demo catalog to try things out.
{{FULL_STEPS}}  3. splicecache-server check --config ./splicecache.yaml --profile {{CHECK_PROFILE}}

Start
{{START}}

Verify
{{VERIFY}}

Stop and restart (stored results survive)
{{RESTART}}
`
