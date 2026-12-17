// Command splicecache-cli talks to a SpliceCache server.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/snclabs/splice-cache/internal/local"
	"github.com/snclabs/splice-cache/internal/resp"
	"github.com/snclabs/splice-cache/internal/version"
)

const usage = `splicecache-cli - client and admin tool for SpliceCache

Usage: splicecache-cli [global options] <command> [arguments]

Questions
  ask "question" [--explain] [--cache normal|bypass|refresh|only] [--conversation ID]
                 [--format text|table|json] [--context-ref DOC] [--deadline 5s] [--stream]
  plan "question"                 show the decomposition; computes and stores nothing
  explain <request_id>            what a past request reused, rejected and computed

Status
  ping | version | info
  health [--live]                 exit 0 when the server is ready (or alive)
  doctor [--strict]               verify configuration, store, embeddings, engine, prefix reuse
  stats [--window 5m]             latency and reuse for a recent window
  slowlog [--limit 20]            recent slow requests, without question text

Cache
  cache inspect <entry_id>        source revisions, dependencies and validity of an entry
  cache ttl <entry_id>            time left before an entry expires
  invalidate --source ID --dry-run       preview the effect and get a plan id ("*" = whole namespace)
  invalidate --apply PLAN_ID             apply a previewed plan
  index rebuild --scope current   rebuild the candidate index of the namespace
  source get <id> | source set <id> --file FILE     read or replace a source row or document

Server
  config check | config reload
  shutdown [--grace 30s]

RESP2 listener
  raw COMMAND [arguments]         send one command to the RESP2 listener and print the reply:
                                  raw PING    raw SPLICE.ASK "question"    raw SPLICE.STATS

Global options (accepted anywhere on the line)
  --addr HOST:PORT         API address           (SPLICECACHE_ADDR, default 127.0.0.1:7410)
  --admin-addr HOST:PORT   diagnostics address   (SPLICECACHE_ADMIN_ADDR, default 127.0.0.1:7412)
  --resp-addr HOST:PORT    RESP2 listener        (SPLICECACHE_RESP_ADDR, default 127.0.0.1:7411)
  --credentials-file FILE  file holding a token  (SPLICECACHE_TOKEN_FILE)
  --namespace NAME         namespace to use      (default: the credential's own)
  --timeout 30s            connection and request time limit
  --tls                    use https for the API address
  --admin-tls              use https for the diagnostics address (server.admin_tls)
  --resp-tls               use TLS for the RESP2 listener (resp.tls)
  --ca-file FILE           trust the certificates in FILE (PEM) for --tls, --admin-tls and --resp-tls
  --json                   print the raw JSON reply
  --help                   show help

Results go to standard output, diagnostics to standard error.
Exit codes: 0 ok, 2 bad arguments or configuration, 3 permission denied,
4 dependency unavailable, 5 timeout, 6 validation failed.
`

const (
	exitOK         = 0
	exitUsage      = 2
	exitDenied     = 3
	exitDependency = 4
	exitTimeout    = 5
	exitValidation = 6
)

// Options that take a value; everything else starting with "--" is a switch.
var valued = map[string]bool{
	"addr": true, "admin-addr": true, "resp-addr": true, "credentials-file": true, "ca-file": true, "namespace": true, "timeout": true,
	"cache": true, "conversation": true, "format": true, "context-ref": true, "deadline": true, "window": true,
	"limit": true, "source": true, "apply": true, "scope": true, "grace": true, "file": true, "ttl": true,
}

type cli struct {
	opts      map[string]string
	args      []string
	addr      string
	adminAddr string
	token     string
	scheme    string
	timeout   time.Duration
	http      *http.Client
	roots     *x509.CertPool // nil: the system trust store
}

type apiError struct {
	Status int
	Body   struct {
		Error struct {
			Code      string   `json:"code"`
			Message   string   `json:"message"`
			RequestID string   `json:"request_id"`
			Retryable bool     `json:"retryable"`
			Hint      string   `json:"hint"`
			Missing   []string `json:"missing_fields"`
			Question  string   `json:"question"`
		} `json:"error"`
		Problems []map[string]any `json:"problems"`
	}
	Raw []byte
}

func (e *apiError) Error() string { return e.Body.Error.Code + ": " + e.Body.Error.Message }

func fail(code int, format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "splicecache-cli: "+format+"\n", a...)
	return code
}

func main() { os.Exit(run(os.Args[1:])) }

func run(argv []string) int {
	c := &cli{opts: map[string]string{}}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "-h" {
			a = "--help"
		}
		if !strings.HasPrefix(a, "--") || a == "--" {
			c.args = append(c.args, a)
			continue
		}
		name, val, hasVal := strings.Cut(a[2:], "=")
		if valued[name] && !hasVal {
			if i+1 >= len(argv) {
				return fail(exitUsage, "option --%s needs a value", name)
			}
			i++
			val = argv[i]
		} else if !valued[name] {
			if hasVal {
				return fail(exitUsage, "option --%s does not take a value", name)
			}
			val = "true"
		}
		c.opts[name] = val
	}
	if len(c.args) == 0 || c.opts["help"] != "" {
		fmt.Print(usage)
		if len(c.args) == 0 && c.opts["help"] == "" {
			return exitUsage
		}
		return exitOK
	}
	known := map[string]bool{"help": true, "json": true, "explain": true, "strict": true, "dry-run": true, "stream": true, "live": true, "tls": true, "admin-tls": true, "resp-tls": true}
	for k := range c.opts {
		if !valued[k] && !known[k] {
			return fail(exitUsage, "unknown option --%s (see --help)", k)
		}
	}

	c.timeout = 30 * time.Second
	if t := c.opts["timeout"]; t != "" {
		d, err := time.ParseDuration(t)
		if err != nil || d <= 0 {
			return fail(exitUsage, "--timeout must be a duration such as 5s or 2m")
		}
		c.timeout = d
	}
	c.scheme = "http"
	if c.opts["tls"] != "" {
		c.scheme = "https"
	}
	if f := c.opts["ca-file"]; f != "" {
		pem, err := os.ReadFile(f)
		if err != nil {
			return fail(exitUsage, "--ca-file: %v", err)
		}
		c.roots = x509.NewCertPool()
		if !c.roots.AppendCertsFromPEM(pem) {
			return fail(exitUsage, "--ca-file: no PEM certificate in %s", f)
		}
	}
	c.http = &http.Client{Timeout: c.timeout, Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: c.timeout}).DialContext,
		ResponseHeaderTimeout: c.timeout, MaxIdleConns: 2, Proxy: nil,
		TLSClientConfig: &tls.Config{RootCAs: c.roots, MinVersion: tls.VersionTLS12},
	}}
	c.addr = first(c.opts["addr"], os.Getenv("SPLICECACHE_ADDR"), "127.0.0.1:7410")
	c.adminAddr = first(c.opts["admin-addr"], os.Getenv("SPLICECACHE_ADMIN_ADDR"), "")
	if code := c.credentials(); code != 0 {
		return code
	}
	if c.adminAddr == "" {
		c.adminAddr = "127.0.0.1:7412"
	}

	cmd, rest := c.args[0], c.args[1:]
	switch cmd {
	case "ping":
		return c.simple("GET", c.api("/v1/ping", nil), nil, func(m map[string]any) { fmt.Println(m["reply"]) })
	case "version":
		return c.cmdVersion()
	case "info":
		return c.simple("GET", c.api("/v1/info", nil), nil, printInfo)
	case "health":
		return c.cmdHealth()
	case "doctor":
		return c.cmdDoctor()
	case "ask", "plan":
		return c.cmdAsk(cmd, rest)
	case "explain":
		if len(rest) != 1 {
			return fail(exitUsage, "usage: explain <request_id>")
		}
		return c.simple("GET", c.api("/v1/requests/"+url.PathEscape(rest[0])+"/explain", c.ns()), nil, printTrace)
	case "stats":
		q := c.ns()
		if w := c.opts["window"]; w != "" {
			q.Set("window", w)
		}
		return c.simple("GET", c.api("/v1/stats", q), nil, printStats)
	case "slowlog":
		q := c.ns()
		if l := c.opts["limit"]; l != "" {
			if _, err := strconv.Atoi(l); err != nil {
				return fail(exitUsage, "--limit must be a number")
			}
			q.Set("limit", l)
		}
		return c.simple("GET", c.api("/v1/slowlog", q), nil, printSlowlog)
	case "cache":
		if len(rest) != 2 || (rest[0] != "inspect" && rest[0] != "ttl") {
			return fail(exitUsage, "usage: cache inspect <entry_id> | cache ttl <entry_id>")
		}
		show := printEntry
		if rest[0] == "ttl" {
			show = func(m map[string]any) {
				fmt.Printf("%s ms left (expires %v, %s)\n", num(m["ttl_ms"]), m["expires"], map[bool]string{true: "current", false: "stale: " + fmt.Sprint(m["stale_reason"])}[m["current"] == true])
			}
		}
		return c.simple("GET", c.api("/v1/entries/"+url.PathEscape(rest[1]), c.ns()), nil, show)
	case "invalidate":
		return c.cmdInvalidate()
	case "index":
		if len(rest) != 1 || rest[0] != "rebuild" {
			return fail(exitUsage, "usage: index rebuild --scope current")
		}
		if s := c.opts["scope"]; s != "" && s != "current" {
			return fail(exitUsage, "only --scope current is supported: an index is rebuilt for the caller's namespace")
		}
		return c.simple("POST", c.admin("/admin/v1/index/rebuild", c.ns()), nil, func(m map[string]any) {
			fmt.Printf("rebuilt: %s vectors in namespace %v (%s ms, model %v)\n", num(m["vectors"]), m["namespace"], num(m["elapsed_ms"]), m["embedding_model"])
		})
	case "source":
		return c.cmdSource(rest)
	case "config":
		return c.cmdConfig(rest)
	case "raw":
		return c.cmdRaw(rest)
	case "shutdown":
		body := map[string]any{}
		if g := c.opts["grace"]; g != "" {
			d, err := time.ParseDuration(g)
			if err != nil || d < 0 {
				return fail(exitUsage, "--grace must be a duration such as 30s")
			}
			body["grace_s"] = int(d / time.Second)
		}
		return c.simple("POST", c.admin("/admin/v1/shutdown", nil), body, func(m map[string]any) {
			fmt.Printf("shutting down (grace %ss)\n", num(m["grace_s"]))
		})
	}
	return fail(exitUsage, "unknown command %q (see --help)", cmd)
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// credentials finds a token: an explicit file, the environment, or the
// runtime file a local demo server wrote for this user.
func (c *cli) credentials() int {
	path := first(c.opts["credentials-file"], os.Getenv("SPLICECACHE_TOKEN_FILE"), os.Getenv("SPLICECACHE_CREDENTIALS_FILE"))
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fail(exitUsage, "cannot read the credentials file: %v", err)
		}
		if info := (local.Info{}); json.Unmarshal(raw, &info) == nil && info.Token != "" {
			c.token = info.Token
			if c.opts["addr"] == "" && os.Getenv("SPLICECACHE_ADDR") == "" {
				c.addr = info.Addr
			}
			c.adminAddr = first(c.adminAddr, info.AdminAddr)
			return 0
		}
		c.token = strings.TrimSpace(string(raw))
		if c.token == "" {
			return fail(exitUsage, "the credentials file %s is empty", path)
		}
		return 0
	}
	_, port, err := net.SplitHostPort(c.addr)
	if err != nil {
		return fail(exitUsage, "--addr must be HOST:PORT, got %q", c.addr)
	}
	n, _ := strconv.Atoi(port)
	if dir, err := local.Dir(""); err == nil {
		if info, err := local.Read(local.Path(dir, n)); err == nil {
			c.token = info.Token
			c.adminAddr = first(c.adminAddr, info.AdminAddr)
		}
	}
	return 0
}

func (c *cli) ns() url.Values {
	q := url.Values{}
	if ns := c.opts["namespace"]; ns != "" {
		q.Set("namespace", ns)
	}
	return q
}

func (c *cli) api(path string, q url.Values) string { return c.url(c.scheme, c.addr, path, q) }
func (c *cli) admin(path string, q url.Values) string {
	scheme := "http"
	if c.opts["admin-tls"] != "" {
		scheme = "https"
	}
	return c.url(scheme, c.adminAddr, path, q)
}
func (c *cli) url(scheme, host, path string, q url.Values) string {
	u := scheme + "://" + host + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

func (c *cli) do(method, target string, body any) ([]byte, int, error) {
	var rd io.Reader
	if raw, ok := body.([]byte); ok {
		rd = bytes.NewReader(raw)
	} else if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, 0, err
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return raw, resp.StatusCode, err
}

// exitFor maps a transport error or HTTP status to the documented exit code.
func exitFor(status int, err error) int {
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return exitTimeout
		}
		return exitDependency
	}
	switch {
	case status < 400:
		return exitOK
	case status == 401 || status == 403:
		return exitDenied
	case status == 408 || status == 504:
		return exitTimeout
	case status == 429 || status == 502 || status == 503:
		return exitDependency
	case status == 409 || status == 422 || status >= 500:
		return exitValidation
	}
	return exitUsage
}

func (c *cli) call(method, target string, body any) (map[string]any, []byte, int) {
	raw, status, err := c.do(method, target, body)
	if err != nil {
		code := exitFor(0, err)
		if code == exitTimeout {
			fail(code, "no reply within %s from %s", c.timeout, hostOf(target))
		} else {
			fail(code, "cannot reach the server at %s: %v\n  is it running? start one with: splicecache-server --mode demo", hostOf(target), rootCause(err))
		}
		return nil, nil, code
	}
	if status >= 400 {
		e := &apiError{Status: status, Raw: raw}
		json.Unmarshal(raw, &e.Body)
		if c.opts["json"] != "" {
			os.Stdout.Write(append(bytes.TrimSpace(raw), '\n'))
		}
		msg := e.Body.Error.Message
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		fmt.Fprintf(os.Stderr, "splicecache-cli: %s (%d %s)\n", msg, status, e.Body.Error.Code)
		if e.Body.Error.Question != "" {
			fmt.Fprintln(os.Stderr, "  the server asks: "+e.Body.Error.Question)
		}
		if len(e.Body.Error.Missing) > 0 {
			fmt.Fprintln(os.Stderr, "  missing: "+strings.Join(e.Body.Error.Missing, ", "))
		}
		if e.Body.Error.Hint != "" {
			fmt.Fprintln(os.Stderr, "  hint: "+e.Body.Error.Hint)
		}
		for _, p := range e.Body.Problems {
			fmt.Fprintf(os.Stderr, "  - %v: %v\n", p["key"], p["message"])
		}
		if status == 401 && c.token == "" {
			fmt.Fprintln(os.Stderr, "  no credential was found; pass --credentials-file FILE")
		}
		if e.Body.Error.RequestID != "" {
			fmt.Fprintln(os.Stderr, "  request: "+e.Body.Error.RequestID)
		}
		return nil, raw, exitFor(status, nil)
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		// A reply that is a JSON array or scalar is passed through as is.
		m = map[string]any{"_raw": string(raw)}
	}
	return m, raw, exitOK
}

func rootCause(err error) string {
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			return err.Error()
		}
		err = inner
	}
}

func hostOf(target string) string {
	if u, err := url.Parse(target); err == nil {
		return u.Host
	}
	return target
}

func (c *cli) simple(method, target string, body any, show func(map[string]any)) int {
	m, raw, code := c.call(method, target, body)
	if code != exitOK {
		return code
	}
	if c.opts["json"] != "" || show == nil {
		os.Stdout.Write(append(bytes.TrimSpace(raw), '\n'))
		return exitOK
	}
	show(m)
	return exitOK
}

func (c *cli) cmdVersion() int {
	v := version.Get()
	m, _, code := c.call("GET", c.api("/v1/info", nil), nil)
	if c.opts["json"] != "" {
		out := map[string]any{"client": v}
		if code == exitOK {
			out["server"] = m["version"]
		}
		raw, _ := json.Marshal(out)
		fmt.Println(string(raw))
		return code
	}
	fmt.Printf("client  %s (commit %s, %s/%s)\n", v.Release, v.Commit, v.OS, v.Arch)
	if code != exitOK {
		return code
	}
	if sv, ok := m["version"].(map[string]any); ok {
		fmt.Printf("server  %v (commit %v, %v/%v), mode %v\n", sv["release"], sv["commit"], sv["os"], sv["arch"], m["mode"])
		fmt.Printf("schema  data %v, config %v, plan %v, API %v\n", sv["data_schema"], sv["config_schema"], sv["plan_contract"], sv["api"])
	}
	return exitOK
}

func (c *cli) cmdHealth() int {
	path := "/readyz"
	if c.opts["live"] != "" {
		path = "/livez"
	}
	raw, status, err := c.do("GET", c.admin(path, nil), nil)
	if err != nil {
		return fail(exitFor(0, err), "cannot reach the diagnostics listener at %s: %v", c.adminAddr, rootCause(err))
	}
	if c.opts["json"] != "" {
		os.Stdout.Write(append(bytes.TrimSpace(raw), '\n'))
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m["status"] == nil {
		// Not a health reply at all: most often plain HTTP sent to a TLS
		// listener, or the other way round.
		hint := ""
		if strings.Contains(string(raw), "HTTPS") {
			hint = "; the diagnostics listener uses TLS: add --admin-tls"
		}
		return fail(exitDependency, "unexpected reply from %s (%d): %s%s", c.adminAddr, status, strings.TrimSpace(string(raw)), hint)
	}
	if status != 200 {
		if c.opts["json"] == "" {
			fmt.Printf("%v: %v\n", m["status"], m["reason"])
		}
		return exitDependency
	}
	if c.opts["json"] == "" {
		fmt.Println(m["status"])
	}
	return exitOK
}

func (c *cli) cmdDoctor() int {
	q := url.Values{}
	if c.opts["strict"] != "" {
		q.Set("strict", "true")
	}
	m, raw, code := c.call("POST", c.admin("/admin/v1/doctor", q), nil)
	if code != exitOK {
		return code
	}
	if c.opts["json"] != "" {
		os.Stdout.Write(append(bytes.TrimSpace(raw), '\n'))
	} else {
		checks, _ := m["checks"].([]any)
		for _, ch := range checks {
			cm, _ := ch.(map[string]any)
			req := " "
			if cm["required"] == true {
				req = "*"
			}
			fmt.Printf("%-7s %s %-22s %v\n", cm["status"], req, cm["name"], cm["detail"])
			if fix, _ := cm["fix"].(string); fix != "" && cm["status"] != "PASS" {
				fmt.Println("          fix: " + fix)
			}
			if steps, ok := cm["evidence"].([]any); ok {
				for _, s := range steps {
					sm, _ := s.(map[string]any)
					fmt.Printf("          %-15v reused tokens %v of %v prompt tokens, answer ok %v\n", sm["name"], orUnknown(sm["cached_tokens"]), sm["prompt_tokens"], sm["answer_ok"])
				}
			}
		}
		fmt.Printf("\nmode %v, strict %v (* = required in this mode)\n", m["mode"], m["strict"])
	}
	if m["ok"] != true {
		fmt.Fprintln(os.Stderr, "splicecache-cli: the doctor found problems")
		return exitValidation
	}
	return exitOK
}

func orUnknown(v any) any {
	if v == nil {
		return "unknown"
	}
	return v
}

func (c *cli) cmdAsk(cmd string, rest []string) int {
	if len(rest) != 1 {
		return fail(exitUsage, "usage: %s \"question\" (quote the question as one argument)", cmd)
	}
	body := map[string]any{"query": rest[0], "explain": c.opts["explain"] != ""}
	for opt, key := range map[string]string{"namespace": "namespace", "cache": "cache", "conversation": "conversation_id", "format": "response_format", "context-ref": "context_ref"} {
		if v := c.opts[opt]; v != "" {
			body[key] = v
		}
	}
	if d := c.opts["deadline"]; d != "" {
		dur, err := time.ParseDuration(d)
		if err != nil || dur <= 0 {
			return fail(exitUsage, "--deadline must be a duration such as 5s")
		}
		body["deadline_ms"] = int(dur / time.Millisecond)
	}
	if t := c.opts["ttl"]; t != "" {
		dur, err := time.ParseDuration(t)
		if err != nil || dur < time.Second {
			return fail(exitUsage, "--ttl must be a duration of at least 1s")
		}
		body["ttl_s"] = int(dur / time.Second)
	}
	if cmd == "plan" {
		return c.simple("POST", c.api("/v1/plan", nil), body, printPlan)
	}
	if c.opts["stream"] != "" {
		return c.stream(body)
	}
	return c.simple("POST", c.api("/v1/ask", nil), body, func(m map[string]any) { printAnswer(m, c.opts["explain"] != "") })
}

// stream follows the server-sent events of one request. Progress goes to
// standard error; only the validated final answer reaches standard output.
func (c *cli) stream(body map[string]any) int {
	body["stream"] = true
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", c.api("/v1/ask", nil), bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	client := &http.Client{Timeout: 0, Transport: c.http.Transport}
	resp, err := client.Do(req)
	if err != nil {
		return fail(exitFor(0, err), "cannot reach the server at %s: %v", c.addr, rootCause(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		fmt.Fprintf(os.Stderr, "splicecache-cli: %s\n", strings.TrimSpace(string(b)))
		return exitFor(resp.StatusCode, nil)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = line[7:]
		case strings.HasPrefix(line, "data: "):
			data := line[6:]
			switch event {
			case "final":
				if c.opts["json"] != "" {
					fmt.Println(data)
					return exitOK
				}
				var m map[string]any
				dec := json.NewDecoder(strings.NewReader(data))
				dec.UseNumber()
				dec.Decode(&m)
				printAnswer(m, c.opts["explain"] != "")
				return exitOK
			case "error":
				var e apiError
				json.Unmarshal([]byte(data), &e.Body)
				fmt.Fprintf(os.Stderr, "splicecache-cli: %s (%s)\n", e.Body.Error.Message, e.Body.Error.Code)
				if e.Body.Error.Question != "" {
					fmt.Fprintln(os.Stderr, "  the server asks: "+e.Body.Error.Question)
				}
				return exitValidation
			default:
				fmt.Fprintf(os.Stderr, "[%s] %s\n", event, data)
			}
		}
	}
	return fail(exitDependency, "the stream ended before a final answer arrived")
}

// cmdRaw sends one command to the RESP2 listener, authenticating first when a
// credential is available, and prints the reply.
func (c *cli) cmdRaw(rest []string) int {
	if len(rest) == 0 {
		return fail(exitUsage, "usage: raw COMMAND [arguments], for example: raw PING")
	}
	addr := first(c.opts["resp-addr"], os.Getenv("SPLICECACHE_RESP_ADDR"), "127.0.0.1:7411")
	var conn net.Conn
	var err error
	if c.opts["resp-tls"] != "" {
		host, _, _ := net.SplitHostPort(addr)
		conn, err = tls.DialWithDialer(&net.Dialer{Timeout: c.timeout}, "tcp", addr, &tls.Config{ServerName: host, RootCAs: c.roots, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = net.DialTimeout("tcp", addr, c.timeout)
	}
	if err != nil {
		hint := "start the server with --resp-port to enable it"
		var certErr *tls.CertificateVerificationError
		switch {
		case errors.As(err, &certErr), strings.Contains(err.Error(), "x509"):
			hint = "the server's certificate is not trusted: pass --ca-file with the certificate (or its authority)"
		case c.opts["resp-tls"] != "" && strings.Contains(err.Error(), "first record does not look like a TLS handshake"):
			hint = "the listener does not use TLS: leave out --resp-tls"
		}
		return fail(exitDependency, "cannot reach the RESP2 listener at %s: %v\n  %s", addr, rootCause(err), hint)
	}
	defer conn.Close()
	noReply := func(err error) int {
		hint := ""
		if c.opts["resp-tls"] == "" && errors.Is(err, io.EOF) {
			hint = "\n  the listener closed the connection; if it uses TLS (resp.tls), add --resp-tls"
		}
		return fail(exitFor(0, err), "no reply from %s: %v%s", addr, rootCause(err), hint)
	}
	conn.SetDeadline(time.Now().Add(c.timeout))
	rd := bufio.NewReader(conn)
	if c.token != "" {
		conn.Write(resp.AppendCommand(nil, "AUTH", c.token))
		v, err := resp.ReadValue(rd, 1<<20)
		if err != nil {
			return noReply(err)
		}
		if v.Kind == resp.Error {
			return fail(exitDenied, "%s", v.String())
		}
	}
	args := make([]any, len(rest))
	for i, a := range rest {
		args[i] = a
	}
	conn.Write(resp.AppendCommand(nil, args...))
	v, err := resp.ReadValue(rd, 64<<20)
	if err != nil {
		return noReply(err)
	}
	return printRESP(v)
}

func printRESP(v resp.Value) int {
	switch {
	case v.Kind == resp.Error:
		msg := v.String()
		fmt.Fprintln(os.Stderr, "splicecache-cli: "+msg)
		switch {
		case strings.HasPrefix(msg, "NOAUTH"), strings.HasPrefix(msg, "WRONGPASS"), strings.Contains(msg, "FORBIDDEN"):
			return exitDenied
		case strings.Contains(msg, "unknown command"), strings.Contains(msg, "usage:"):
			return exitUsage
		}
		return exitValidation
	case v.Null:
		fmt.Println("(nil)")
	case v.Kind == resp.Array:
		for _, item := range v.Arr {
			printRESP(item)
		}
	default:
		fmt.Println(v.String())
	}
	return exitOK
}

func (c *cli) cmdInvalidate() int {
	body := map[string]any{}
	if ns := c.opts["namespace"]; ns != "" {
		body["namespace"] = ns
	}
	switch {
	case c.opts["apply"] != "":
		if c.opts["source"] != "" || c.opts["dry-run"] != "" {
			return fail(exitUsage, "--apply takes only a plan id from an earlier --dry-run")
		}
		body["plan_id"] = c.opts["apply"]
		return c.simple("POST", c.admin("/admin/v1/invalidations/apply", nil), body, func(m map[string]any) {
			fmt.Printf("applied %v: %s entries removed from namespace %v (source %v)\n", m["plan_id"], num(m["removed_entries"]), m["namespace"], m["source"])
		})
	case c.opts["source"] != "" && c.opts["dry-run"] != "":
		body["source"] = c.opts["source"]
		return c.simple("POST", c.admin("/admin/v1/invalidations/preview", nil), body, func(m map[string]any) {
			fmt.Printf("plan %v\n  namespace  %v\n  source     %v (revision %s)\n  affected   %s entries\n  expires    %v\n", m["plan_id"], m["namespace"], m["source"], num(m["source_revision"]), num(m["affected_entries"]), m["expires"])
			fmt.Printf("apply with: splicecache-cli invalidate --apply %v\n", m["plan_id"])
		})
	case c.opts["source"] != "":
		return fail(exitUsage, "preview first: invalidate --source %s --dry-run, then invalidate --apply <plan_id>", c.opts["source"])
	}
	return fail(exitUsage, "usage: invalidate --source ID --dry-run | invalidate --apply PLAN_ID")
}

func (c *cli) cmdSource(rest []string) int {
	if len(rest) != 2 || (rest[0] != "get" && rest[0] != "set") {
		return fail(exitUsage, "usage: source get <id> | source set <id> --file FILE   (ids look like price/seoul/alpha or doc/my-note)")
	}
	target := c.admin("/admin/v1/sources/"+rest[1], c.ns())
	if rest[0] == "get" {
		return c.simple("GET", target, nil, nil)
	}
	if c.opts["file"] == "" {
		return fail(exitUsage, "source set needs --file FILE holding the JSON payload")
	}
	raw, err := os.ReadFile(c.opts["file"])
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	return c.simple("PUT", target, raw, func(m map[string]any) {
		fmt.Printf("%v is now revision %s in namespace %v; %s dependent entries removed\n", m["source"], num(m["revision"]), m["namespace"], num(m["removed_entries"]))
	})
}

func (c *cli) cmdConfig(rest []string) int {
	if len(rest) != 1 || (rest[0] != "check" && rest[0] != "reload") {
		return fail(exitUsage, "usage: config check | config reload")
	}
	m, raw, code := c.call("POST", c.admin("/admin/v1/config/"+rest[0], nil), nil)
	if code != exitOK {
		return code
	}
	if c.opts["json"] != "" {
		os.Stdout.Write(append(bytes.TrimSpace(raw), '\n'))
	}
	if rest[0] == "check" {
		problems, _ := m["problems"].([]any)
		if c.opts["json"] == "" {
			if len(problems) == 0 {
				where := fmt.Sprint(m["path"])
				if where == "" {
					where = "no file: built-in defaults, environment and options"
				}
				fmt.Printf("configuration is valid (%s)\n", where)
			}
			for _, p := range problems {
				pm, _ := p.(map[string]any)
				fmt.Printf("%v: %v\n", pm["key"], pm["message"])
			}
		}
		if len(problems) > 0 {
			return exitValidation
		}
		return exitOK
	}
	if c.opts["json"] == "" {
		fmt.Printf("reloaded; applied: %v\n", list(m["applied"]))
		if r := list(m["restart_required"]); r != "none" {
			fmt.Printf("changed but needs a restart: %s\n", r)
		}
		if e, _ := m["credentials_error"].(string); e != "" {
			fmt.Printf("credentials file rejected, previous table kept: %s\n", e)
		}
	}
	return exitOK
}

func list(v any) string {
	items, _ := v.([]any)
	if len(items) == 0 {
		return "none"
	}
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = fmt.Sprint(it)
	}
	return strings.Join(parts, ", ")
}

func num(v any) string {
	switch x := v.(type) {
	case nil:
		return "-"
	case json.Number:
		return x.String()
	}
	return fmt.Sprint(v)
}

func sub(m map[string]any, k string) map[string]any { s, _ := m[k].(map[string]any); return s }

func printAnswer(m map[string]any, explain bool) {
	if a, _ := m["answer"].(string); a != "" {
		fmt.Println(a)
	} else if d, ok := m["data"]; ok {
		raw, _ := json.Marshal(d)
		fmt.Println(string(raw))
	}
	if !explain {
		return
	}
	cache, work, mc := sub(m, "cache"), sub(m, "work"), sub(m, "model_cache")
	fmt.Println()
	fmt.Printf("request  %v   (%s ms)\n", m["request_id"], num(m["elapsed_ms"]))
	fmt.Printf("cache    %v: reused %s, computed %s, joined %s of %s cacheable results\n", cache["status"], num(cache["reused"]), num(cache["computed"]), num(cache["joined"]), num(cache["eligible"]))
	fmt.Printf("work     computed now %s, combined now %s, planner calls %s, model calls %s, embedding calls %s\n",
		num(work["leaf_executions"]), num(work["aggregate_ops"]), num(work["planner_calls"]), num(work["llm_calls"]), num(work["embedding_calls"]))
	fmt.Printf("model    prefix reuse %v, reused tokens %v\n", mc["status"], orUnknownTokens(mc))
	printNodes(m["nodes"])
	for _, n := range anyList(m["notes"]) {
		fmt.Printf("note     %v\n", n)
	}
	for _, d := range anyList(m["degraded"]) {
		fmt.Printf("degraded %v\n", d)
	}
}

func orUnknownTokens(mc map[string]any) any {
	if mc["cached_tokens"] == nil {
		return "n/a"
	}
	return num(mc["cached_tokens"])
}

func anyList(v any) []any { l, _ := v.([]any); return l }

func printNodes(v any) {
	nodes := anyList(v)
	if len(nodes) == 0 {
		return
	}
	fmt.Println("nodes")
	for _, n := range nodes {
		nm, _ := n.(map[string]any)
		line := fmt.Sprintf("  %-6v %-14v %-10v %-18v", nm["id"], nm["label"], nm["action"], strOr(nm["reason"], ""))
		if s := strOr(nm["source"], ""); s != "" {
			line += " " + s
		}
		if deps := anyList(nm["depends_on"]); len(deps) > 0 {
			line += " <- " + list(nm["depends_on"])
		}
		if sim := nm["similarity"]; sim != nil {
			line += " similarity " + num(sim)
		}
		fmt.Println(strings.TrimRight(line, " "))
		for _, a := range anyList(nm["assumed"]) {
			fmt.Printf("         assumed %v\n", a)
		}
		for _, r := range anyList(nm["rejected"]) {
			rm, _ := r.(map[string]any)
			fmt.Printf("         rejected candidate: %v (similarity %s)\n", rm["reason"], num(rm["similarity"]))
		}
		if e := strOr(nm["entry_id"], ""); e != "" {
			fmt.Printf("         entry %s\n", e)
		}
	}
}

func strOr(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

func printPlan(m map[string]any) {
	plan := sub(m, "plan")
	fmt.Printf("planner %v, output %v, planner calls %s\n", plan["planner"], plan["output"], num(sub(m, "work")["planner_calls"]))
	for _, n := range anyList(plan["nodes"]) {
		nm, _ := n.(map[string]any)
		args, _ := json.Marshal(nm["args"])
		line := fmt.Sprintf("  %-6v %-18v %s", nm["id"], nm["op"], args)
		if deps := anyList(nm["deps"]); len(deps) > 0 {
			line += " <- " + list(nm["deps"])
		}
		fmt.Println(line)
	}
	if src := anyList(m["sources"]); len(src) > 0 {
		fmt.Println("reads   " + list(m["sources"]))
	}
	fmt.Println("nothing was computed or stored")
}

func printTrace(m map[string]any) {
	cache, work := sub(m, "cache"), sub(m, "work")
	fmt.Printf("request  %v at %v via %v (%s ms), planner %v\n", m["request_id"], m["time"], m["interface"], num(m["elapsed_ms"]), m["planner"])
	if e := strOr(m["error"], ""); e != "" {
		fmt.Println("error    " + e)
	}
	fmt.Printf("cache    %v: reused %s, computed %s, joined %s of %s cacheable results\n", cache["status"], num(cache["reused"]), num(cache["computed"]), num(cache["joined"]), num(cache["eligible"]))
	fmt.Printf("work     computed %s, combined %s, planner calls %s, model calls %s, replans %s\n", num(work["leaf_executions"]), num(work["aggregate_ops"]), num(work["planner_calls"]), num(work["llm_calls"]), num(work["replans"]))
	if st := sub(m, "stages_us"); len(st) > 0 {
		keys := make([]string, 0, len(st))
		for k := range st {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + " " + num(st[k]) + "us"
		}
		fmt.Println("stages   " + strings.Join(parts, ", "))
	}
	printNodes(m["nodes"])
}

func printInfo(m map[string]any) {
	v, st, sem, inf := sub(m, "version"), sub(m, "storage"), sub(m, "semantic"), sub(m, "inference")
	fmt.Printf("SpliceCache %v, mode %v, status %v\n", v["release"], m["mode"], m["status"])
	fmt.Printf("storage    %v (persistent %v, %v), read consistency %v\n", st["backend"], st["persistent"], st["status"], st["read_consistency"])
	fmt.Printf("semantic   enabled %v", sem["enabled"])
	if sem["enabled"] == true {
		fmt.Printf(", %v (%v), threshold %s", sem["model"], sem["status"], num(sem["min_similarity"]))
	}
	fmt.Println()
	fmt.Printf("inference  configured %v", inf["configured"])
	if inf["configured"] == true {
		fmt.Printf(", %v %v (%v)", inf["engine"], inf["model"], inf["status"])
	}
	fmt.Printf(", prefix reuse %v\n", inf["prefix_reuse"])
	feats := sub(m, "features")
	keys := make([]string, 0, len(feats))
	for k := range feats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Println("features")
	for _, k := range keys {
		fmt.Printf("  %-28s %v\n", k, feats[k])
	}
}

func pct(v any) string {
	n, ok := v.(json.Number)
	if !ok {
		return "n/a"
	}
	f, _ := n.Float64()
	return strconv.FormatFloat(f*100, 'f', 1, 64) + "%"
}

func printStats(m map[string]any) {
	show := func(title string, s map[string]any) {
		w := sub(s, "window")
		fmt.Printf("%s (last %ss): %s requests, %s/s, errors %s (server %s), node reuse %s, p50 %s ms, p95 %s ms, p99 %s ms\n", title, num(w["window_s"]),
			num(w["requests"]), num(w["requests_per_second"]), pct(w["error_rate"]), pct(w["server_error_rate"]), pct(w["node_reuse_rate"]), num(w["p50_ms"]), num(w["p95_ms"]), num(w["p99_ms"]))
		t := sub(s, "since_start")
		fmt.Printf("  since start: %s requests, reused %s / computed %s / joined %s of %s cacheable results\n", num(t["requests"]), num(t["reused_nodes"]), num(t["computed_nodes"]), num(t["joined_nodes"]), num(t["eligible_nodes"]))
	}
	ns := sub(m, "namespace")
	show("namespace "+fmt.Sprint(ns["namespace"]), ns)
	fmt.Printf("  stored: %s entries, %s bytes of %s; index vectors %s\n", num(ns["stored_entries"]), num(ns["stored_bytes"]), num(ns["budget_bytes"]), num(ns["index_vectors"]))
	if ex := sub(ns, "executions"); len(ex) > 0 {
		keys := make([]string, 0, len(ex))
		for k := range ex {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + " " + num(ex[k])
		}
		fmt.Println("  computations run: " + strings.Join(parts, ", "))
	}
	if srv := sub(m, "server"); len(srv) > 0 {
		show("server", srv)
		fmt.Printf("  in flight %s, queued %s, namespaces %s, uptime %ss, heap %s bytes\n", num(srv["in_flight"]), num(srv["queued"]), num(srv["namespaces"]), num(srv["uptime_s"]), num(srv["heap_bytes"]))
		if d := sub(srv, "degraded"); len(d) > 0 {
			for k, v := range d {
				fmt.Printf("  degraded: %s (%v)\n", k, v)
			}
		}
	}
}

func printSlowlog(m map[string]any) {
	entries := anyList(m["entries"])
	if len(entries) == 0 {
		fmt.Println("no slow requests recorded")
		return
	}
	for _, e := range entries {
		em, _ := e.(map[string]any)
		fmt.Printf("%v  %8s ms  %-8v %v  nodes %s, computed %s, slowest stage %v\n", em["time"], num(em["duration_ms"]), em["status"], em["request_id"], num(em["nodes"]), num(em["computed"]), strOr(em["slowest_stage"], "-"))
	}
}

func printEntry(m map[string]any) {
	fmt.Printf("entry    %v\n", m["entry_id"])
	args, _ := json.Marshal(m["args"])
	fmt.Printf("what     %v v%s %s (%v)\n", m["op"], num(m["op_version"]), args, strOr(m["label"], "-"))
	state := "current"
	if m["current"] != true {
		state = "stale: " + fmt.Sprint(m["stale_reason"])
	}
	fmt.Printf("state    %v, %s, generation %s\n", m["state"], state, num(m["generation"]))
	fmt.Printf("created  %v\nexpires  %v (%s ms left)\n", m["created"], m["expires"], num(m["ttl_ms"]))
	for _, s := range anyList(m["sources"]) {
		sm, _ := s.(map[string]any)
		fmt.Printf("source   %v revision %s\n", sm["id"], num(sm["rev"]))
	}
	for _, d := range anyList(m["depends_on"]) {
		dm, _ := d.(map[string]any)
		fmt.Printf("built on %v\n", dm["key"])
	}
	for _, p := range anyList(m["used_by"]) {
		fmt.Printf("used by  %v\n", p)
	}
	fmt.Printf("size     %s bytes, cost to recompute %s us, reused %s times by this server\n", num(m["size_bytes"]), num(m["compute_cost_us"]), num(m["hits_this_process"]))
	if v, ok := m["value"]; ok {
		raw, _ := json.Marshal(v)
		fmt.Printf("value    %s\n", raw)
	}
}
