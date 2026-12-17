# SpliceCache interfaces

SpliceCache 0.1.0 has three listeners. All of them end in the same executor
(`core.Service.Ask`), so a question gets the same answer, the same permission
decision and the same counters whichever way it arrives.

| Listener | Default | Described in |
|---|---|---|
| HTTP API | `127.0.0.1:7410` | [`openapi.yaml`](openapi.yaml), tag "API (port 7410)" |
| HTTP diagnostics | `127.0.0.1:7412` | [`openapi.yaml`](openapi.yaml), tag "Diagnostics (port 7412)" |
| RESP2 (off by default) | port 7411 when enabled | this file |

`splicecache-cli` is a client of all three: its commands use the two HTTP
listeners, and `splicecache-cli raw` sends one command to the RESP2 listener.

## Reading `openapi.yaml`

- It is OpenAPI 3.1. One file covers both HTTP listeners: every path names its
  listener in a path-level `servers` entry and in its tag.
- The introduction (`info.description`) holds what applies to every route:
  authentication and roles, namespaces, and the table of every error code with
  its HTTP status and whether it is retryable.
- Each operation carries `x-required-role` (`reader`, `operator` or `admin`),
  the lowest role it accepts. `/livez`, `/readyz` and `/metrics` take no
  credential.
- Schema property names are the JSON tags of the Go structs
  (`core.AskRequest`, `core.Response`, `core.CacheInfo`, `core.Work`,
  `core.ModelCache`, `core.NodeReport`, `core.Rejection`, `core.Error`,
  `core.Trace`, `core.EntryInfo`, `core.InvalidationPlan`, `core.Check`,
  `ops.Summary`, `ops.SlowEntry`, `graph.Plan`, `graph.Node`, `graph.Value`).
  `/v1/info`, `/v1/stats` and the small admin replies are built as maps in
  `internal/core/admin.go` and `internal/api/http.go`; their schemas were
  written from that code.
- The examples are real responses captured from a 0.1.0 server in demo mode
  (built-in catalog with the fictional services Alpha, Beta and Gamma,
  in-process store). Request ids, entry ids and timings change from run to
  run. The three example questions build on each other: A stores two results,
  B reuses one of them, C reuses one from A and one from B. Two examples of
  reuse by similarity were captured on a demo server started with
  `semantic.min_similarity` set to 0.55 and say so.

### How the file was checked

The following was run against the file when it was written (PyYAML 6.0.3 and
jsonschema 4.19.2, with a small script that is not part of the repository):

1. It parses as YAML.
2. Every `$ref` resolves (132 references).
3. Every path parameter is declared and every operation has an id, a tag and
   responses.
4. Every example validates against the schema it is attached to, and
   eighteen further captured responses validate against their schemas.
5. The property names of 27 schemas equal the JSON tags of the corresponding
   Go structs.
6. The error-code enum equals the set of codes found in the code by searching
   for `errf(`, `newError(` and `Code:`, and each code's status and retryable
   flag in the table equal the ones in the code.

It was not run through an OpenAPI-specific linter or a client generator.

## RESP2 listener

A RESP2 listener for command-line and scripted clients. It is a second front
end for the same executor as HTTP. It is not a key-value server and it is not
a proxy: nothing received on it is forwarded to the result store. It parses
six commands itself and answers every other command with an error
(`internal/api/respsrv.go`, `internal/api/evloop_linux.go`; test
`TestT02SameAnswerOnEveryInterface`).

### Enabling it

| Setting | Meaning |
|---|---|
| `resp.enabled: true` or `--resp-port N` | turn the listener on |
| `resp.port` | port (default 7411) |
| `resp.bind` | address; defaults to `server.bind` |
| `resp.event_loop` | `auto` (default): I/O threads on Linux, one goroutine per connection elsewhere; `off`: goroutines everywhere |
| `resp.io_threads` | number of I/O threads; 0 (default) means half the usable CPUs, at least 1, at most 16 |
| `resp.tls` | `true` serves the listener over TLS with the server certificate (`server.tls_cert_file`, `server.tls_key_file`); default `false` |

With `resp.tls` the listener is served with one goroutine per connection on
every platform; the I/O threads handle plain sockets only.

Limits that apply: a command may have at most 64 arguments and
`server.max_request_bytes` bytes of arguments; a connection idle for more
than `resources.idle_timeout_s` is closed; `resources.max_connections` bounds
open connections (with I/O threads a connection beyond the limit is closed at
once, with goroutines it waits to be accepted). With I/O threads, a client
that sends commands without reading the replies is not read from any further
once 1 MiB of replies is waiting for it; reading resumes when it has caught
up, and no reply is dropped.

### The project's client

```sh
splicecache-cli raw COMMAND [arguments]
```

sends one command and prints the reply. The address comes from `--resp-addr`,
then `SPLICECACHE_RESP_ADDR`, then `127.0.0.1:7411`. `--resp-tls` connects
over TLS (for a listener started with `resp.tls`), and `--ca-file` names the
certificates to trust. When the CLI has a token it sends `AUTH` first. A bulk or simple reply is printed to standard output;
an error reply is printed to standard error and sets the exit status: 3 for
`NOAUTH`, `WRONGPASS` and `FORBIDDEN` errors, 2 for an unknown command or a
usage error, 6 for any other error reply.

### Authentication

Outside demo mode a connection starts unauthenticated. Until `AUTH` succeeds
only `AUTH`, `PING` and `QUIT` are answered; `SPLICE.*` commands get
`-NOAUTH Authentication required.`. The token is the same bearer token HTTP
uses, with the same role, tenant, access group and namespaces.

In demo mode with `auth.required: false` a connection starts as the same
anonymous reader HTTP uses, and `AUTH` raises it to the credential given.

### Commands

Command names and option names are not case-sensitive. Both the array form
(`*3\r\n$4\r\n...`) and the inline form (one space-separated line, with
`"..."` or `'...'` around arguments that contain spaces) are accepted.
Commands may be pipelined; replies come back in order.

| Command | Reply |
|---|---|
| `AUTH token` or `AUTH user token` | `+OK`, or `-WRONGPASS invalid credential`. With two arguments the last one is the token; the first is ignored. |
| `PING` | `+PONG` |
| `PING message` | the message, as a bulk string |
| `QUIT` | `+OK`, then the connection is closed |
| `SPLICE.ASK "question" [NAMESPACE ns] [CACHE mode] [CONVERSATION id] [FORMAT fmt] [EXPLAIN]` | bulk string holding the JSON `Response` object of `POST /v1/ask` |
| `SPLICE.STATS [NAMESPACE ns] [WINDOW 5m]` | bulk string holding the JSON object of `GET /v1/stats` |
| `SPLICE.EXPLAIN request_id [NAMESPACE ns]` | bulk string holding the JSON `Trace` object of `GET /v1/requests/{id}/explain` |

`SPLICE.ASK` options map onto the HTTP request fields:

| Option | HTTP field | Values |
|---|---|---|
| `NAMESPACE ns` | `namespace` | a namespace granted to the credential |
| `CACHE mode` | `cache` | `normal`, `bypass`, `refresh`, `only` (`bypass` and `refresh` need the operator role) |
| `CONVERSATION id` | `conversation_id` | conversation to continue |
| `FORMAT fmt` | `response_format` | `text`, `table`, `json` |
| `EXPLAIN` | `explain: true` | flag, no value |

`context_ref`, `deadline_ms`, `ttl_s` and `stream` have no RESP form. The
question must be the first argument and a single argument; options follow it.
A request id returned by either interface can be explained through the other.

Example, captured from a demo server with `splicecache-cli raw` (the `work`
object is shortened here):

```text
$ splicecache-cli raw PING
PONG
$ splicecache-cli raw SPLICE.ASK "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?"
{"request_id":"req_9866ab7c14","trace_id":"req_9866ab7c14","answer":"합계는 50,000원입니다.","data":{"currency":"KRW","items":[{"amount":20000,"label":"Beta"},{"amount":30000,"label":"Gamma"}],"total":50000},"cache":{"status":"full","mode":"normal","eligible":2,"reused":2,"computed":0,"joined":0,"response_reused":true},"work":{...},"model_cache":{"status":"unsupported","cached_tokens":null},"elapsed_ms":0.006}
$ splicecache-cli raw SPLICE.ASK "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?" NAMESPACE demo CACHE only FORMAT json
{"request_id":"req_9866ab7c116","trace_id":"req_9866ab7c116","answer":"","data":{"amount":10000,"currency":"KRW","label":"Alpha"},"cache":{"status":"full","mode":"only","eligible":1,"reused":1,"computed":0,"joined":0},"work":{...},"model_cache":{"status":"unsupported","cached_tokens":null},"elapsed_ms":0.085}
$ splicecache-cli raw GET foo
splicecache-cli: ERR unknown command 'GET'. This listener accepts only AUTH, PING, QUIT, SPLICE.ASK, SPLICE.STATS, SPLICE.EXPLAIN.
```

On the wire the same replies are `+PONG`, a bulk string, and
`-ERR unknown command ...`.

### Errors

All errors are RESP error replies (`-...`). There is no JSON error object on
this interface.

| Reply | When |
|---|---|
| `-ERR <CODE> <message>` | the executor refused the command; `<CODE>` is one of the error codes listed in `openapi.yaml` (for example `NAMESPACE_FORBIDDEN`, `CACHE_INCOMPLETE`, `STORE_UNAVAILABLE`) |
| `-ERR NEEDS_CLARIFICATION <message> <question>` | the clarifying question is appended to the message; `hint` and `missing_fields` are not transmitted |
| `-ERR SHUTTING_DOWN the server is shutting down` | the server is draining |
| `-NOAUTH Authentication required.` | a `SPLICE.*` command before a successful `AUTH` |
| `-WRONGPASS invalid credential` | `AUTH` with an unknown token |
| `-ERR wrong number of arguments for 'AUTH'` | `AUTH` with no argument or more than two |
| `-ERR usage: ...` | wrong number of positional arguments for a `SPLICE.*` command |
| `-ERR <OPTION> needs a value` | an option keyword at the end of the command |
| `-ERR <command> does not take <OPTION>` | an option that belongs to another command, for example `WINDOW` on `SPLICE.ASK` or `CACHE` on `SPLICE.STATS` |
| `-ERR WINDOW must be a duration such as 30s or 5m` | bad `WINDOW` |
| `-ERR unknown command '<name>'. This listener accepts only AUTH, PING, QUIT, SPLICE.ASK, SPLICE.STATS, SPLICE.EXPLAIN.` | anything else, including every key-value command |
| `-ERR resp: protocol error`, `-ERR resp: frame exceeds limit` | malformed or oversized input; the connection is closed after the reply |

Carriage returns and line feeds inside a message are replaced by spaces.
Whether an error is retryable is not transmitted; use the code and the table
in `openapi.yaml`.

Example:

```text
$ splicecache-cli raw SPLICE.ASK "서울에서 Alpha와 Beta를 합쳐서 100시간 쓰면 합계는?"
splicecache-cli: ERR NEEDS_CLARIFICATION the question is missing a condition the answer depends on "100시간"이 대상 전체를 합친 값으로 읽힙니다. 대상별로 얼마씩인지 알려주세요.
$ splicecache-cli raw SPLICE.EXPLAIN req_nope
splicecache-cli: ERR NOT_FOUND no such request in this namespace (records are kept for a short time)
```

### Behaviour worth knowing

- **Request ids are not issued in arrival order.** On Linux each I/O thread
  takes request ids in blocks of 256, so an id answered directly on an I/O
  thread and an id issued by the general path differ by more than one (in the
  captured session the request after `req_9866ab7c14` was
  `req_9866ab7c114`). Ids are unique; do not sort by them.
- **Option keywords are recognised only after the question.** In `SPLICE.ASK`
  the first argument is always the question, even if it reads `NAMESPACE`.
  In `SPLICE.EXPLAIN` the word `EXPLAIN` as an argument is taken as a request
  id.
- **Options are strict per command.** `SPLICE.ASK` takes `NAMESPACE`, `CACHE`,
  `CONVERSATION`, `FORMAT` and `EXPLAIN`; `SPLICE.STATS` takes `NAMESPACE` and
  `WINDOW`; `SPLICE.EXPLAIN` takes `NAMESPACE`. An option of another command
  is refused with `-ERR <command> does not take <OPTION>`.
- **A plain `SPLICE.ASK "question"` (two arguments, no options) is the fastest
  form on Linux.** It can be answered directly on the I/O thread when an
  identical question was already answered and everything behind that answer is
  still valid; see
  [the per-thread fast path](../docs/architecture.md#10-the-per-thread-fast-path).
  It uses the credential's default namespace. Any option sends the command
  through the general path.
- With goroutine serving (non-Linux, or `resp.event_loop: off`) the commands,
  replies and errors are the same; only the I/O model differs.
