# Examples

Small, self-contained clients for a running SpliceCache server. Each one was
run against a demo server while it was written.

Start a demo server first. It needs no configuration and no credential:

```sh
splicecache-server --mode demo --resp-port 7411
```

(`--resp-port` is only needed for the RESP example.)

| Directory | What it shows | Run |
|---|---|---|
| [curl/](curl/demo.sh) | the HTTP API with curl: ping, plan, ask with `explain`, the stored record of a request, statistics, a clarifying question (422), and streaming with `curl -N` | `sh examples/curl/demo.sh` |
| [python/](python/ask.py) | standard library only (`urllib`): ask, explain, and a reader for the event stream | `python3 examples/python/ask.py --explain` |
| [java/](java/Ask.java) | one file, `java.net.http.HttpClient`, Java 17 or later, no build tool | `java examples/java/Ask.java` |
| [resp/](resp/commands.sh) | the RESP2 listener through `splicecache-cli raw`: `PING`, `SPLICE.ASK`, `SPLICE.EXPLAIN`, `SPLICE.STATS`, and a command it refuses | `sh examples/resp/commands.sh` |
| [catalog/](catalog/catalog.example.yaml) | a commented catalog of your own: regions, services, prices, documents | see below |

Without arguments the Python and Java examples ask the three demonstration
questions in order. The third question was never asked before, yet it is
answered entirely from results the first two stored:

```text
Q: 서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?
Alpha 10,000원, Beta 20,000원이며 합계는 30,000원입니다.
  request req_4e3913b11: cache miss, reused 0, computed 2 of 2 cacheable results, 0.212 ms
Q: 서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?
Gamma가 Alpha보다 20,000원 더 비쌉니다.
  request req_4e3913b12: cache partial, reused 1, computed 1 of 2 cacheable results, 0.081 ms
Q: 서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?
합계는 50,000원입니다.
  request req_4e3913b13: cache full, reused 2, computed 0 of 2 cacheable results, 0.046 ms
```

What you see depends on what the server has already stored: run an example
twice and the second run reuses everything.

## Options

| Example | Address | Token |
|---|---|---|
| curl | `SPLICECACHE_ADDR` (default `127.0.0.1:7410`) | `SPLICECACHE_TOKEN_FILE` |
| Python | `--addr HOST:PORT` | `--token-file FILE` |
| Java | `--addr HOST:PORT` | `--token-file FILE` |
| RESP | `SPLICECACHE_RESP_ADDR` (default `127.0.0.1:7411`) | `SPLICECACHE_TOKEN_FILE` |

A demo server answers without a token. A server in standard or full mode
requires one; a reader token is enough for everything the examples do:

```sh
python3 examples/python/ask.py --addr 127.0.0.1:7410 --token-file deploy/secrets/reader_token "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
```

The examples speak plain HTTP. If the API is served over TLS, change the
scheme in the client.

## Your own catalog

The demonstration catalog is built into the server, and its prices are
fictional. To answer from your own data, write a catalog file and load it:

```sh
splicecache-server --mode demo --catalog examples/catalog/catalog.example.yaml
splicecache-cli ask "부산에서 큐 두 대와 웨어하우스 한 대를 각각 10시간 쓰면 각각 얼마고 합계는?" --explain
splicecache-cli ask "doc:release-note-7 에서 보존 기간이 늘어난 원인을 알려줘"
```

```text
Queue 800원, Warehouse 9,000원이며 합계는 9,800원입니다.
...
릴리스 노트 7: "원인은 주말 동안 소비자가 멈춘 팀에서 메시지 유실 신고가 반복된 것이다." [release-note-7#1]
```

The file explains every field. Outside demo mode, set `catalog.file` in the
configuration instead of passing `--catalog`.
