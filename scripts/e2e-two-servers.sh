#!/bin/sh
# Two server processes share one store server. Twenty simultaneous requests
# for the same new result, spread over both processes, must compute it once;
# a price changed through one process must be seen by the other.
#
# Requirements: the path of a store server binary in
# SPLICECACHE_TEST_STORE_SERVER, python3, and the binaries in $BIN
# (default ./dist/host; build with scripts/build.sh).
#
#   SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server sh scripts/e2e-two-servers.sh
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BIN=${BIN:-$ROOT/dist/host}
case $BIN in /*) ;; *) BIN=$ROOT/$BIN ;; esac
STORE_SERVER=${SPLICECACHE_TEST_STORE_SERVER:-}
# Free ports, picked by the operating system, so nothing else on the host collides.
free_port() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'; }
STORE_PORT=${STORE_PORT:-$(free_port)}
A_PORT=$(free_port)
A_ADMIN=$(free_port)
B_PORT=$(free_port)
B_ADMIN=$(free_port)
[ -n "$STORE_SERVER" ] && [ -x "$STORE_SERVER" ] || { echo "e2e-two-servers: set SPLICECACHE_TEST_STORE_SERVER to a store server binary" >&2; exit 2; }
command -v python3 >/dev/null 2>&1 || { echo "e2e-two-servers: python3 is needed" >&2; exit 2; }

WORK=$(mktemp -d)
D=$WORK/deploy
PIDS=''
cleanup() {
	for pid in $PIDS; do
		kill "$pid" 2>/dev/null || continue
		wait "$pid" 2>/dev/null || true
	done
	rm -rf "$WORK"
}
trap cleanup EXIT INT TERM

"$BIN/splicecache-server" init --profile standard --layout host --dir "$D" >/dev/null
cd "$D"
sed "s/127.0.0.1:6379/127.0.0.1:$STORE_PORT/" secrets/store_url >secrets/store_url.new && mv secrets/store_url.new secrets/store_url
chmod 600 secrets/store_url

"$STORE_SERVER" ./store.conf --port "$STORE_PORT" --bind 127.0.0.1 >store.log 2>&1 &
PIDS="$PIDS $!"

start() { # start API_PORT ADMIN_PORT LOG
	SPLICECACHE_SERVER__PORT=$1 SPLICECACHE_SERVER__ADMIN_PORT=$2 "$BIN/splicecache-server" --config ./splicecache.yaml >"$3" 2>&1 &
	PIDS="$PIDS $!"
	i=0
	until "$BIN/splicecache-cli" --admin-addr "127.0.0.1:$2" health >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 100 ] || { echo "e2e-two-servers: a server did not become ready" >&2; tail -5 "$3" >&2; exit 4; }
		sleep 0.1
	done
}
start "$A_PORT" "$A_ADMIN" a.log
start "$B_PORT" "$B_ADMIN" b.log

python3 - "$(cat secrets/reader_token)" "$(cat secrets/admin_token)" "$A_PORT" "$B_PORT" "$A_ADMIN" <<'PY'
import json, sys, threading, urllib.request

reader, admin = sys.argv[1], sys.argv[2]
servers = ["127.0.0.1:" + sys.argv[3], "127.0.0.1:" + sys.argv[4]]
admin_addr = "127.0.0.1:" + sys.argv[5]

def ask(server, query, token=reader):
    req = urllib.request.Request("http://%s/v1/ask" % server, data=json.dumps({"query": query, "namespace": "default"}).encode(),
                                 headers={"Content-Type": "application/json", "Authorization": "Bearer " + token})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)

failures = 0
def check(ok, what):
    global failures
    print(("ok    " if ok else "FAIL  ") + what)
    failures += 0 if ok else 1

q = "서울에서 Gamma 7대를 1234분 쓰면 얼마야?"
want = (300 * 7 * 1234 + 30) // 60
replies, lock = [], threading.Lock()
barrier = threading.Barrier(20)
def worker(i):
    barrier.wait()
    r = ask(servers[i % 2], q)
    with lock:
        replies.append(r)
threads = [threading.Thread(target=worker, args=(i,)) for i in range(20)]
for t in threads: t.start()
for t in threads: t.join()
check(all(r["data"]["amount"] == want for r in replies), "20 simultaneous requests over two processes all answered %d" % want)
computed = sum(r["work"]["leaf_executions"] for r in replies)
check(computed == 1, "the result was computed %d time(s) across both processes (want 1)" % computed)

# A price changed through one process is seen by the other.
req = urllib.request.Request("http://%s/admin/v1/sources/price/seoul/gamma?namespace=default" % admin_addr, method="PUT",
                             data=b'{"unit_price":310,"currency":"KRW","billing_minutes":1}',
                             headers={"Authorization": "Bearer " + admin})
urllib.request.urlopen(req, timeout=30).read()
r = ask(servers[1], q)
check(r["data"]["amount"] == (310 * 7 * 1234 + 30) // 60, "the other process answered with the changed price")
sys.exit(1 if failures else 0)
PY
echo "e2e-two-servers: all checks passed"
