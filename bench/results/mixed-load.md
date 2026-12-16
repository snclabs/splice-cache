# Mixed load: what partial reuse saves and costs

- Date: 2026-12-16T15:59Z; host: Linux x86-64, 20 logical CPUs, Intel Core i7-13645HX; SpliceCache 0.1.0 in demo mode (in-process store).
- Tool: `go run ./bench/loadgen -n 2000 -c 8 -repeats 5` over HTTP `/v1/ask`. Each run uses a fresh namespace (empty cache).
- Each question has two conditions. "Overlap" is the chance that a condition comes from a small recurring set; otherwise it has never been seen.
- `bypass` computes every result and stores nothing; `normal` is the product path. The row shown is the median of 5 repetitions by p95; the range in brackets is the spread of p95.

| Overlap | Cache | OK | Failed | Computations run | Results reused | Reuse rate | p50 (ms) | p95 (ms) | Requests/s |
|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|
| 0% | bypass | 2000 | 0 | 4000 | 0 | n/a | 0.293 | 0.742 (0.716–0.896) | 21116 |
| 0% | normal | 2000 | 0 | 4000 | 0 | 0.0% | 0.314 | 0.728 (0.693–0.804) | 20053 |
| 25% | bypass | 2000 | 0 | 3998 | 0 | n/a | 0.287 | 0.657 (0.606–0.723) | 22986 |
| 25% | normal | 2000 | 0 | 2984 | 1014 | 25.4% | 0.316 | 0.764 (0.700–0.880) | 20314 |
| 50% | bypass | 2000 | 0 | 3988 | 0 | n/a | 0.282 | 0.628 (0.595–0.781) | 23433 |
| 50% | normal | 2000 | 0 | 2045 | 1942 | 48.7% | 0.305 | 0.679 (0.629–0.762) | 21503 |
| 75% | bypass | 2000 | 0 | 3975 | 0 | n/a | 0.272 | 0.637 (0.625–0.698) | 23924 |
| 75% | normal | 2000 | 0 | 1038 | 2937 | 73.9% | 0.268 | 0.602 (0.350–0.661) | 24316 |
| 100% | bypass | 2000 | 0 | 3947 | 0 | n/a | 0.247 | 0.610 (0.399–0.663) | 25449 |
| 100% | normal | 2000 | 0 | 38 | 3901 | 99.0% | 0.226 | 0.655 (0.582–0.757) | 25644 |

## Reading the numbers

- Reuse works as intended: at 100% overlap 38 computations ran instead of 3,947, and no request failed in any cell.
- Latency did not improve in a way that can be told apart from run-to-run variation. The demo computation is integer arithmetic that takes well under a microsecond, so there is nothing for reuse to save; the request time here is HTTP handling. At low overlap the normal path is slightly slower at the median (0.314 ms against 0.293 ms with no overlap) because it also stores what it computes.
- These figures therefore say nothing about savings with an expensive computation such as a model call. That measurement needs a model engine and was NOT RUN on this host.
