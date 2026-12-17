#!/bin/sh
# End-to-end run of the standard profile with the real binaries and a real
# store server: generate a deployment directory, start the store and the server, check it,
# ask questions, stop BOTH, start both again and confirm that stored results
# survived and permissions hold.
#
# Requirements: the path of a store server binary in SPLICECACHE_TEST_STORE_SERVER
# (a key-value server speaking RESP2 that takes its configuration file as its
# first argument). Binaries are taken from $BIN (default ./dist/host; build with
# scripts/build.sh).
#
#   SPLICECACHE_TEST_STORE_SERVER=/path/to/store-server sh scripts/e2e-standard.sh
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BIN=${BIN:-$ROOT/dist/host}
case $BIN in /*) ;; *) BIN=$ROOT/$BIN ;; esac
# Free ports, picked by the operating system, so nothing else on the host collides.
free_port() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'; }
STORE_PORT=${STORE_PORT:-$(free_port)}
STORE_SERVER=${SPLICECACHE_TEST_STORE_SERVER:-}
API_PORT=${API_PORT:-$(free_port)}
ADMIN_PORT=${ADMIN_PORT:-$(free_port)}

[ -n "$STORE_SERVER" ] && [ -x "$STORE_SERVER" ] || { echo "e2e-standard: set SPLICECACHE_TEST_STORE_SERVER to a store server binary" >&2; exit 2; }
[ -x "$BIN/splicecache-server" ] && [ -x "$BIN/splicecache-cli" ] || { echo "e2e-standard: binaries not found in $BIN" >&2; exit 2; }

WORK=$(mktemp -d)
D=$WORK/deploy
STORE_PID=''
SERVER_PID=''
cleanup() {
	# Wait for both to exit before removing their directory: a store server
	# asked to stop while its data directory disappears may refuse to exit.
	for pid in "$SERVER_PID" "$STORE_PID"; do
		[ -n "$pid" ] || continue
		kill "$pid" 2>/dev/null || continue
		wait "$pid" 2>/dev/null || true
	done
	rm -rf "$WORK"
}
trap cleanup EXIT INT TERM

failures=0
check() { # check DESCRIPTION CONDITION...
	what=$1
	shift
	if "$@" >/dev/null 2>&1; then
		echo "ok    $what"
	else
		echo "FAIL  $what"
		failures=$((failures + 1))
	fi
}
contains() { case $1 in *"$2"*) return 0 ;; *) return 1 ;; esac; }
code_of() { # prints the exit status of a command
	c=0
	"$@" >/dev/null 2>&1 || c=$?
	echo "$c"
}

"$BIN/splicecache-server" init --profile standard --layout host --dir "$D" >/dev/null
cd "$D"
sed "s/127.0.0.1:6379/127.0.0.1:$STORE_PORT/" secrets/store_url >secrets/store_url.new && mv secrets/store_url.new secrets/store_url
chmod 600 secrets/store_url
sed -e "s/^  port: 7410/  port: $API_PORT/" -e "s/^  admin_port: 7412/  admin_port: $ADMIN_PORT/" splicecache.yaml >splicecache.yaml.new &&
	mv splicecache.yaml.new splicecache.yaml

start_store() {
	"$STORE_SERVER" ./store.conf --port "$STORE_PORT" --bind 127.0.0.1 >store.log 2>&1 &
	STORE_PID=$!
}
start_server() {
	"$BIN/splicecache-server" --config ./splicecache.yaml >>server.log 2>&1 &
	SERVER_PID=$!
	i=0
	until "$BIN/splicecache-cli" --admin-addr "127.0.0.1:$ADMIN_PORT" health >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 100 ] || { echo "e2e-standard: the server did not become ready" >&2; tail -5 server.log >&2; exit 4; }
		sleep 0.1
	done
}
cli() { "$BIN/splicecache-cli" --addr "127.0.0.1:$API_PORT" --admin-addr "127.0.0.1:$ADMIN_PORT" --namespace default "$@"; }
field() { python3 -c "import sys,json; d=json.load(sys.stdin); print(eval(sys.argv[1], {'d': d}))" "$1"; }

check "check --profile local passes on the generated directory" "$BIN/splicecache-server" check --config ./splicecache.yaml --profile local

start_store
start_server
check "doctor --strict passes (store reachable, durable, read-back works)" cli --credentials-file secrets/admin_token doctor --strict

A='서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?'
B='서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?'
out=$(cli --credentials-file secrets/reader_token ask "$A" --json)
check "A: total 30000, two results computed" [ "$(echo "$out" | field "str(d['data']['total'])+'/'+str(d['work']['leaf_executions'])")" = "30000/2" ]
check "a reader may not bypass the cache (exit 3)" [ "$(code_of cli --credentials-file secrets/reader_token ask "$A" --cache bypass)" = 3 ]
check "no credential is refused (exit 3)" [ "$(code_of cli ping)" = 3 ]

# Stop the application and the store together, then start both again.
cli --credentials-file secrets/admin_token shutdown --grace 5s >/dev/null
wait "$SERVER_PID" 2>/dev/null || true
SERVER_PID=''
kill "$STORE_PID"
wait "$STORE_PID" 2>/dev/null || true
STORE_PID=''
check "with the store down, check still passes (it needs no running service)" "$BIN/splicecache-server" check --config ./splicecache.yaml --profile local
start_store
start_server

out=$(cli --credentials-file secrets/reader_token ask "$B" --json)
check "after restarting both: B reuses the Alpha result stored before, computes only Gamma" \
	[ "$(echo "$out" | field "str(d['data']['difference'])+'/'+str(d['cache']['reused'])+'/'+str(d['work']['leaf_executions'])")" = "20000/1/1" ]
info=$(cli --credentials-file secrets/admin_token info --json)
check "info reports persistent remote storage" [ "$(echo "$info" | field "str(d['storage']['backend'])+'/'+str(d['storage']['persistent'])")" = "remote/True" ]

# The store goes away while the server runs: refuse rather than answer unverified.
kill "$STORE_PID"
wait "$STORE_PID" 2>/dev/null || true
STORE_PID=''
check "with the store down, a source-dependent question is refused as unavailable (exit 4)" \
	[ "$(code_of cli --credentials-file secrets/reader_token ask "$A")" = 4 ]
check "the process stays alive (livez)" cli health --live
start_store
sleep 0.5
out=$(cli --credentials-file secrets/reader_token ask "$A" --json)
check "after the store returns: A is served entirely from stored results" [ "$(echo "$out" | field "d['cache']['status']")" = "full" ]

cli --credentials-file secrets/admin_token shutdown --grace 5s >/dev/null
wait "$SERVER_PID" 2>/dev/null || true
SERVER_PID=''
check "the audit trail recorded the shutdown" contains "$(cat server.log)" '"audit":"shutdown"'

if [ "$failures" -ne 0 ]; then
	echo "e2e-standard: $failures check(s) failed" >&2
	exit 6
fi
echo "e2e-standard: all checks passed"
