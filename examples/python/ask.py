#!/usr/bin/env python3
"""Ask SpliceCache a question from Python, using only the standard library.

    python3 examples/python/ask.py "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
    python3 examples/python/ask.py --explain "..."     # also fetch the stored record of the request
    python3 examples/python/ask.py --stream "..."      # follow the server-sent events
    python3 examples/python/ask.py --addr 127.0.0.1:7410 --token-file secrets/reader_token "..."

Without a question it runs the three demonstration questions in order, so the
third one is answered entirely from results stored by the first two.

A demo server (splicecache-server --mode demo) needs no token. In standard and
full mode pass --token-file with a file that holds one token.

Exit status: 0 answered, 1 the server refused or could not be reached,
2 the server asked a clarifying question instead of answering.
"""

import argparse
import json
import sys
import urllib.error
import urllib.parse
import urllib.request

DEMO_QUESTIONS = [
    "서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?",
    "서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?",
    "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?",
]


class ApiError(Exception):
    """A structured error reply: {"error": {"code", "message", ...}}."""

    def __init__(self, status, error):
        where = "%s %s" % (status, error.get("code", "")) if status else error.get("code", "")
        super().__init__("%s (%s)" % (error.get("message", ""), where.strip()))
        self.status = status
        self.error = error


class Client:
    def __init__(self, addr, token=None, timeout=30.0):
        self.base = "http://" + addr
        self.token = token
        self.timeout = timeout

    def _request(self, method, path, body=None, accept="application/json"):
        data = None
        headers = {"Accept": accept}
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        return urllib.request.Request(self.base + path, data=data, headers=headers, method=method)

    def _json(self, method, path, body=None):
        try:
            with urllib.request.urlopen(self._request(method, path, body), timeout=self.timeout) as resp:
                return json.load(resp)
        except urllib.error.HTTPError as err:
            raise _api_error(err) from None

    def ask(self, query, explain=False, cache=None, namespace=None):
        """POST /v1/ask. Returns the reply as a dict."""
        body = {"query": query, "explain": explain}
        if cache:
            body["cache"] = cache  # normal, bypass, refresh or only
        if namespace:
            body["namespace"] = namespace
        return self._json("POST", "/v1/ask", body)

    def explain(self, request_id, namespace=None):
        """GET /v1/requests/{id}/explain: what a past request reused and computed."""
        path = "/v1/requests/" + urllib.parse.quote(request_id, safe="") + "/explain"
        if namespace:
            path += "?" + urllib.parse.urlencode({"namespace": namespace})
        return self._json("GET", path)

    def stream(self, query, namespace=None):
        """POST /v1/ask with "stream": true. Yields (event, data) pairs.

        Events arrive in this order: accepted, planned, progress (one per
        computed node), then final or error. Only "final" carries the answer.
        """
        body = {"query": query, "stream": True}
        if namespace:
            body["namespace"] = namespace
        req = self._request("POST", "/v1/ask", body, accept="text/event-stream")
        try:
            resp = urllib.request.urlopen(req, timeout=self.timeout)
        except urllib.error.HTTPError as err:
            raise _api_error(err) from None
        with resp:
            event = None
            for raw in resp:
                line = raw.decode("utf-8").rstrip("\r\n")
                if line.startswith("event: "):
                    event = line[len("event: "):]
                elif line.startswith("data: "):
                    yield event, json.loads(line[len("data: "):])


def _api_error(err):
    raw = err.read()
    try:
        return ApiError(err.code, json.loads(raw)["error"])
    except (ValueError, KeyError, TypeError):
        return ApiError(err.code, {"code": "", "message": raw.decode("utf-8", "replace").strip()})


def show(reply):
    cache = reply["cache"]
    print(reply["answer"])
    print("  request %s: cache %s, reused %d, computed %d of %d cacheable results, %.3f ms" % (
        reply["request_id"], cache["status"], cache["reused"], cache["computed"], cache["eligible"],
        reply["elapsed_ms"]))


def show_nodes(nodes):
    for node in nodes:
        line = "    %-4s %-16s %-10s %s" % (node["id"], node.get("label", ""), node["action"], node.get("reason", ""))
        print(line.rstrip())


def main():
    parser = argparse.ArgumentParser(description="Ask a SpliceCache server a question.")
    parser.add_argument("question", nargs="?", help="the question; without one, the three demo questions are asked")
    parser.add_argument("--addr", default="127.0.0.1:7410", help="API address HOST:PORT (default %(default)s)")
    parser.add_argument("--token-file", help="file holding a token (standard and full mode)")
    parser.add_argument("--namespace", help="namespace to use (default: the credential's own)")
    parser.add_argument("--explain", action="store_true", help="fetch and print the stored record of each request")
    parser.add_argument("--stream", action="store_true", help="follow the request as server-sent events")
    args = parser.parse_args()

    token = None
    if args.token_file:
        with open(args.token_file, encoding="utf-8") as f:
            token = f.read().strip()
    client = Client(args.addr, token)
    questions = [args.question] if args.question else DEMO_QUESTIONS

    try:
        for question in questions:
            print("Q: " + question, flush=True)
            if args.stream:
                for event, data in client.stream(question, args.namespace):
                    if event == "final":
                        show(data)
                    elif event == "error":
                        # The HTTP status of a stream is 200; the failure is an event.
                        raise ApiError(None, data["error"])
                    else:
                        print("  [%s] %s" % (event, json.dumps(data, ensure_ascii=False)))
                continue
            reply = client.ask(question, namespace=args.namespace)
            show(reply)
            if args.explain:
                show_nodes(client.explain(reply["request_id"], args.namespace)["nodes"])
    except ApiError as err:
        print("error: %s" % err, file=sys.stderr)
        if err.error.get("question"):
            print("the server asks: " + err.error["question"], file=sys.stderr)
            return 2
        return 1
    except urllib.error.URLError as err:
        print("cannot reach the server at %s: %s" % (args.addr, err.reason), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
