#!/bin/sh
# SpliceCache through its RESP2 listener, with the project's own client.
#
# The RESP2 listener is for command-line and scripted clients. It is off by
# default. Start a demo server with it enabled:
#
#   splicecache-server --mode demo --resp-port 7411
#
# then run:
#
#   sh examples/resp/commands.sh
#
# "splicecache-cli raw COMMAND [arguments]" sends one command to the listener
# and prints the reply. Settings, from the environment:
#
#   SPLICECACHE_RESP_ADDR   address of the RESP2 listener  (default 127.0.0.1:7411)
#   SPLICECACHE_TOKEN_FILE  file holding a token. The client sends it with AUTH
#                           before the command. Needed in standard and full
#                           mode; a demo server on this machine needs none.
#
# If the listener is served over TLS (resp.tls: true), each call below needs
# "splicecache-cli --resp-tls raw ...", plus "--ca-file FILE" when the
# certificate comes from a private certificate authority.
#
# The listener accepts exactly six commands: AUTH, PING, QUIT, SPLICE.ASK,
# SPLICE.STATS and SPLICE.EXPLAIN. Every other command is answered with an
# error, and nothing received here is forwarded to the store.
#
# Exit status of "raw": 0 for a reply, 2 for a command the listener does not
# accept, 3 when authentication is refused, 4 when the listener cannot be
# reached, 6 for any other error reply.
set -eu

say() { printf '\n== %s\n' "$*"; }

A='서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?'
C='서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?'

say "PING"
splicecache-cli raw PING

# SPLICE.ASK "question" [NAMESPACE ns] [CACHE mode] [CONVERSATION id] [FORMAT fmt] [EXPLAIN]
# The reply is one string holding the same JSON document as POST /v1/ask.
say "SPLICE.ASK (question A)"
splicecache-cli raw SPLICE.ASK "$A"

say "SPLICE.ASK with FORMAT table and EXPLAIN (question C)"
reply=$(splicecache-cli raw SPLICE.ASK "$C" FORMAT table EXPLAIN)
printf '%s\n' "$reply"

# SPLICE.EXPLAIN request_id [NAMESPACE ns]
request_id=$(printf '%s' "$reply" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
say "SPLICE.EXPLAIN $request_id"
splicecache-cli raw SPLICE.EXPLAIN "$request_id"

# SPLICE.STATS [NAMESPACE ns] [WINDOW 5m]
say "SPLICE.STATS WINDOW 1m"
splicecache-cli raw SPLICE.STATS WINDOW 1m

# The next two commands are answered with an error on purpose, so their exit
# status is caught instead of stopping the script.

# CACHE only answers from stored results and refuses to compute.
say "SPLICE.ASK with CACHE only, for a question nothing was stored for (an error reply)"
splicecache-cli raw SPLICE.ASK '도쿄에서 Gamma 한 대를 7시간 쓰면 얼마야?' CACHE only || echo "exit status $?"

say "A command the listener does not accept (an error reply)"
splicecache-cli raw GET some-key || echo "exit status $?"
