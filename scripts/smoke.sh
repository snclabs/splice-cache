#!/bin/sh
# End-to-end smoke test of the two binaries on Linux and macOS.
#
#   scripts/smoke.sh [BIN_DIR]
#
# BIN_DIR holds splicecache-server and splicecache-cli. Without it the host
# build in dist/<os>-<arch>/ is used, and built first when it is missing.
#
# The test starts a demo server on free loopback ports with a temporary
# runtime directory, and gives every CLI call its addresses and credential
# explicitly. A server you already run, and its files, are never touched.
#
# What is checked:
#   1. the server becomes ready and "ping" replies PONG
#   2. three demo questions give the expected amounts, and the third one is
#      answered entirely from results stored by the first two (0 computed)
#   3. "stats --json" returns valid JSON
#   4. "shutdown --grace 5s" stops the server process with exit status 0
#   5. a second start on the same ports succeeds
#   6. a server started on a port that is in use fails and names the port
#   7. SIGTERM stops the server with exit status 0
#
# Needs python3 (free ports, JSON checks). On Windows use
# deploy/windows/Smoke.ps1 instead.
set -eu

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)

die() {
	echo "smoke.sh: $*" >&2
	exit 1
}

command -v python3 >/dev/null 2>&1 || die "python3 is required (free ports and JSON checks)"

# --- binaries ------------------------------------------------------------------

if [ $# -ge 1 ]; then
	bin=$1
else
	go=${GO:-go}
	command -v "$go" >/dev/null 2>&1 ||
		die "no BIN_DIR given and the Go toolchain was not found; usage: scripts/smoke.sh BIN_DIR"
	bin=$ROOT/dist/$("$go" env GOOS)-$("$go" env GOARCH)
	if [ ! -x "$bin/splicecache-server" ] || [ ! -x "$bin/splicecache-cli" ]; then
		sh "$ROOT/scripts/build.sh"
	fi
fi
bin=$(CDPATH='' cd -- "$bin" 2>/dev/null && pwd) || die "BIN_DIR does not exist: $1"
server=$bin/splicecache-server
cli_bin=$bin/splicecache-cli
[ -x "$server" ] || die "$server is missing or not executable"
[ -x "$cli_bin" ] || die "$cli_bin is missing or not executable"

# Settings of the calling shell must not leak into the test.
for name in $(env | sed -n 's/^\(SPLICECACHE_[A-Za-z0-9_]*\)=.*/\1/p'); do
	unset "$name"
done

# --- helpers -------------------------------------------------------------------

work=$(mktemp -d "${TMPDIR:-/tmp}/splicecache-smoke.XXXXXX")
runtime=$work/runtime
pids=""
step=0

cleanup() {
	for p in $pids; do
		kill "$p" 2>/dev/null || true
	done
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

pass() {
	step=$((step + 1))
	echo "ok   $step  $*"
}

fail() {
	echo "FAIL $*" >&2
	for log in "$work"/*.log; do
		[ -f "$log" ] || continue
		echo "--- $(basename "$log") ---" >&2
		tail -n 40 "$log" >&2
	done
	exit 1
}

pause() {
	python3 -c 'import time; time.sleep(0.2)'
}

alive() {
	kill -0 "$1" 2>/dev/null
}

# wait_exit PID SECONDS: wait until the process is gone; false on timeout.
wait_exit() {
	n=$(($2 * 5))
	while alive "$1"; do
		n=$((n - 1))
		[ "$n" -gt 0 ] || return 1
		pause
	done
	return 0
}

# exit_status PID: set $status to the exit status of a finished background
# process. It must run in this shell, not in a command substitution: only the
# shell that started a process can wait for it.
exit_status() {
	if wait "$1"; then
		status=0
	else
		status=$?
	fi
}

# Three free loopback ports: API, diagnostics, and diagnostics of the server
# that is expected to fail. They are free now; nothing reserves them, so a
# busy machine can still take one before the server binds it.
ports=$(python3 -c '
import socket
socks = [socket.socket() for _ in range(3)]
for s in socks:
    s.bind(("127.0.0.1", 0))
print(" ".join(str(s.getsockname()[1]) for s in socks))
') || die "cannot find free ports"
# shellcheck disable=SC2086
set -- $ports
port=$1
admin=$2
admin2=$3

cli() {
	"$cli_bin" --addr "127.0.0.1:$port" --admin-addr "127.0.0.1:$admin" \
		--credentials-file "$runtime/local-$port.json" --timeout 10s "$@"
}

# start_server LOG ADMIN_PORT: start a demo server in the background; sets $pid.
start_server() {
	"$server" --mode demo --bind 127.0.0.1 --port "$port" --admin-port "$2" \
		--runtime-dir "$runtime" >"$work/$1" 2>&1 &
	pid=$!
	pids="$pids $pid"
}

# wait_ready PID: wait until "health" reports ready.
wait_ready() {
	n=75
	while :; do
		alive "$1" || fail "the server exited during startup (ports $port, $admin)"
		if [ -f "$runtime/local-$port.json" ] && cli health >/dev/null 2>&1; then
			return 0
		fi
		n=$((n - 1))
		[ "$n" -gt 0 ] || fail "the server was not ready within 15 seconds"
		pause
	done
}

# ask LABEL QUESTION FIELD AMOUNT REUSED COMPUTED
ask() {
	label=$1
	if ! reply=$(cli ask "$2" --explain --json); then
		fail "question $label: the CLI returned a non-zero exit status"
	fi
	if ! summary=$(printf '%s' "$reply" | python3 -c '
import json, sys
field, amount, reused, computed = sys.argv[1], float(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4])
r = json.loads(sys.stdin.buffer.read())
got = {
    field: (r.get("data") or {}).get(field),
    "reused": r["cache"]["reused"],
    "computed": r["cache"]["computed"],
    "leaf_executions": r["work"]["leaf_executions"],
}
want = {field: amount, "reused": reused, "computed": computed, "leaf_executions": computed}
bad = [k for k in want if got[k] is None or float(got[k]) != float(want[k])]
if bad:
    for k in bad:
        sys.stderr.write("  %s: got %r, expected %r\n" % (k, got[k], want[k]))
    sys.exit(1)
print("%s %d, reused %d, computed %d, leaf executions %d, cache %s" % (
    field, got[field], got["reused"], got["computed"], got["leaf_executions"], r["cache"].get("status")))
' "$3" "$4" "$5" "$6"); then
		printf '%s\n' "$reply" >"$work/reply-$label.log"
		fail "question $label: unexpected reply"
	fi
	pass "question $label: $summary"
}

# --- 1. start and ping ------------------------------------------------------------

echo "binaries: $bin"
"$server" version | head -n 1
echo "ports: API $port, diagnostics $admin; runtime directory: $runtime"

start_server server-1.log "$admin"
first=$pid
wait_ready "$first"
pass "the server is ready (pid $first)"

reply=$(cli ping) || fail "ping returned a non-zero exit status"
[ "$reply" = PONG ] || fail "ping replied \"$reply\", expected PONG"
pass "ping replied PONG"

# --- 2. demo questions ------------------------------------------------------------

ask A '서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?' total 30000 0 2
ask B '서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?' difference 20000 1 1
ask C '서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?' total 50000 2 0

# --- 3. stats -----------------------------------------------------------------------

stats=$(cli stats --json) || fail "stats --json returned a non-zero exit status"
printf '%s' "$stats" | python3 -c '
import json, sys
if not isinstance(json.loads(sys.stdin.buffer.read()), dict):
    sys.exit(1)
' || fail "stats --json did not print a JSON object"
pass "stats --json printed a JSON object"

# --- 4. shutdown through the CLI ------------------------------------------------------

cli shutdown --grace 5s >/dev/null || fail "shutdown returned a non-zero exit status"
wait_exit "$first" 15 || fail "the server (pid $first) was still running 15 seconds after shutdown --grace 5s"
exit_status "$first"
[ "$status" = 0 ] || fail "the server exited with status $status after shutdown, expected 0"
pass "shutdown --grace 5s stopped the server (exit status 0)"

# --- 5. restart on the same ports -------------------------------------------------------

start_server server-2.log "$admin"
second=$pid
wait_ready "$second"
reply=$(cli ping) || fail "ping after restart returned a non-zero exit status"
[ "$reply" = PONG ] || fail "ping after restart replied \"$reply\", expected PONG"
pass "a second start on port $port succeeded (pid $second)"

# --- 6. a port that is in use -----------------------------------------------------------

start_server server-3.log "$admin2"
third=$pid
if ! wait_exit "$third" 10; then
	fail "a server started on port $port although that port is in use"
fi
exit_status "$third"
[ "$status" != 0 ] || fail "the server on the busy port $port exited with status 0"
grep -q "$port" "$work/server-3.log" ||
	fail "the failure message of the server on the busy port does not name port $port"
pass "a start on the busy port $port failed with status $status: $(grep "$port" "$work/server-3.log" | head -n 1)"
alive "$second" || fail "the running server stopped when another one was started on its port"

# --- 7. SIGTERM -----------------------------------------------------------------------------

kill -TERM "$second"
wait_exit "$second" 40 || fail "the server (pid $second) was still running 40 seconds after SIGTERM"
exit_status "$second"
[ "$status" = 0 ] || fail "the server exited with status $status after SIGTERM, expected 0"
pass "SIGTERM stopped the server (exit status 0)"

echo "smoke test passed ($step checks)"
