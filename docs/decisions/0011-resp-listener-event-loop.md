# 0011 - RESP2 listener: I/O threads with an event loop on Linux, hand-off for anything that may wait

Status: accepted, in force for 0.1.0 on Linux. Other platforms use one
goroutine per connection.

## Context

The RESP2 listener serves command-line and scripted clients. Its dominant
request is a repeated question whose results are all stored: after
[0010](0010-assembled-answer-reuse-and-fast-path.md) answering it takes a few
memory reads and one write of prepared bytes - well under a microsecond of
work inside the process (`BenchmarkLocalLookup`). At that point the cost of a
request is almost entirely how the bytes get from the socket to that code and
back.

Requirements:

1. A lookup that memory can answer should cost one wake-up, one read and one
   write, with no hand-over between threads.
2. A command that has to wait - a computation, a model call, a round trip to
   the remote store - must not delay other connections.
3. Replies on one connection stay in the order of its commands, including
   pipelined ones.
4. Throughput should grow with the number of connections up to the number of
   CPUs made available.
5. The listener must accept only its own six commands and nothing else.

## Options considered

**A. One goroutine per connection with blocking reads.** The straightforward
form, and the one used on platforms other than Linux. Each request wakes the
connection's goroutine through the runtime's network poller and scheduler,
and each reply updates shared counters. Correct, and it satisfies
requirements 2, 3 and 5. Not chosen as the only form on Linux because it puts
scheduler work around a request whose own work is smaller than that, and
because per-request updates of shared counters from many goroutines contend.
No before-and-after measurement of this path is recorded in `bench/results/`;
this is design reasoning, not a measured saving.

**B. A single event loop on one thread.** Satisfies requirement 1. Not
chosen: it cannot use more than one CPU (requirement 4), and anything slow
executed on the loop would stall every connection (requirement 2).

**C. A third-party event library.** Excluded by
[0001](0001-go-standard-library-only.md).

**D. Several I/O threads, each with its own event loop; lookups answered on
the thread; everything that may wait handed to a goroutine.** Chosen.

## Decision

Implemented in `internal/api/evloop_linux.go`; selected by
`resp.event_loop: auto` (default) on Linux. `resp.event_loop: off` selects
option A. So does `resp.tls: true`: the I/O threads read and write plain
sockets, so a listener served over TLS (with the server certificate) uses
one goroutine per connection on every platform.

- **I/O threads.** `resp.io_threads` threads, or half the usable CPUs (at
  least 1, at most 16). Each is locked to an OS thread and owns one epoll
  instance, a wake-up pipe, its connections, a read buffer, and one
  `core.Local` (per-thread plan memo, request-id block, statistics batch).
- **One readiness wait, one read, one write.** When a connection is readable
  the thread reads once, parses every complete command in the buffer, appends
  the replies to the connection's output and writes once. `PING`, `AUTH`,
  `QUIT`, errors, and a plain `SPLICE.ASK "question"` that the fast path can
  answer never leave the thread.
- **Hand-off.** Any other `SPLICE.*` command - one with options, one the fast
  path declined, `SPLICE.STATS`, `SPLICE.EXPLAIN` - is copied and run on a
  goroutine through the same code as the goroutine listener. The connection
  is parked: the thread stops reading it until the reply comes back through a
  queue and the wake-up pipe. Commands that arrived behind the slow one are
  processed afterwards, in order. Other connections of the thread continue.
- **Connection distribution.** An accept goroutine assigns each new
  connection to the active thread with the fewest connections, and brings a
  further thread into use only when that one already holds 12. A handful of
  connections is thus served by one thread that stays busy and does not go
  back to sleep between requests; many connections are spread over all
  threads.
- **Statistics batched per pass.** Counters for requests answered on the
  thread are gathered in the thread's `Local` and applied to the shared
  counters once per pass over the ready connections, not once per request.
- **Back-pressure.** If a reply cannot be written at once the thread waits
  for writability on that connection only. A client that keeps sending
  commands without reading the replies is bounded: once 1 MiB of output is
  waiting for it (`maxPendingOut`), the thread stops processing its commands,
  and when the socket will not take more output while that much is waiting,
  or while complete commands it already sent are still unprocessed, the
  thread stops reading from it. When the output has drained, the commands
  that were left over are processed, in order, and reading resumes; no reply
  is dropped. An incomplete command larger than `server.max_request_bytes`
  plus 64 KiB closes the connection with an error; complete commands that
  are merely waiting their turn are not subject to that size check.
- **Lifecycle.** Idle connections are closed after
  `resources.idle_timeout_s`, checked once a second. Connections beyond
  `resources.max_connections` are closed on accept. On shutdown idle
  connections close at once and commands in progress get the grace period.
- **Only six commands.** `AUTH`, `PING`, `QUIT`, `SPLICE.ASK`,
  `SPLICE.STATS`, `SPLICE.EXPLAIN`. Everything else is answered with an error
  naming the accepted commands. Nothing is forwarded to the result store, so
  the listener cannot be used to reach it.

If the event loop cannot be started the server logs a warning and serves the
listener with goroutines.

## Consequences

Measured for this design (`../../bench/results/lookup-throughput.md`:
`bench/respbench`, a repeated question whose results are all stored, demo
mode with the in-process store, client and server on the same 20-CPU machine
over loopback, 522-byte reply, median of 5 runs):

| Connections | Pipeline | Requests/s | p50 (ms) | p99 (ms) |
|---:|---:|---:|---:|---:|
| 1 | 1 | 92,842 | 0.008 | 0.030 |
| 10 | 1 | 414,178 | 0.022 | 0.056 |
| 50 | 1 | 957,448 | 0.035 | 0.239 |
| 200 | 1 | 1,456,202 | 0.104 | 0.772 |
| 50 | 16 | 5,923,974 | 0.090 | 0.865 |
| 200 | 16 | 6,106,027 | 0.322 | 3.600 |

Caveats stated with those results: the load generator shared the machine with
the server, so the high-concurrency rows are limited by the client as well
and their tail latencies include client scheduling. The figures apply to a
repeated question on Linux with the in-process store. They do not apply to
the first time a question is asked, to the HTTP interface, to a remote store
with `read_consistency: strict` (every request then costs a store round
trip), or to platforms other than Linux.

Costs:

- **A second serving path to maintain.** Command handling for `PING`, `AUTH`
  and `QUIT` exists twice (event loop and goroutine listener) and must stay
  identical; `SPLICE.*` handling is shared.
- **Linux only.** The loop uses epoll through `syscall`. Elsewhere option A
  serves the listener; its throughput was not measured.
- **Threads are dedicated.** I/O threads are locked OS threads in addition to
  the Go scheduler's own.
- **A parked connection is not read.** While a handed-off command runs, the
  thread does not watch that connection for input, so further pipelined
  commands wait and a client that half-closes is noticed only when the reply
  is written or the socket reports an error.
- **Low-level code.** File descriptors, partial writes and wake-ups are
  handled by hand; mistakes here are the kind that tests exercise poorly.
- Request ids are taken in blocks per thread and are therefore not ordered
  ([0010](0010-assembled-answer-reuse-and-fast-path.md)).
- **TLS and the event loop exclude each other.** With `resp.tls` the listener
  is served by goroutines; the throughput figures above were measured without
  TLS and do not apply to it. Its throughput was not measured.
- A client that never reads can hold up to about 1 MiB of replies plus its
  unprocessed input in server memory per connection, until it reads, is
  closed for being idle, or disconnects.

## How it is tested

- `internal/api/api_test.go`, `TestT02SameAnswerOnEveryInterface`: the same
  question over HTTP and RESP2 gives the same answer under the same
  permission policy; commands outside the six are refused; an
  unauthenticated connection is limited to `AUTH`, `PING`, `QUIT`; another
  tenant shares nothing; a request made over HTTP is explained over RESP2.
  On Linux this test runs against the event loop.
- `internal/resp/resp_test.go`: `TestParseCommandWaitsForACompleteCommand`,
  `TestInlineCommands`, `TestLimitsAndMalformedInput` (the parser the loop
  uses on its read buffer).
- `internal/core/local_test.go`, `TestLocalFastPathMatchesFullPath`: what the
  thread answers in place equals what the full path answers.
- `internal/api/evloop_linux_test.go`, `TestRESPBackPressure`: a client that
  sends without reading is not read from once a bounded amount of output is
  waiting, and still gets every reply.
- `internal/api/api_test.go`: `TestRESPIdleTimeoutAndConnectionLimit` (an
  idle connection is closed after `resources.idle_timeout_s`; connections
  beyond `resources.max_connections` are not served; a slot freed by an idle
  close is reusable), `TestRESPOverTLS` (the listener over TLS, with the
  CLI's own trust settings).
- `bench/respbench` exercises the listener of a running server under load;
  its results are the table above.
