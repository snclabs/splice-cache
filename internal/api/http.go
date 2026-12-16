package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/core"
	"github.com/snclabs/splice-cache/internal/version"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = 500, []byte(`{"error":{"code":"ENCODING_FAILED","message":"the response could not be encoded","retryable":false}}`)
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(b)+1))
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	w.Write(append(b, '\n'))
}

func writeError(w http.ResponseWriter, e *core.Error) {
	if e.Status == 401 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="splicecache"`)
	}
	if e.Status == 429 || e.Status == 503 {
		w.Header().Set("Retry-After", "1")
	}
	if e.RequestID != "" {
		w.Header().Set("X-Request-Id", e.RequestID)
	}
	status := e.Status
	if status == 499 {
		status = 408
	}
	writeJSON(w, status, map[string]any{"error": e})
}

func newError(status int, code string, retryable bool, format string, a ...any) *core.Error {
	return &core.Error{Status: status, Code: code, Retryable: retryable, Message: fmt.Sprintf(format, a...)}
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// principal authenticates an HTTP request.
func (s *Server) principal(w http.ResponseWriter, r *http.Request, min core.Role) (*core.Principal, bool) {
	token := bearer(r)
	p, ok := s.Auth.Authenticate(token)
	if !ok {
		s.Svc.Metrics.AuthFailures.With(`interface="http"`).Add(1)
		if token != "" {
			s.Svc.Audit.Record("auth.failure", "unknown", map[string]any{"interface": "http", "remote": remoteHost(r.RemoteAddr)})
		}
		writeError(w, newError(401, "UNAUTHENTICATED", false, "a valid bearer token is required"))
		return nil, false
	}
	if p.Role < min {
		writeError(w, newError(403, "FORBIDDEN", false, "this operation needs the %s role", min))
		return nil, false
	}
	return p, true
}

func remoteHost(addr string) string {
	if i := strings.LastIndexByte(addr, ':'); i > 0 {
		return addr[:i]
	}
	return addr
}

func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	limit := int64(s.Svc.Config().Server.MaxRequestBytes)
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			writeError(w, newError(413, "REQUEST_TOO_LARGE", false, "the request body exceeds %d bytes", limit))
		case errors.Is(err, io.EOF):
			writeError(w, newError(400, "EMPTY_BODY", false, "a JSON body is required"))
		default:
			writeError(w, newError(400, "BAD_JSON", false, "the body is not valid: %v", err))
		}
		return false
	}
	return true
}

func (s *Server) mainMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ask", func(w http.ResponseWriter, r *http.Request) { s.handleAsk(w, r, false) })
	mux.HandleFunc("POST /v1/plan", func(w http.ResponseWriter, r *http.Request) { s.handleAsk(w, r, true) })
	mux.HandleFunc("GET /v1/requests/{id}/explain", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.principal(w, r, core.RoleReader)
		if !ok {
			return
		}
		t, e := s.Svc.Explain(r.Context(), p, r.URL.Query().Get("namespace"), r.PathValue("id"))
		if e != nil {
			writeError(w, e)
			return
		}
		writeJSON(w, 200, t)
	})
	mux.HandleFunc("GET /v1/entries/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.principal(w, r, core.RoleReader)
		if !ok {
			return
		}
		info, e := s.Svc.Entry(r.Context(), p, r.URL.Query().Get("namespace"), r.PathValue("id"))
		if e != nil {
			writeError(w, e)
			return
		}
		writeJSON(w, 200, info)
	})
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) {
		if p, ok := s.principal(w, r, core.RoleReader); ok {
			writeJSON(w, 200, s.Svc.Info(p))
		}
	})
	mux.HandleFunc("GET /v1/ping", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.principal(w, r, core.RoleReader); ok {
			writeJSON(w, 200, map[string]any{"reply": "PONG", "version": version.Release})
		}
	})
	mux.HandleFunc("GET /v1/stats", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.principal(w, r, core.RoleReader)
		if !ok {
			return
		}
		window := 5 * time.Minute
		if ws := r.URL.Query().Get("window"); ws != "" {
			d, err := time.ParseDuration(ws)
			if err != nil || d < 0 {
				writeError(w, newError(400, "BAD_WINDOW", false, "window must be a duration such as 30s, 5m or 15m"))
				return
			}
			window = d
		}
		out, e := s.Svc.Stats(r.Context(), p, r.URL.Query().Get("namespace"), window)
		if e != nil {
			writeError(w, e)
			return
		}
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET /v1/slowlog", func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.principal(w, r, core.RoleReader)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out, e := s.Svc.Slowlog(p, r.URL.Query().Get("namespace"), limit)
		if e != nil {
			writeError(w, e)
			return
		}
		writeJSON(w, 200, map[string]any{"entries": out})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, newError(404, "NO_SUCH_ROUTE", false, "no such route; see the OpenAPI document in api/openapi.yaml"))
	})
	return mux
}

func (s *Server) handleAsk(w http.ResponseWriter, r *http.Request, planOnly bool) {
	p, ok := s.principal(w, r, core.RoleReader)
	if !ok {
		return
	}
	var req core.AskRequest
	if !s.decode(w, r, &req) {
		return
	}
	req.PlanOnly = planOnly
	if !req.Stream || planOnly {
		resp, e := s.Svc.Ask(r.Context(), p, &req, "http", nil)
		if e != nil {
			writeError(w, e)
			return
		}
		raw, err := resp.JSON()
		if err != nil {
			writeError(w, newError(500, "ENCODING_FAILED", false, "the response could not be encoded"))
			return
		}
		h := w.Header()
		h.Set("X-Request-Id", resp.RequestID)
		h.Set("Content-Type", "application/json; charset=utf-8")
		h.Set("Content-Length", strconv.Itoa(len(raw)+1))
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(200)
		w.Write(append(raw, '\n'))
		return
	}
	// Server-sent events: accepted, planned, progress..., then final or error.
	// Nothing an event carries is a candidate answer; the answer appears only
	// in "final", after validation.
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, newError(500, "STREAMING_UNSUPPORTED", false, "this connection cannot stream"))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		fl.Flush()
	}
	resp, e := s.Svc.Ask(r.Context(), p, &req, "http", send)
	if e != nil {
		send("error", map[string]any{"error": e})
		return
	}
	send("final", resp)
}

func (s *Server) adminMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) {
		// Liveness reflects this process only, never a dependency.
		writeJSON(w, 200, map[string]any{"status": "alive"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ready, why := s.Ready()
		if !ready {
			writeJSON(w, 503, map[string]any{"status": "not_ready", "reason": why})
			return
		}
		writeJSON(w, 200, map[string]any{"status": "ready", "degraded": s.Svc.Degraded()})
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if !s.Svc.Config().Observability.Metrics {
			writeError(w, newError(404, "METRICS_DISABLED", false, "observability.metrics is off"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.Svc.Metrics.Write(w)
	})
	admin := func(min core.Role, f func(w http.ResponseWriter, r *http.Request, p *core.Principal)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if p, ok := s.principal(w, r, min); ok {
				f(w, r, p)
			}
		}
	}
	reply := func(w http.ResponseWriter, v any, e *core.Error) {
		if e != nil {
			writeError(w, e)
			return
		}
		writeJSON(w, 200, v)
	}
	mux.HandleFunc("POST /admin/v1/invalidations/preview", admin(core.RoleOperator, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		var body struct {
			Namespace string `json:"namespace"`
			Source    string `json:"source"`
		}
		if !s.decode(w, r, &body) {
			return
		}
		if body.Source == "" {
			writeError(w, newError(400, "MISSING_SOURCE", false, "\"source\" is required (a source id, or \"*\" for the whole namespace)"))
			return
		}
		v, e := s.Svc.PreviewInvalidation(r.Context(), p, body.Namespace, body.Source)
		reply(w, v, e)
	}))
	mux.HandleFunc("POST /admin/v1/invalidations/apply", admin(core.RoleAdmin, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		var body struct {
			Namespace string `json:"namespace"`
			PlanID    string `json:"plan_id"`
		}
		if !s.decode(w, r, &body) {
			return
		}
		v, e := s.Svc.ApplyInvalidation(r.Context(), p, body.Namespace, body.PlanID)
		reply(w, v, e)
	}))
	mux.HandleFunc("GET /admin/v1/sources/{id...}", admin(core.RoleOperator, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		v, e := s.Svc.Source(r.Context(), p, r.URL.Query().Get("namespace"), r.PathValue("id"))
		reply(w, v, e)
	}))
	mux.HandleFunc("PUT /admin/v1/sources/{id...}", admin(core.RoleAdmin, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		limit := int64(s.Svc.Config().Server.MaxRequestBytes)
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			writeError(w, newError(413, "REQUEST_TOO_LARGE", false, "the request body exceeds %d bytes", limit))
			return
		}
		v, e := s.Svc.SetSource(r.Context(), p, r.URL.Query().Get("namespace"), r.PathValue("id"), raw)
		reply(w, v, e)
	}))
	mux.HandleFunc("POST /admin/v1/index/rebuild", admin(core.RoleOperator, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		v, e := s.Svc.RebuildIndex(r.Context(), p, r.URL.Query().Get("namespace"))
		reply(w, v, e)
	}))
	mux.HandleFunc("POST /admin/v1/doctor", admin(core.RoleOperator, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		v, e := s.Svc.Doctor(r.Context(), p, r.URL.Query().Get("strict") == "true")
		reply(w, v, e)
	}))
	mux.HandleFunc("POST /admin/v1/sweep", admin(core.RoleOperator, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		expired, evicted := s.Svc.SweepOnce(r.Context())
		writeJSON(w, 200, map[string]any{"expired": expired, "evicted": evicted})
	}))
	mux.HandleFunc("POST /admin/v1/config/check", admin(core.RoleOperator, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		_, problems := s.loadConfig()
		writeJSON(w, 200, map[string]any{"ok": len(problems) == 0, "path": s.Svc.Config().Path, "problems": problems})
	}))
	mux.HandleFunc("POST /admin/v1/config/reload", admin(core.RoleAdmin, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		next, problems := s.loadConfig()
		if len(problems) > 0 {
			// The running configuration is untouched.
			s.Svc.Audit.Record("config.reload.rejected", p.ID, map[string]any{"problems": len(problems)})
			writeJSON(w, 422, map[string]any{"error": newError(422, "CONFIG_INVALID", false, "the configuration on disk is invalid; the running one was kept"), "problems": problems})
			return
		}
		merged, applied, restart := config.MergeReloadable(s.Svc.Config(), next)
		s.Svc.SetConfig(merged)
		authErr := ""
		if err := s.Auth.Reload(); err != nil {
			authErr = err.Error()
		}
		s.Svc.Audit.Record("config.reload", p.ID, map[string]any{"applied": applied, "restart_required": restart})
		writeJSON(w, 200, map[string]any{"ok": true, "applied": applied, "restart_required": restart, "credentials_error": authErr})
	}))
	mux.HandleFunc("POST /admin/v1/shutdown", admin(core.RoleAdmin, func(w http.ResponseWriter, r *http.Request, p *core.Principal) {
		var body struct {
			GraceS *int `json:"grace_s"`
		}
		if r.ContentLength != 0 && !s.decode(w, r, &body) {
			return
		}
		grace := time.Duration(s.Svc.Config().Server.GracefulShutdownS) * time.Second
		if body.GraceS != nil && *body.GraceS >= 0 {
			grace = time.Duration(*body.GraceS) * time.Second
		}
		s.Svc.Audit.Record("shutdown", p.ID, map[string]any{"grace_s": int(grace / time.Second)})
		writeJSON(w, 202, map[string]any{"status": "shutting_down", "grace_s": int(grace / time.Second)})
		go s.RequestShutdown(grace)
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, newError(404, "NO_SUCH_ROUTE", false, "no such route on the diagnostics listener"))
	})
	return mux
}

func (s *Server) loadConfig() (*config.Config, []config.Problem) {
	cur := s.Svc.Config()
	next, err := config.Load(cur.Path, s.Env, s.Flags)
	if err != nil {
		var ce *config.Error
		if errors.As(err, &ce) {
			return nil, ce.Problems
		}
		return nil, []config.Problem{{Key: "config", Message: err.Error()}}
	}
	// The frozen similarity policy is part of the configuration: a reload
	// must not silently fall back to the built-in threshold.
	if err := config.ApplySemanticPolicy(next); err != nil {
		return nil, []config.Problem{{Key: "semantic.policy_file", Message: err.Error()}}
	}
	return next, nil
}

// recoverer turns a panic in a handler into a structured 500.
func recoverer(next http.Handler, onPanic func(any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil && v != http.ErrAbortHandler {
				onPanic(v)
				writeError(w, newError(500, "INTERNAL", true, "the request failed unexpectedly"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
