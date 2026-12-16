# Lookup throughput over the RESP2 listener

- Date: 2026-12-16T15:59Z
- Host: Linux x86-64, 20 logical CPUs, Intel Core i7-13645HX; client and server on the same machine over loopback.
- Server: SpliceCache 0.1.0, demo mode (in-process store), RESP2 listener served by the event loop.
- Tool: `go run ./bench/respbench` (this repository). Each connection sends batches of *Pipeline* requests and reads the replies; latency is per round trip of one batch.
- Request: `SPLICE.ASK` of a question whose results are all stored. Each request re-validates the generation, the source revisions and every entry behind the answer before returning it.

Reply size 522 bytes; 400000 requests per run; median of 5 runs.

| Connections | Pipeline | Requests/s | p50 (ms) | p95 (ms) | p99 (ms) |
|---:|---:|---:|---:|---:|---:|
| 1 | 1 | 92842 | 0.008 | 0.019 | 0.030 |
| 10 | 1 | 414178 | 0.022 | 0.040 | 0.056 |
| 50 | 1 | 957448 | 0.035 | 0.126 | 0.239 |
| 50 | 16 | 5923974 | 0.090 | 0.367 | 0.865 |
| 200 | 1 | 1456202 | 0.104 | 0.260 | 0.772 |
| 200 | 16 | 6106027 | 0.322 | 1.960 | 3.600 |
| 400 | 1 | 1347313 | 0.211 | 0.648 | 1.966 |
| 400 | 16 | 5635047 | 0.749 | 3.746 | 5.716 |

## Reading the numbers

- One connection sending one request at a time is bounded by the round trip itself: about 93,000 requests per second.
- Throughput grows with connections because the listener spreads them over several I/O threads, up to about 1.4 million requests per second without pipelining and about 6 million with batches of 16.
- The load generator ran on the same machine and competes with the server for CPU, so the high-concurrency rows understate what a separate client machine would see and their tail latencies include client scheduling.
- In-process, one verified lookup takes about 0.3 microseconds on one core (`go test ./internal/core -bench LocalLookup`).
- These figures are for a repeated question on Linux with the in-process store. They do not apply to: the first time a question is asked; the HTTP interface (see `mixed-load.md`); a remote store with `read_consistency: strict`, where every request confirms source revisions with the store and so costs a store round trip; platforms other than Linux, where the listener uses one goroutine per connection.
