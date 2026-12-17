#!/bin/sh
# SpliceCache over plain HTTP with curl: ask, plan, explain, stats, streaming.
#
# Start a demo server first (it needs no configuration and no credential):
#
#   splicecache-server --mode demo
#
# then run:
#
#   sh examples/curl/demo.sh
#
# Settings, from the environment:
#
#   SPLICECACHE_ADDR        API address               (default 127.0.0.1:7410)
#   SPLICECACHE_TOKEN_FILE  file holding a token; needed in standard and full
#                           mode, where every request must be authenticated
#
# Needs curl. python3 is used only to read one field out of a JSON reply.
set -eu

ADDR=${SPLICECACHE_ADDR:-127.0.0.1:7410}
BASE="http://$ADDR"

# The token goes into a curl configuration file on standard input (-K -), so
# it never appears on a command line, where other users could see it.
call() {
	if [ -n "${SPLICECACHE_TOKEN_FILE:-}" ]; then
		printf 'header = "Authorization: Bearer %s"\n' "$(tr -d '\r\n' <"$SPLICECACHE_TOKEN_FILE")" |
			curl -sS -K - "$@"
	else
		curl -sS "$@"
	fi
}

say() { printf '\n== %s\n' "$*"; }

A='서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?'
B='서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?'
C='서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?'

say "GET /v1/ping"
call "$BASE/v1/ping"

# /v1/plan shows how a question is split. It computes and stores nothing.
say "POST /v1/plan  (question A)"
call -X POST "$BASE/v1/plan" -H 'Content-Type: application/json' \
	-d "{\"query\": \"$A\"}"

# /v1/ask answers. "explain": true adds one entry per node saying whether it
# was reused or computed. Unknown fields in the body are rejected with 400.
say "POST /v1/ask  (A: two results computed and stored)"
call -X POST "$BASE/v1/ask" -H 'Content-Type: application/json' \
	-d "{\"query\": \"$A\", \"explain\": true}"

say "POST /v1/ask  (B: the Alpha result is reused, Gamma is computed)"
reply=$(call -X POST "$BASE/v1/ask" -H 'Content-Type: application/json' \
	-d "{\"query\": \"$B\", \"explain\": true}")
printf '%s\n' "$reply"

say "POST /v1/ask  (C: both results are reused, nothing is computed)"
call -X POST "$BASE/v1/ask" -H 'Content-Type: application/json' \
	-d "{\"query\": \"$C\", \"explain\": true}"

# Every reply carries a request id (also in the X-Request-Id header). The
# record behind it is kept for observability.trace_ttl_s (default 900 s).
request_id=$(printf '%s' "$reply" | python3 -c 'import json, sys; print(json.load(sys.stdin)["request_id"])')
say "GET /v1/requests/$request_id/explain  (what request B reused and computed)"
call "$BASE/v1/requests/$request_id/explain"

say "GET /v1/stats?window=1m"
call "$BASE/v1/stats?window=1m"

# A question that lacks a condition is not guessed at: the reply is 422 with
# a question to put to the user.
say "POST /v1/ask  (no region: 422 NEEDS_CLARIFICATION)"
call -X POST "$BASE/v1/ask" -H 'Content-Type: application/json' \
	-w 'HTTP status: %{http_code}\n' \
	-d '{"query": "Alpha 한 대를 100시간 쓰면 얼마야?"}'

# "stream": true turns the reply into server-sent events: accepted, planned,
# progress (one per computed node), then final or error. The answer is only
# in "final". -N stops curl from buffering the events.
say "POST /v1/ask with \"stream\": true  (server-sent events)"
call -N -X POST "$BASE/v1/ask" -H 'Content-Type: application/json' \
	-H 'Accept: text/event-stream' \
	-d '{"query": "도쿄에서 Beta 한 대를 50시간 쓰면 얼마야?", "stream": true}'
