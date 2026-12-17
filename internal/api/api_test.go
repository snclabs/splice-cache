package api

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/core"
	"github.com/snclabs/splice-cache/internal/ops"
	"github.com/snclabs/splice-cache/internal/resp"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
)

type harness struct {
	t                    *testing.T
	srv                  *Server
	admin, reader, other string // tokens
	credFile, cfgFile    string
}

const validConfig = "version: 1\nmode: demo\nserver:\n  port: 7410\nobservability:\n  slowlog_ms: 0\n"

func start(t *testing.T) *harness { return startWith(t, nil) }

func startWith(t *testing.T, mutate func(*config.Config)) *harness {
	dir := t.TempDir()
	h := &harness{t: t, admin: NewToken(), reader: NewToken(), other: NewToken(), credFile: filepath.Join(dir, "auth"), cfgFile: filepath.Join(dir, "splicecache.yaml")}
	creds := CredentialLine("admin", "admin", "acme", "ops", []string{"*"}, h.admin) + "\n" +
		CredentialLine("app", "reader", "acme", "ops", []string{"demo"}, h.reader) + "\n" +
		CredentialLine("rival", "reader", "rival", "ops", []string{"demo"}, h.other) + "\n"
	os.WriteFile(h.credFile, []byte(creds), 0o600)
	os.WriteFile(h.cfgFile, []byte(validConfig), 0o644)
	cfg := config.Defaults(config.ModeDemo)
	cfg.Path = h.cfgFile
	cfg.Server.Port, cfg.Server.AdminPort, cfg.Resp.Port, cfg.Resp.Enabled = 0, 0, 0, true
	cfg.Auth.Required = true
	cfg.Server.MaxRequestBytes = 4096
	if mutate != nil {
		mutate(&cfg)
	}
	auth, err := NewAuthn(h.credFile)
	if err != nil {
		t.Fatal(err)
	}
	audit, _ := ops.NewAudit("", io.Discard)
	svc := core.New(core.Options{Config: &cfg, Store: store.NewMemory(), Catalog: source.Demo(), Secret: []byte("0123456789abcdef0123456789abcdef"),
		Embedder: semantic.Lexical{}, Log: ops.NewLogger(io.Discard, "text"), Audit: audit})
	h.srv = &Server{Svc: svc, Auth: auth, Log: ops.NewLogger(io.Discard, "text")}
	if err := h.srv.Start(); err != nil {
		t.Fatal(err)
	}
	h.srv.SetReady("")
	t.Cleanup(func() { h.srv.Shutdown(time.Second) })
	return h
}

func (h *harness) call(method, addr, path, token string, body any) (int, map[string]any, http.Header) {
	h.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, "http://"+addr+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	json.Unmarshal(raw, &m)
	return res.StatusCode, m, res.Header
}

func (h *harness) alpha(token string, cmds ...[]any) []resp.Value {
	h.t.Helper()
	conn, err := net.Dial("tcp", h.srv.RespAddr)
	if err != nil {
		h.t.Fatal(err)
	}
	defer conn.Close()
	var buf []byte
	if token != "" {
		cmds = append([][]any{{"AUTH", token}}, cmds...)
	}
	for _, c := range cmds {
		buf = resp.AppendCommand(buf, c...) // sent as one pipelined write
	}
	conn.Write(buf)
	rd := bufio.NewReader(conn)
	out := make([]resp.Value, len(cmds))
	for i := range cmds {
		v, err := resp.ReadValue(rd, 1<<20)
		if err != nil {
			h.t.Fatal(err)
		}
		out[i] = v
	}
	if token != "" {
		return out[1:]
	}
	return out
}

const question = "서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?"

func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// T02: the same question through HTTP and RESP gives the same answer under the
// same permission policy, and RESP accepts nothing beyond its command list.
func TestT02SameAnswerOnEveryInterface(t *testing.T) {
	h := start(t)
	status, viaHTTP, hdr := h.call("POST", h.srv.MainAddr, "/v1/ask", h.reader, map[string]any{"query": question, "namespace": "demo"})
	if status != 200 || hdr.Get("X-Request-Id") == "" {
		t.Fatalf("http: %d %v", status, viaHTTP)
	}
	out := h.alpha(h.reader, []any{"PING"}, []any{"SPLICE.ASK", question, "NAMESPACE", "demo"}, []any{"SPLICE.STATS"}, []any{"GET", "sc:v1:anything"}, []any{"FLUSHALL"}, []any{"SPLICE.ASK", question, "NAMESPACE", "prod"})
	if out[0].String() != "PONG" {
		t.Fatalf("PING: %v", out[0])
	}
	var viaRESP map[string]any
	if out[1].Kind != resp.Bulk || json.Unmarshal(out[1].Str, &viaRESP) != nil {
		t.Fatalf("SPLICE.ASK did not return a JSON bulk string: %v", out[1])
	}
	if viaRESP["answer"] != viaHTTP["answer"] || viaRESP["answer"] != "Alpha 10,000원, Beta 20,000원이며 합계는 30,000원입니다." {
		t.Errorf("answers differ: %v / %v", viaHTTP["answer"], viaRESP["answer"])
	}
	if viaRESP["cache"].(map[string]any)["status"] != "full" {
		t.Errorf("RESP did not see the entry HTTP stored: %v", viaRESP["cache"])
	}
	if out[2].Kind != resp.Bulk || !json.Valid(out[2].Str) {
		t.Errorf("SPLICE.STATS: %v", out[2])
	}
	for _, i := range []int{3, 4} {
		if out[i].Kind != resp.Error || !strings.Contains(out[i].String(), "unknown command") {
			t.Errorf("an unsupported command was not refused: %v", out[i])
		}
	}
	if out[5].Kind != resp.Error || !strings.Contains(out[5].String(), "NAMESPACE_FORBIDDEN") {
		t.Errorf("RESP applied a different namespace policy than HTTP: %v", out[5])
	}
	if status, m, _ := h.call("POST", h.srv.MainAddr, "/v1/ask", h.reader, map[string]any{"query": question, "namespace": "prod"}); status != 403 || errCode(m) != "NAMESPACE_FORBIDDEN" {
		t.Errorf("http namespace policy: %d %v", status, m)
	}
	// Unauthenticated: only AUTH, PING and QUIT answer.
	un := h.alpha("", []any{"PING"}, []any{"SPLICE.ASK", question}, []any{"AUTH", "wrong"})
	if un[0].String() != "PONG" || !strings.HasPrefix(un[1].String(), "NOAUTH") || !strings.HasPrefix(un[2].String(), "WRONGPASS") {
		t.Errorf("unauthenticated RESP: %v %v %v", un[0], un[1], un[2])
	}
	// Another tenant, same namespace name: nothing shared.
	rival := h.alpha(h.other, []any{"SPLICE.ASK", question, "NAMESPACE", "demo", "EXPLAIN"})
	var rm map[string]any
	json.Unmarshal(rival[0].Str, &rm)
	if rm["cache"].(map[string]any)["status"] != "miss" {
		t.Errorf("another tenant reused results over RESP: %v", rm["cache"])
	}
	// Explain by request id, over RESP, for a request made over HTTP.
	ex := h.alpha(h.reader, []any{"SPLICE.EXPLAIN", viaHTTP["request_id"]})
	if ex[0].Kind != resp.Bulk || !bytes.Contains(ex[0].Str, []byte(`"interface":"http"`)) {
		t.Errorf("SPLICE.EXPLAIN: %v", ex[0])
	}
	if bytes.Contains(ex[0].Str, []byte("서울")) {
		t.Error("the stored trace contains the question text although raw query logging is off")
	}
}

func TestHTTPErrorsAreStructured(t *testing.T) {
	h := start(t)
	api := h.srv.MainAddr
	cases := []struct {
		name   string
		token  string
		body   any
		status int
		code   string
	}{
		{"no credential", "", map[string]any{"query": question}, 401, "UNAUTHENTICATED"},
		{"bad credential", "sct_nope", map[string]any{"query": question}, 401, "UNAUTHENTICATED"},
		{"malformed body", h.reader, "{not json", 400, "BAD_JSON"},
		{"unknown field", h.reader, map[string]any{"query": question, "tenant": "acme"}, 400, "BAD_JSON"},
		{"missing query", h.reader, map[string]any{"namespace": "demo"}, 400, "MISSING_QUERY"},
		{"too large", h.reader, map[string]any{"query": strings.Repeat("x", 5000)}, 413, "REQUEST_TOO_LARGE"},
		{"ambiguous", h.reader, map[string]any{"query": "서울에서 Alpha와 Beta를 합쳐서 100시간 쓰면 합계는?"}, 422, "NEEDS_CLARIFICATION"},
		{"cache only", h.reader, map[string]any{"query": "서울에서 Gamma 3대를 100시간 쓰면 얼마야?", "cache": "only"}, 409, "CACHE_INCOMPLETE"},
		{"mode not allowed", h.reader, map[string]any{"query": question, "cache": "bypass"}, 403, "CACHE_MODE_FORBIDDEN"},
	}
	for _, c := range cases {
		status, m, _ := h.call("POST", api, "/v1/ask", c.token, c.body)
		e, _ := m["error"].(map[string]any)
		if status != c.status || e["code"] != c.code {
			t.Errorf("%s: got %d %v, want %d %s", c.name, status, e["code"], c.status, c.code)
			continue
		}
		if _, ok := e["retryable"].(bool); !ok || e["message"] == "" {
			t.Errorf("%s: error lacks retryable/message: %v", c.name, e)
		}
		if status == 422 && (e["question"] == "" || e["request_id"] == "") {
			t.Errorf("%s: a clarification must carry one question and the request id: %v", c.name, e)
		}
	}
	if status, m, _ := h.call("GET", api, "/v1/requests/req_missing/explain", h.reader, nil); status != 404 || errCode(m) != "NOT_FOUND" {
		t.Errorf("explain of a missing request: %d %v", status, m)
	}
	if status, _, _ := h.call("GET", api, "/v1/nope", h.reader, nil); status != 404 {
		t.Errorf("unknown route: %d", status)
	}
	// Admin routes exist only on the diagnostics listener and need the role.
	if status, _, _ := h.call("POST", api, "/admin/v1/shutdown", h.admin, nil); status != 404 {
		t.Errorf("an admin route answered on the API listener: %d", status)
	}
	if status, _, _ := h.call("POST", h.srv.AdminAddr, "/admin/v1/invalidations/preview", h.reader, map[string]any{"source": "*"}); status != 403 {
		t.Errorf("a reader reached an admin route: %d", status)
	}
	if status, m, _ := h.call("GET", h.srv.AdminAddr, "/readyz", "", nil); status != 200 || m["status"] != "ready" {
		t.Errorf("readyz: %d %v", status, m)
	}
	res, _ := http.Get("http://" + h.srv.AdminAddr + "/metrics")
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	for _, name := range []string{"splicecache_requests_total", "splicecache_nodes_total", "splicecache_request_duration_seconds_bucket", "splicecache_reuse_rejected_total", "splicecache_store_errors_total", "splicecache_model_cached_tokens_total"} {
		if !bytes.Contains(raw, []byte(name)) {
			t.Errorf("metric %s missing", name)
		}
	}
	if bytes.Contains(raw, []byte("req_")) || bytes.Contains(raw, []byte("acme")) {
		t.Error("metrics carry request ids or tenant names as labels")
	}
}

// T15: events arrive in order, the answer only in "final"; an invalid
// configuration on disk leaves the running one in force; a withdrawn
// credential stops working; shutdown drains.
func TestT15StreamingReloadAndShutdown(t *testing.T) {
	h := start(t)
	raw, _ := json.Marshal(map[string]any{"query": question, "namespace": "demo", "stream": true})
	req, _ := http.NewRequest("POST", "http://"+h.srv.MainAddr+"/v1/ask", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+h.reader)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	var final string
	sc := bufio.NewScanner(res.Body)
	last := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			last = line[7:]
			events = append(events, last)
		} else if strings.HasPrefix(line, "data: ") {
			if last == "final" {
				final = line[6:]
			} else if strings.Contains(line, "30,000") {
				t.Errorf("event %q exposed the answer before validation: %s", last, line)
			}
		}
	}
	res.Body.Close()
	got := strings.Join(events, ",")
	if !strings.HasPrefix(got, "accepted,planned,progress") || !strings.HasSuffix(got, ",final") || !strings.Contains(final, "30,000") {
		t.Errorf("event order: %s", got)
	}
	// An ambiguous question ends the stream with "error".
	raw, _ = json.Marshal(map[string]any{"query": "Alpha 한 대 100시간 얼마?", "stream": true, "namespace": "demo"})
	req, _ = http.NewRequest("POST", "http://"+h.srv.MainAddr+"/v1/ask", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+h.reader)
	res, _ = http.DefaultClient.Do(req)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !bytes.Contains(body, []byte("event: accepted")) || !bytes.Contains(body, []byte("event: error")) || bytes.Contains(body, []byte("event: final")) {
		t.Errorf("error stream: %s", body)
	}

	// Reload: a valid change applies, an invalid file is rejected whole.
	os.WriteFile(h.cfgFile, []byte(validConfig+"planner:\n  max_parallel: 7\n"), 0o644)
	if status, m, _ := h.call("POST", h.srv.AdminAddr, "/admin/v1/config/reload", h.admin, nil); status != 200 || h.srv.Svc.Config().Planner.MaxParallel != 7 {
		t.Fatalf("reload: %d %v", status, m)
	}
	os.WriteFile(h.cfgFile, []byte(validConfig+"planner:\n  max_parallel: 9\n  max_nodes: many\nbogus: 1\n"), 0o644)
	status, m, _ := h.call("POST", h.srv.AdminAddr, "/admin/v1/config/reload", h.admin, nil)
	if status != 422 || len(m["problems"].([]any)) != 2 || h.srv.Svc.Config().Planner.MaxParallel != 7 {
		t.Errorf("a broken configuration changed the running one: %d %v parallel=%d", status, m, h.srv.Svc.Config().Planner.MaxParallel)
	}
	if status, m, _ := h.call("POST", h.srv.AdminAddr, "/admin/v1/config/check", h.admin, nil); status != 200 || m["ok"] != false {
		t.Errorf("config check: %d %v", status, m)
	}

	// Withdrawing a credential takes effect on reload; a malformed file is refused.
	creds, _ := os.ReadFile(h.credFile)
	lines := strings.Split(strings.TrimSpace(string(creds)), "\n")
	os.WriteFile(h.credFile, []byte(lines[0]+"\nthis is not a credential line\n"), 0o600)
	if err := h.srv.Auth.Reload(); err == nil {
		t.Error("a malformed credentials file was accepted")
	}
	if status, _, _ := h.call("GET", h.srv.MainAddr, "/v1/ping", h.reader, nil); status != 200 {
		t.Error("a rejected credentials file disturbed the table in use")
	}
	os.WriteFile(h.credFile, []byte(lines[0]+"\n"), 0o600)
	if err := h.srv.Auth.Reload(); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := h.call("GET", h.srv.MainAddr, "/v1/ping", h.reader, nil); status != 401 {
		t.Errorf("a withdrawn credential still works: %d", status)
	}

	// Shutdown: readiness goes first, new work is refused, the listener closes.
	if status, m, _ := h.call("POST", h.srv.AdminAddr, "/admin/v1/shutdown", h.admin, map[string]any{"grace_s": 1}); status != 202 {
		t.Fatalf("shutdown: %d %v", status, m)
	}
	select {
	case g := <-h.srv.StopRequested():
		h.srv.Shutdown(g)
	case <-time.After(2 * time.Second):
		t.Fatal("no shutdown request arrived")
	}
	if ready, why := h.srv.Ready(); ready || why == "" {
		t.Error("still ready after shutdown")
	}
	if _, err := net.DialTimeout("tcp", h.srv.MainAddr, 200*time.Millisecond); err == nil {
		t.Error("the API listener is still accepting connections")
	}
}

func TestPortConflictIsExplained(t *testing.T) {
	h := start(t)
	_, port, _ := net.SplitHostPort(h.srv.MainAddr)
	cfg := config.Defaults(config.ModeDemo)
	var n int
	for _, c := range port {
		n = n*10 + int(c-'0')
	}
	cfg.Server.Port, cfg.Server.AdminPort = n, 0
	audit, _ := ops.NewAudit("", io.Discard)
	svc := core.New(core.Options{Config: &cfg, Store: store.NewMemory(), Catalog: source.Demo(), Secret: []byte("0123456789abcdef0123456789abcdef"), Audit: audit})
	second := &Server{Svc: svc, Auth: h.srv.Auth, Log: ops.NewLogger(io.Discard, "text")}
	err := second.Start()
	if err == nil || !strings.Contains(err.Error(), port) || !strings.Contains(err.Error(), "already in use") || !strings.Contains(err.Error(), "--port") {
		t.Fatalf("port conflict message: %v", err)
	}
}

// H: 500 generated request bodies, well-formed and not. Every reply must be a
// documented status with a structured error, never an internal failure.
func TestScenarioRequestBodies(t *testing.T) {
	h := start(t)
	rng := rand.New(rand.NewSource(707))
	allowed := map[int]bool{200: true, 400: true, 401: true, 403: true, 404: true, 408: true, 409: true, 413: true, 422: true, 429: true, 503: true, 504: true}
	keys := []string{"query", "namespace", "cache", "explain", "stream", "deadline_ms", "ttl_s", "response_format", "conversation_id", "context_ref", "tenant", "role", ""}
	values := []any{"", "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?", "demo", "prod", "normal", "bypass", "only", "refresh", "nonsense", true, false, 0, -1, 1, 99999999999, 1.5, nil, []any{1, "a"}, map[string]any{"x": 1}, "table", "json", "../../etc", "a\x00b", strings.Repeat("가", 3000)}
	failures, cases := 0, 0
	fail := func(format string, a ...any) {
		failures++
		if failures <= 15 {
			t.Errorf(format, a...)
		}
	}
	for i := 0; i < 500; i++ {
		cases++
		var body any
		switch rng.Intn(4) {
		case 0:
			raw := make([]byte, rng.Intn(300))
			rng.Read(raw)
			body = string(raw)
		case 1:
			body = pick2(rng, []string{"{", "[]", "null", "\"text\"", "{\"query\":", "{\"query\": 5}", "{}{}", strings.Repeat("{", 500)})
		default:
			m := map[string]any{}
			for k := 0; k < rng.Intn(6); k++ {
				m[keys[rng.Intn(len(keys))]] = values[rng.Intn(len(values))]
			}
			body = m
		}
		token := h.reader
		if rng.Intn(10) == 0 {
			token = pick2(rng, []string{"", "sct_wrong", h.admin})
		}
		path := pick2(rng, []string{"/v1/ask", "/v1/plan"})
		status, m, _ := h.call("POST", h.srv.MainAddr, path, token, body)
		if !allowed[status] {
			fail("%s %v: status %d %v", path, body, status, m)
			continue
		}
		if status != 200 {
			e, _ := m["error"].(map[string]any)
			if e == nil || e["code"] == "" || e["message"] == "" {
				fail("%s: status %d without a structured error: %v", path, status, m)
			}
		}
	}
	t.Logf("EVIDENCE scenario H request bodies: %d cases, %d failures", cases, failures)
}

func pick2(rng *rand.Rand, list []string) string { return list[rng.Intn(len(list))] }

// RESP2 listener: an idle connection is closed after resources.idle_timeout_s,
// and connections beyond resources.max_connections are not served.
func TestRESPIdleTimeoutAndConnectionLimit(t *testing.T) {
	h := startWith(t, func(c *config.Config) { c.Resources.IdleTimeoutS = 1; c.Resources.MaxConnections = 2 })
	a, _ := net.Dial("tcp", h.srv.RespAddr)
	b, _ := net.Dial("tcp", h.srv.RespAddr)
	defer a.Close()
	defer b.Close()
	ping := func(c net.Conn, wait time.Duration) error {
		c.SetDeadline(time.Now().Add(wait))
		c.Write(resp.AppendCommand(nil, "PING"))
		_, err := resp.ReadValue(bufio.NewReader(c), 1024)
		return err
	}
	if ping(a, time.Second) != nil || ping(b, time.Second) != nil {
		t.Fatal("the first two connections were not served")
	}
	// The wait must stay well below the idle timeout: once a or b is closed
	// for being idle, its slot is free and this connection is served, which
	// is correct. A wait equal to the timeout made the check racy on slow
	// machines.
	c, _ := net.Dial("tcp", h.srv.RespAddr)
	defer c.Close()
	if ping(c, 300*time.Millisecond) == nil {
		t.Error("a connection beyond max_connections was served")
	}
	time.Sleep(2500 * time.Millisecond)
	a.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := a.Read(make([]byte, 1)); err == nil {
		t.Error("an idle connection was not closed")
	}
	d, _ := net.Dial("tcp", h.srv.RespAddr)
	defer d.Close()
	if ping(d, time.Second) != nil {
		t.Error("a slot freed by an idle close was not reusable")
	}
}

// The RESP2 listener over TLS, with the CLI's own trust settings.
func TestRESPOverTLS(t *testing.T) {
	certFile, keyFile, pool := selfSigned(t)
	h := startWith(t, func(c *config.Config) {
		c.Server.TLSCertFile, c.Server.TLSKeyFile, c.Resp.TLS = certFile, keyFile, true
	})
	if h.srv.RespIO != "goroutines+tls" {
		t.Fatalf("resp io = %s", h.srv.RespIO)
	}
	conn, err := tls.Dial("tcp", h.srv.RespAddr, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write(resp.AppendCommand(nil, "AUTH", h.reader))
	conn.Write(resp.AppendCommand(nil, "SPLICE.ASK", question, "NAMESPACE", "demo"))
	rd := bufio.NewReader(conn)
	resp.ReadValue(rd, 1<<20)
	v, err := resp.ReadValue(rd, 1<<20)
	if err != nil || !strings.Contains(v.String(), "30,000") {
		t.Fatalf("over TLS: %v %v", v, err)
	}
	plain, _ := net.Dial("tcp", h.srv.RespAddr)
	defer plain.Close()
	plain.SetDeadline(time.Now().Add(time.Second))
	plain.Write(resp.AppendCommand(nil, "PING"))
	if v, err := resp.ReadValue(bufio.NewReader(plain), 1024); err == nil && v.String() == "PONG" {
		t.Error("a plain connection was served by a TLS listener")
	}
}

// selfSigned writes a certificate for 127.0.0.1 and returns its files and a
// pool that trusts it.
func selfSigned(t *testing.T) (string, string, *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), crand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "splicecache test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(crand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600)
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return certFile, keyFile, pool
}
