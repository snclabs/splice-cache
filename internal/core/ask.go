package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/snclabs/splice-cache/internal/cache"
	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/compose"
	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/ops"
	"github.com/snclabs/splice-cache/internal/planner"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
	"github.com/snclabs/splice-cache/internal/verify"
	"github.com/snclabs/splice-cache/internal/version"
)

// AskRequest is the body of POST /v1/ask and POST /v1/plan.
type AskRequest struct {
	Query          string `json:"query"`
	Namespace      string `json:"namespace"`
	ConversationID string `json:"conversation_id"`
	ContextRef     string `json:"context_ref"`
	ResponseFormat string `json:"response_format"`
	DeadlineMs     int    `json:"deadline_ms"`
	Explain        bool   `json:"explain"`
	Stream         bool   `json:"stream"`
	Cache          string `json:"cache"`
	TTLS           int    `json:"ttl_s"`
	PlanOnly       bool   `json:"-"`
}

// CacheInfo summarises how the cacheable nodes of a request were satisfied.
type CacheInfo struct {
	Status   string `json:"status"`
	Mode     string `json:"mode"`
	Eligible int    `json:"eligible"`
	Reused   int    `json:"reused"`
	Computed int    `json:"computed"`
	Joined   int    `json:"joined"`
	// ResponseReused is set when the assembled answer of an identical earlier
	// request was reused after every entry behind it was verified again.
	ResponseReused bool `json:"response_reused,omitempty"`
}

// Work counts what a request actually cost, including the steps that remain
// when every node was reused.
type Work struct {
	PlannerCalls   int `json:"planner_calls"`
	LeafExecutions int `json:"leaf_executions"`
	AggregateOps   int `json:"aggregate_ops"`
	LLMCalls       int `json:"llm_calls"`
	EmbeddingCalls int `json:"embedding_calls"`
	Replans        int `json:"replans"`
}

// ModelCache reports engine-side prefix reuse for the request.
type ModelCache struct {
	Status       string `json:"status"`
	CachedTokens *int   `json:"cached_tokens"`
	PromptTokens *int   `json:"prompt_tokens,omitempty"`
}

// Rejection records why a candidate was not reused.
type Rejection struct {
	Reason     string  `json:"reason"`
	Similarity float64 `json:"similarity,omitempty"`
	Entry      string  `json:"entry_id,omitempty"`
}

// NodeReport explains what happened to one node.
type NodeReport struct {
	ID         string      `json:"id"`
	Label      string      `json:"label,omitempty"`
	Op         string      `json:"op"`
	DependsOn  []string    `json:"depends_on,omitempty"`
	Action     string      `json:"action"`
	Reason     string      `json:"reason,omitempty"`
	Source     string      `json:"source,omitempty"`
	Entry      string      `json:"entry_id,omitempty"`
	Similarity float64     `json:"similarity,omitempty"`
	Stored     *bool       `json:"stored,omitempty"`
	Assumed    []string    `json:"assumed,omitempty"`
	Rejected   []Rejection `json:"rejected,omitempty"`
	// Checks lists the validation stages a result found by similarity
	// passed before it was reused, in order.
	Checks []string `json:"checks,omitempty"`
}

// Response is the body of a successful ask or plan.
type Response struct {
	RequestID  string         `json:"request_id"`
	TraceID    string         `json:"trace_id"`
	Answer     string         `json:"answer"`
	Data       map[string]any `json:"data,omitempty"`
	Cache      CacheInfo      `json:"cache"`
	Work       Work           `json:"work"`
	ModelCache ModelCache     `json:"model_cache"`
	Nodes      []NodeReport   `json:"nodes,omitempty"`
	Plan       *graph.Plan    `json:"plan,omitempty"`
	Sources    []string       `json:"sources,omitempty"`
	Notes      []string       `json:"notes,omitempty"`
	Degraded   []string       `json:"degraded,omitempty"`
	ElapsedMs  float64        `json:"elapsed_ms"`

	pre []byte // pre-encoded middle of the JSON form, when the answer was reused
}

// JSON encodes the response.
func (r *Response) JSON() ([]byte, error) { return r.AppendJSON(nil) }

// AppendJSON appends the encoded response to b. A reused answer keeps its
// encoded body, so only the request id and the elapsed time are written per
// request.
func (r *Response) AppendJSON(b []byte) ([]byte, error) {
	if r.pre == nil {
		raw, err := json.Marshal(r)
		return append(b, raw...), err
	}
	b = append(b, `{"request_id":"`...)
	b = append(b, r.RequestID...)
	b = append(b, `","trace_id":"`...)
	b = append(b, r.TraceID...)
	b = append(b, `",`...)
	b = append(b, r.pre...)
	b = append(b, `,"elapsed_ms":`...)
	b = strconv.AppendFloat(b, r.ElapsedMs, 'f', -1, 64)
	return append(b, '}'), nil
}

type run struct {
	s        *Service
	p        *Principal
	req      *AskRequest
	iface    string
	id       string
	seq      uint64
	start    time.Time
	deadline time.Time
	timed    bool // record per-stage timings (any request that does more than a local lookup)
	modelRev string
	modelOK  bool // the model build is identified; model-bound results may be reused and stored
	memo     *hitMemo
	progress func(event string, data any)
	cfg      *config.Config
	sc       *scopeState
	c        *compiled
	mode     string

	epoch   int64
	rows    []*source.Row
	vals    []*graph.Value
	ents    []*store.Entry
	keys    []string
	vecs    [][]float32
	reports []NodeReport

	mu          sync.Mutex
	emitMu      sync.Mutex
	cacheInfo   CacheInfo
	work        Work
	stale       bool
	storeDown   bool
	modelCalls  int
	cachedSum   int
	promptSum   int
	cachedKnown bool
	cachedMiss  bool
	degraded    []string
	notes       []string
	stages      map[string]int
}

func validName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// Ask plans and answers one question.
func (s *Service) Ask(ctx context.Context, p *Principal, req *AskRequest, iface string, progress func(string, any)) (*Response, *Error) {
	id, seq := s.nextID("req_")
	r := &run{s: s, p: p, req: req, iface: iface, id: id, seq: seq, start: time.Now(), progress: progress, cfg: s.Config()}
	r.timed = !s.local
	s.Metrics.InFlight.Add(1)
	resp, err := r.do(ctx)
	s.Metrics.InFlight.Add(-1)
	r.finish(resp, err)
	return resp, err
}

// emit reports progress to the caller. Results computed in parallel report
// from their own goroutines, so events are handed over one at a time.
func (r *run) emit(event string, data any) {
	if r.progress != nil {
		r.emitMu.Lock()
		r.progress(event, data)
		r.emitMu.Unlock()
	}
}

// now reads the clock only for requests whose stages are being timed.
func (r *run) now() time.Time {
	if r.timed {
		return time.Now()
	}
	return time.Time{}
}

func (r *run) stage(name string, since time.Time) {
	if !r.timed || since.IsZero() {
		return
	}
	if r.stages == nil {
		r.stages = make(map[string]int, 6)
	}
	r.stages[name] += int(time.Since(since) / time.Microsecond)
}

func (r *run) do(ctx context.Context) (*Response, *Error) {
	s, cfg, req := r.s, r.cfg, r.req
	if s.draining.Load() {
		return nil, errf(503, "SHUTTING_DOWN", true, "the server is shutting down")
	}
	if strings.TrimSpace(req.Query) == "" {
		return nil, errf(400, "MISSING_QUERY", false, "\"query\" is required")
	}
	if len(req.Query) > cfg.Limits.MaxQueryBytes {
		return nil, errf(413, "QUERY_TOO_LARGE", false, "the question is %d bytes; the limit is %d", len(req.Query), cfg.Limits.MaxQueryBytes)
	}
	r.mode = req.Cache
	switch r.mode {
	case "":
		r.mode = "normal"
	case "normal", "only":
	case "bypass", "refresh":
		if r.p.Role < RoleOperator {
			return nil, errf(403, "CACHE_MODE_FORBIDDEN", false, "cache mode %q needs the operator role", r.mode)
		}
	default:
		return nil, errf(400, "BAD_CACHE_MODE", false, "cache must be normal, bypass, refresh or only")
	}
	switch req.ResponseFormat {
	case "", "text", "table", "json":
	default:
		return nil, errf(400, "BAD_RESPONSE_FORMAT", false, "response_format must be text, table or json")
	}
	ns := req.Namespace
	if ns == "" {
		ns = r.p.DefaultNamespace()
	}
	if !validName(ns) {
		return nil, errf(400, "BAD_NAMESPACE", false, "namespace may hold letters, digits, '-', '_' and '.' only")
	}
	if !r.p.Allows(ns) {
		return nil, errf(403, "NAMESPACE_FORBIDDEN", false, "this credential may not use that namespace")
	}
	if req.ConversationID != "" && !validName(req.ConversationID) {
		return nil, errf(400, "BAD_CONVERSATION_ID", false, "conversation_id may hold letters, digits, '-', '_' and '.' only")
	}
	if req.ContextRef != "" && !validName(req.ContextRef) {
		return nil, errf(400, "BAD_CONTEXT_REF", false, "context_ref must be a registered document id")
	}
	if req.TTLS < 0 {
		return nil, errf(400, "BAD_TTL", false, "ttl_s must not be negative")
	}
	sc, e := s.scopeFor(r.p, ns)
	if e != nil {
		return nil, e
	}
	r.sc = sc
	if rate := cfg.Limits.TenantRatePerS; rate > 0 {
		burst := cfg.Limits.TenantBurst
		if burst < rate {
			burst = rate
		}
		allowed := false
		shared := s.sharedLimits(cfg)
		if shared {
			ok, err := s.Store.Take(ctx, "scope:"+sc.id, float64(rate), float64(burst))
			if err != nil {
				// The store cannot count right now: count here rather than refuse.
				s.Metrics.StoreErrors.With(`op="limits"`).Add(1)
				shared = false
			} else {
				allowed = ok
			}
		}
		if !shared {
			allowed = sc.bucket.take(float64(rate), float64(burst), r.start)
		}
		if !allowed {
			return nil, errf(429, "RATE_LIMITED", true, "request rate limit reached for this namespace")
		}
	}
	timeout := time.Duration(cfg.Server.RequestTimeoutMs) * time.Millisecond
	if d := time.Duration(req.DeadlineMs) * time.Millisecond; d > 0 && d < timeout {
		timeout = d
	}
	// The deadline is armed when the request first does something that can
	// block; a lookup in the in-process store cannot.
	r.deadline = r.start.Add(timeout)
	if !s.local {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, r.deadline)
		defer cancel()
	}
	if r.progress != nil {
		r.emit("accepted", map[string]any{"request_id": r.id})
	}

	t0 := r.now()
	c, calls, e := r.plan(ctx)
	r.stage("plan", t0)
	if e != nil {
		return nil, e
	}
	r.c = c
	r.work.PlannerCalls = calls
	if r.progress != nil {
		r.emit("planned", map[string]any{"request_id": r.id, "nodes": len(c.nodes), "planner": c.plan.Planner})
	}
	if req.PlanOnly {
		return r.planOnly(), nil
	}
	for attempt := 0; ; attempt++ {
		if e := r.execute(ctx); e != nil {
			return nil, e
		}
		if !r.stale {
			break
		}
		if attempt >= cfg.Planner.MaxReplans {
			return nil, errf(409, "VERSION_CONFLICT", true, "a source changed while the answer was being computed")
		}
		r.work.Replans++
	}
	if r.p.Valid != nil && !r.p.Valid() {
		return nil, errf(403, "CREDENTIAL_REVOKED", false, "the credential was withdrawn while the request ran")
	}
	if err := ctx.Err(); err != nil {
		return nil, ctxError(err)
	}
	return r.respond(), nil
}

func ctxError(err error) *Error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errf(504, "DEADLINE_EXCEEDED", true, "the request ran out of time")
	}
	return errf(499, "CANCELLED", false, "the request was cancelled")
}

// plan returns the prepared plan of the question, from the per-scope memo
// when the question does not depend on conversation state.
func (r *run) plan(ctx context.Context) (*compiled, int, *Error) {
	s, sc, req := r.s, r.sc, r.req
	memo := req.ConversationID == "" && req.ContextRef == ""
	if memo {
		sc.mu.RLock()
		c := sc.plans[req.Query]
		sc.mu.RUnlock()
		if c != nil && c.cat == s.cat.Load() {
			return c, 0, nil
		}
	}
	var conv *planner.Conversation
	if req.ConversationID != "" {
		raw, err := s.Store.GetBlob(ctx, sc.id, "conv", req.ConversationID)
		if err != nil {
			s.Metrics.StoreErrors.With(`op="blob"`).Add(1)
		} else if raw != nil {
			conv = &planner.Conversation{}
			if json.Unmarshal(raw, conv) != nil {
				conv = nil
			}
		}
	}
	cat := s.cat.Load()
	parser := planner.Parser{Lex: cat.lex, Limits: graph.Limits{MaxNodes: r.cfg.Planner.MaxNodes, MaxDepth: r.cfg.Planner.MaxDepth}}
	res, err := parser.Parse(req.Query, conv)
	calls := 0
	switch {
	case errors.Is(err, planner.ErrNotApplicable):
		var e *Error
		mctx, cancel := context.WithDeadline(ctx, r.deadline)
		res, calls, e = s.modelPlan(mctx, r, parser.Limits)
		cancel()
		if e != nil {
			return nil, calls, e
		}
	case err != nil:
		return nil, 0, errf(422, "PLAN_REJECTED", false, "%v", err)
	}
	if res.Clarify != nil {
		return nil, calls, &Error{Status: 422, Code: "NEEDS_CLARIFICATION", Message: "the question is missing a condition the answer depends on",
			Missing: res.Clarify.Missing, Question: res.Clarify.Question, Hint: res.Clarify.Code}
	}
	c := s.compile(res.Plan, res.State, req.ContextRef)
	c.cat = cat
	if memo && !res.FollowUp {
		sum := sha256.Sum256([]byte(canon.Fold(req.Query)))
		c.shared, c.queryHash = true, hex.EncodeToString(sum[:8])
		sc.mu.Lock()
		if len(sc.plans) >= r.cfg.Limits.PlanMemoEntries {
			sc.plans = map[string]*compiled{}
		}
		sc.plans[req.Query] = c
		sc.mu.Unlock()
	}
	return c, calls, nil
}

func (s *Service) compile(p *graph.Plan, state *planner.Conversation, contextRef string) *compiled {
	c := &compiled{plan: p, state: state, nodes: make([]cnode, len(p.Nodes))}
	pos := make(map[string]int, len(p.Nodes))
	srcPos := map[string]int{}
	src := func(id string) int {
		if i, ok := srcPos[id]; ok {
			return i
		}
		srcPos[id] = len(c.sourceIDs)
		c.sourceIDs = append(c.sourceIDs, id)
		return len(c.sourceIDs) - 1
	}
	for i := range p.Nodes {
		n := &p.Nodes[i]
		pos[n.ID] = i
		cn := cnode{n: n, op: graph.Registry[n.Op]}
		for _, d := range n.Deps {
			cn.deps = append(cn.deps, pos[d])
		}
		switch n.Op {
		case "service_cost":
			cn.src = []int{src(source.PriceID(n.Str("region"), n.Str("service")))}
		case "doc_evidence":
			cn.src = []int{src(source.DocID(n.Str("doc")))}
			cn.semText = n.Str("topic")
		case "llm_answer":
			cn.semText = n.Str("question")
			if contextRef != "" {
				cn.src = []int{src(source.DocID(canon.Fold(contextRef)))}
			}
		}
		c.nodes[i] = cn
	}
	c.pureAggs = true
	for i := range c.nodes {
		if !c.nodes[i].op.Leaf && s.cacheable(c.nodes[i].op) {
			c.pureAggs = false
		}
	}
	return c
}

func (r *run) planOnly() *Response {
	c := r.c
	resp := &Response{RequestID: r.id, TraceID: r.id, Plan: c.plan, Sources: c.sourceIDs,
		Cache: CacheInfo{Status: "bypass", Mode: "plan"}, Work: r.work, ModelCache: r.s.modelCacheIdle()}
	for i := range c.nodes {
		cn := &c.nodes[i]
		action := "aggregate"
		if cn.op.Leaf {
			action = "compute_or_reuse"
		}
		if r.s.cacheable(cn.op) {
			resp.Cache.Eligible++
		}
		resp.Nodes = append(resp.Nodes, NodeReport{ID: cn.n.ID, Label: cn.n.Label, Op: cn.n.Op, DependsOn: cn.n.Deps, Action: action, Assumed: cn.n.Assumed})
	}
	resp.Notes = append(resp.Notes, "plan only: nothing was computed or stored")
	return resp
}

func (s *Service) cacheable(op *graph.Op) bool { return op.Cacheable }

// modelBound reports whether results of an operation depend on the model.
func (s *Service) modelBound(op *graph.Op) bool {
	return op.ModelBound || (op.Name == "doc_evidence" && s.Engine != nil)
}

func (r *run) sourceRefs(cn *cnode) []store.SourceRef {
	if len(cn.src) == 0 {
		return nil
	}
	refs := make([]store.SourceRef, len(cn.src))
	for k, si := range cn.src {
		refs[k].ID = r.c.sourceIDs[si]
		if row := r.rows[si]; row != nil {
			refs[k].Rev, refs[k].Digest = row.Rev, row.Digest()
		}
	}
	return refs
}

func (r *run) keyFor(ctx context.Context, i int, depDigests []string) string {
	cn := &r.c.nodes[i]
	model, prompt := "", ""
	if r.s.modelBound(cn.op) {
		if !r.modelOK {
			return "" // not cacheable while the model build is unknown
		}
		model, prompt = r.modelRev, r.s.promptIdentity(r.cfg)
	}
	var kctx any
	if r.req.ContextRef != "" && cn.op.Name == "llm_answer" {
		kctx = canon.Fold(r.req.ContextRef)
	}
	return cache.EntryKey(r.sc.id, cn.op.Name, cn.op.Version, cn.n.Args, kctx, r.sourceRefs(cn), depDigests, model, prompt)
}

// binding names the semantic partition of a node: everything that must match
// exactly before wording is even compared.
func (r *run) binding(ctx context.Context, i int) string {
	cn := &r.c.nodes[i]
	args := map[string]any{}
	for k, v := range cn.n.Args {
		if k != "topic" && k != "question" {
			args[k] = v
		}
	}
	model, prompt := "", ""
	if r.s.modelBound(cn.op) {
		model, prompt = r.modelRev, r.s.promptIdentity(r.cfg)
	}
	srcs := make([]any, 0, len(cn.src))
	for _, ref := range r.sourceRefs(cn) {
		srcs = append(srcs, []any{ref.ID, ref.Rev, ref.Digest})
	}
	return bindingOf(cn.op.Name, cn.op.Version, args, srcs, model, prompt, canon.Fold(r.req.ContextRef), r.s.embedIdentity(r.cfg))
}

func bindingOf(op string, opVersion int, args map[string]any, srcs []any, model, prompt, contextRef, embedModel string) string {
	return canon.Hex([]any{op, int64(opVersion), args, srcs, model, prompt, contextRef, int64(version.Index), embedModel})[:24]
}

func (s *Service) embedModel() string {
	if s.Embedder == nil {
		return ""
	}
	return s.Embedder.Model()
}

func (s *Service) getEntries(ctx context.Context, sc *scopeState, keys []string) ([]*store.Entry, error) {
	if s.tier == nil {
		return s.Store.Get(ctx, sc.id, keys)
	}
	now := store.NowMs()
	out := make([]*store.Entry, len(keys))
	var missKeys []string
	var missIdx []int
	for i, k := range keys {
		if e := s.tier.Get(sc.id, k, now); e != nil {
			out[i] = e
		} else {
			missKeys = append(missKeys, k)
			missIdx = append(missIdx, i)
		}
	}
	if len(missKeys) == 0 {
		return out, nil
	}
	got, err := s.Store.Get(ctx, sc.id, missKeys)
	if err != nil {
		return out, err
	}
	for j, e := range got {
		if e != nil {
			out[missIdx[j]] = e
			s.tier.Put(sc.id, e, now)
		}
	}
	return out, nil
}

func (r *run) sourceLabel(cn *cnode) string {
	if len(cn.src) == 0 {
		return ""
	}
	id := r.c.sourceIDs[cn.src[0]]
	name := id[strings.LastIndexByte(id, '/')+1:]
	var rev int64
	if row := r.rows[cn.src[0]]; row != nil {
		rev = row.Rev
	}
	return fmt.Sprintf("%s/%s/v%d", r.sc.namespace, name, rev)
}

func (r *run) reuse(i int, e *store.Entry, reason string, similarity float64) {
	cn := &r.c.nodes[i]
	e.Hit()
	r.vals[i], r.ents[i] = &e.Value, e
	rep := &r.reports[i]
	rep.Action, rep.Reason, rep.Entry, rep.Similarity = "reuse", reason, e.Key, similarity
	rep.Source = r.sourceLabel(cn)
	r.cacheInfo.Reused++
	if reason == "exact" {
		r.s.nodeExact.Add(1)
	} else {
		r.s.Metrics.Nodes.With(`action="reuse_` + reason + `"`).Add(1)
	}
}

// execute runs one attempt against one consistent view of the sources.
func (r *run) execute(ctx context.Context) *Error {
	s, sc, c := r.s, r.sc, r.c
	n := len(c.nodes)
	r.cacheInfo, r.stale, r.storeDown, r.memo = CacheInfo{Mode: r.mode}, false, false, nil
	r.work.LeafExecutions, r.work.AggregateOps = 0, 0

	t0 := r.now()
	epoch, rows, err := s.rowsFor(ctx, sc, c.sourceIDs, r.mode == "normal")
	if err != nil {
		s.markDegraded("store", err)
		// Without the store the revision of a source cannot be confirmed, so
		// only requests that read no source may be computed around the cache.
		if len(c.sourceIDs) > 0 {
			return errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable and this question depends on versioned sources")
		}
		r.storeDown = true
		r.degraded = append(r.degraded, "store")
		rows = make([]*source.Row, 0)
	} else if !s.local {
		s.clearDegraded("store")
	}
	r.epoch, r.rows = epoch, rows
	r.stage("view", t0)
	useCache := (r.mode == "normal" || r.mode == "only") && !r.storeDown
	sampled := useCache && s.sampled(r.cfg)

	// Leaf keys depend only on the plan and the revisions just read.
	model, prompt := "", ""
	r.modelRev, r.modelOK = s.modelRevision(ctx)
	if s.Engine != nil {
		model, prompt = r.modelRev, r.s.promptIdentity(r.cfg)
		if !r.modelOK {
			model = "?" // never equal to an identified build
			r.addNote("the model build could not be identified; results that depend on the model were neither reused nor stored")
		}
	}
	km := c.keys.Load()
	if km == nil || km.model != model || km.prompt != prompt || !km.sameRows(rows) {
		km = &keyMemo{revs: make([]int64, len(rows)), digests: make([]string, len(rows)), model: model, prompt: prompt, keys: make([]string, n)}
		for i, row := range rows {
			if row != nil {
				km.revs[i], km.digests[i] = row.Rev, row.Digest()
			}
		}
		for i := range c.nodes {
			if cn := &c.nodes[i]; cn.op.Leaf && s.cacheable(cn.op) {
				km.keys[i] = r.keyFor(ctx, i, nil)
			}
		}
		c.keys.Store(km)
	}

	// Fast path: an identical earlier request left its assembled answer. Look
	// its entries up again; if every one is still the same valid entry, the
	// answer stands and nothing needs to be recomputed or reformatted.
	if hm := c.hit.Load(); hm != nil && useCache && r.mode == "normal" && hm.cfg == r.cfg && r.req.ResponseFormat == "" &&
		r.cfg.Storage.ResponseCache && r.req.ConversationID == "" && s.Hooks.BeforeLeaf == nil && !sampled {
		ok := true
		now := store.NowMs()
		for i, want := range hm.ents {
			if want == nil {
				continue
			}
			var e *store.Entry
			if s.tier != nil {
				e = s.tier.Get(sc.id, km.keys[i], now)
			}
			if e == nil {
				got, err := s.Store.Get(ctx, sc.id, km.keys[i:i+1])
				if err != nil || got[0] == nil {
					ok = false
					break
				}
				e = got[0]
			}
			if e != want || e.Epoch != epoch {
				ok = false
				break
			}
		}
		if ok {
			for _, e := range hm.ents {
				if e != nil {
					e.Hit()
					s.nodeExact.Add(1)
				}
			}
			r.memo, r.reports, r.cacheInfo = hm, hm.reports, hm.cache
			return nil
		}
	}

	r.vals, r.ents = make([]*graph.Value, n), make([]*store.Entry, n)
	r.keys = km.keys
	if !c.pureAggs {
		r.keys = append([]string(nil), km.keys...) // aggregate keys are added per request
	}
	r.vecs, r.reports = nil, make([]NodeReport, n)

	var leaves, misses []int
	for i := range c.nodes {
		cn := &c.nodes[i]
		r.reports[i] = NodeReport{ID: cn.n.ID, Label: cn.n.Label, Op: cn.n.Op, DependsOn: cn.n.Deps, Assumed: cn.n.Assumed}
		if !cn.op.Leaf {
			continue
		}
		leaves = append(leaves, i)
		if r.keys[i] != "" {
			r.cacheInfo.Eligible++
		}
	}

	// Exact keys of one stage are looked up together.
	t0 = r.now()
	if useCache && len(leaves) > 0 {
		batch := make([]string, 0, len(leaves))
		for _, i := range leaves {
			if r.keys[i] != "" {
				batch = append(batch, r.keys[i])
			}
		}
		found, err := s.getEntries(ctx, sc, batch)
		if err != nil {
			s.Metrics.StoreErrors.With(`op="get"`).Add(1)
			s.markDegraded("store", err)
			return errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		k := 0
		for _, i := range leaves {
			if r.keys[i] == "" {
				misses = append(misses, i)
				continue
			}
			e := found[k]
			k++
			switch {
			case e == nil:
				r.reports[i].Reason = "no_entry"
				misses = append(misses, i)
			case e.Epoch != epoch:
				r.reports[i].Reason = "generation_changed"
				if s.tier != nil {
					s.tier.Drop(sc.id, e.Key)
				}
				misses = append(misses, i)
			default:
				r.reuse(i, e, "exact", 0)
			}
		}
	} else {
		misses = leaves
		for _, i := range leaves {
			r.reports[i].Reason = r.mode
			if r.storeDown {
				r.reports[i].Reason = "store_unavailable"
			}
		}
	}
	r.stage("lookup", t0)

	if len(misses) > 0 && s.local {
		// From here on the request may block: arm its deadline and time its stages.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, r.deadline)
		defer cancel()
		r.timed = true
	}
	if useCache && len(misses) > 0 {
		t0 = r.now()
		misses = r.semantic(ctx, misses)
		r.stage("semantic", t0)
	}

	if sampled {
		if e := r.verifyReused(ctx, leaves); e != nil {
			return e
		}
	}

	if len(misses) > 0 {
		if r.mode == "only" {
			return errf(409, "CACHE_INCOMPLETE", false, "%d of %d results are not cached and cache=only forbids computing them", len(misses), len(leaves))
		}
		t0 = r.now()
		release, e := r.gate(ctx)
		if e != nil {
			return e
		}
		e = r.computeAll(ctx, misses)
		release()
		r.stage("compute", t0)
		if e != nil {
			return e
		}
	}

	t0 = r.now()
	for i := range c.nodes {
		if c.nodes[i].op.Leaf {
			continue
		}
		if e := r.aggregate(ctx, i, useCache); e != nil {
			return e
		}
	}
	r.stage("assemble", t0)

	// Before anything computed in this attempt is released, confirm that the
	// sources it read are still current.
	if r.cacheInfo.Computed+r.cacheInfo.Joined > 0 && !r.storeDown && len(c.sourceIDs) > 0 {
		epoch2, rows2, err := s.rowsFor(ctx, sc, c.sourceIDs, false)
		if err != nil {
			return errf(503, "STORE_UNAVAILABLE", true, "the result store became unreachable before the answer could be confirmed")
		}
		if epoch2 != epoch {
			r.stale = true
		}
		for i := range rows2 {
			a, b := rows[i], rows2[i]
			if (a == nil) != (b == nil) || (a != nil && a.Rev != b.Rev) {
				r.stale = true
			}
		}
	}
	return nil
}

// verifyReused recomputes the deterministic results this request reused and
// compares them with what was stored. It is the standing check against wrong
// reuse: a mismatch is counted, the stored entry is removed, and the freshly
// computed value is used for the answer.
func (r *run) verifyReused(ctx context.Context, leaves []int) *Error {
	s := r.s
	for _, i := range leaves {
		cn, e := &r.c.nodes[i], r.ents[i]
		if e == nil || s.modelBound(cn.op) {
			continue // not reused, or not reproducible bit for bit
		}
		v, err := r.runLeaf(ctx, i)
		if err != nil {
			return err
		}
		kind := r.reports[i].Reason // "exact" or "semantic"
		if v.Digest() == e.ValueDigest && e.Value.Digest() == e.ValueDigest {
			s.Metrics.Verified.With(`kind="` + kind + `",outcome="match"`).Add(1)
			continue
		}
		s.Metrics.Verified.With(`kind="` + kind + `",outcome="mismatch"`).Add(1)
		s.Metrics.ReuseRejected.With(`reason="verification_mismatch"`).Add(1)
		if kind == "exact" {
			// The stored value itself is wrong for its own key.
			if s.Log != nil {
				s.Log.Error("a stored result differs from its recomputation; the entry was removed", "op", cn.op.Name, "entry", e.Key)
			}
			s.deleteKeys(ctx, r.sc, []string{e.Key})
		} else if s.Log != nil {
			// The entry is right for the question it was stored for; reusing
			// it for this differently worded one was the mistake.
			s.Log.Error("a result reused by resemblance differs from the recomputation for this question", "op", cn.op.Name, "entry", e.Key)
		}
		r.vals[i], r.ents[i] = v, nil
		rep := &r.reports[i]
		rep.Action, rep.Reason, rep.Entry = "compute", "verification_mismatch", ""
		r.cacheInfo.Reused--
		r.cacheInfo.Computed++
		r.work.LeafExecutions++
	}
	return nil
}

// addNote attaches an explanation to the response, once.
func (r *run) addNote(note string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range r.notes {
		if n == note {
			return
		}
	}
	r.notes = append(r.notes, note)
}

// gate bounds how much computation runs at once, per server and per tenant.
func (r *run) gate(ctx context.Context) (func(), *Error) {
	s, cfg := r.s, r.cfg
	if lim := cfg.Limits.TenantConcurrent; lim > 0 && s.sharedLimits(cfg) {
		// Counted in the store: the allowance is shared by every server.
		key := s.tenantKey(r.p.Tenant)
		ok, err := s.Store.Admit(ctx, key, r.id, lim, r.deadline.UnixMilli())
		switch {
		case err != nil:
			s.Metrics.StoreErrors.With(`op="limits"`).Add(1) // fall back to this server's count below
		case !ok:
			return nil, errf(429, "TENANT_BUSY", true, "this tenant already runs %d computations", lim)
		default:
			leave := func() { s.Store.Leave(context.WithoutCancel(ctx), key, r.id) }
			release, e := r.gateServer(ctx, 0)
			if e != nil {
				leave()
				return nil, e
			}
			return func() { release(); leave() }, nil
		}
	}
	return r.gateServer(ctx, cfg.Limits.TenantConcurrent)
}

// gateServer applies this server's own limits: the tenant allowance when it
// is counted per server (tenantLimit > 0), and the server-wide slots.
func (r *run) gateServer(ctx context.Context, tenantLimit int) (func(), *Error) {
	s, cfg := r.s, r.cfg
	if lim := int64(tenantLimit); lim > 0 {
		if r.sc.tenantInFlight.Add(1) > lim {
			r.sc.tenantInFlight.Add(-1)
			return nil, errf(429, "TENANT_BUSY", true, "this tenant already runs %d computations", lim)
		}
	} else {
		r.sc.tenantInFlight.Add(1)
	}
	select {
	case s.sem <- struct{}{}:
	default:
		if s.waiting.Add(1) > int64(cfg.Limits.QueueLimit) {
			s.waiting.Add(-1)
			r.sc.tenantInFlight.Add(-1)
			return nil, errf(429, "SERVER_BUSY", true, "the computation queue is full")
		}
		s.Metrics.Queued.Add(1)
		select {
		case s.sem <- struct{}{}:
			s.waiting.Add(-1)
			s.Metrics.Queued.Add(-1)
		case <-ctx.Done():
			s.waiting.Add(-1)
			s.Metrics.Queued.Add(-1)
			r.sc.tenantInFlight.Add(-1)
			return nil, ctxError(ctx.Err())
		}
	}
	return func() { <-s.sem; r.sc.tenantInFlight.Add(-1) }, nil
}

// semantic looks for stored results whose wording resembles a missed node and
// reuses one only if every answer-changing condition matches.
func (r *run) semantic(ctx context.Context, misses []int) []int {
	s, cfg, sc := r.s, r.cfg, r.sc
	if !cfg.Semantic.Enabled || s.Embedder == nil || r.mode != "normal" {
		return misses
	}
	var idx []int
	var texts []string
	for _, i := range misses {
		if cn := &r.c.nodes[i]; cn.op.Semantic && cn.semText != "" && r.keys[i] != "" {
			idx = append(idx, i)
			texts = append(texts, cn.semText)
		}
	}
	if len(idx) == 0 {
		return misses
	}
	s.ensureIndex(sc)
	// Declared synonyms are written out the same way before embedding and
	// before the condition check, so equivalent wordings meet.
	syn := s.synonymsOf(cfg)
	rewritten := make([]string, len(texts))
	for k, t := range texts {
		rewritten[k] = syn.Rewrite(t)
	}
	ectx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Semantic.TimeoutMs)*time.Millisecond)
	vecs, err := s.Embedder.Embed(ectx, rewritten)
	cancel()
	r.work.EmbeddingCalls++
	if err != nil || len(vecs) != len(texts) {
		// Without embeddings only exact keys are used.
		s.Metrics.Engine.With(`kind="embedding",outcome="error"`).Add(1)
		s.markDegraded("embedding", err)
		r.degraded = append(r.degraded, "embedding")
		return misses
	}
	s.Metrics.Engine.With(`kind="embedding",outcome="ok"`).Add(1)
	s.clearDegraded("embedding")
	r.vecs = make([][]float32, len(r.c.nodes))
	reused := map[int]bool{}
	now := store.NowMs()
	for k, i := range idx {
		r.vecs[i] = vecs[k]
		part := semantic.Partition(sc.id, r.binding(ctx, i))
		hits := s.Index.Search(part, vecs[k], cfg.Semantic.TopK, cfg.Semantic.MinSimilarity, now)
		if len(hits) == 0 {
			continue
		}
		want := verify.Extract(rewritten[k])
		checks := []string{stageSimilarity}
		if cfg.Semantic.RequireConditionCheck {
			checks = append(checks, stageConditions)
		}
		checks = append(checks, stageContext, stageContent)
		for _, h := range hits {
			reject := func(reason string) {
				r.reports[i].Rejected = append(r.reports[i].Rejected, Rejection{Reason: reason, Similarity: round3(h.Score), Entry: h.Key})
				s.Metrics.ReuseRejected.With(`reason="` + reason + `"`).Add(1)
			}
			if cfg.Semantic.RequireConditionCheck {
				if ok, why := verify.Compatible(want, verify.Extract(syn.Rewrite(h.Text))); !ok {
					reject(why)
					continue
				}
			}
			got, err := s.getEntries(ctx, sc, []string{h.Key})
			if err != nil {
				reject("store_unavailable")
				break
			}
			e := got[0]
			if e == nil {
				s.Index.Remove(part, h.Key)
				reject("candidate_gone")
				continue
			}
			if e.Epoch != r.epoch {
				reject("generation_changed")
				continue
			}
			if why := r.contextMismatch(i, e); why != "" {
				s.Index.Remove(part, h.Key) // the index pointed at an entry of another context
				reject(why)
				continue
			}
			if why := r.contentMismatch(i, e); why != "" {
				reject(why)
				continue
			}
			r.reuse(i, e, "semantic", round3(h.Score))
			r.reports[i].Checks = checks
			reused[i] = true
			break
		}
	}
	if len(reused) == 0 {
		return misses
	}
	rest := misses[:0]
	for _, i := range misses {
		if !reused[i] {
			rest = append(rest, i)
		}
	}
	return rest
}

func round3(f float64) float64 { return float64(int64(f*1000+0.5)) / 1000 }

// computeAll runs the missed leaves with bounded parallelism.
func (r *run) computeAll(ctx context.Context, misses []int) *Error {
	if len(misses) == 1 {
		return r.computeLeaf(ctx, misses[0])
	}
	par := r.cfg.Planner.MaxParallel
	if par > len(misses) {
		par = len(misses)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, par)
	errs := make([]*Error, len(misses))
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for k, i := range misses {
		wg.Add(1)
		slots <- struct{}{}
		go func(k, i int) {
			defer func() { <-slots; wg.Done() }()
			if errs[k] = r.computeLeaf(cctx, i); errs[k] != nil {
				cancel()
			}
		}(k, i)
	}
	wg.Wait()
	var first *Error
	for _, e := range errs {
		if e != nil && (first == nil || first.Code == "CANCELLED") {
			first = e
		}
	}
	return first
}

func (r *run) ttl(op *graph.Op) time.Duration {
	ttl := r.cfg.Storage.DefaultTTLS
	if op.TTLSeconds > 0 && op.TTLSeconds < ttl {
		ttl = op.TTLSeconds
	}
	if r.req.TTLS > 0 && r.req.TTLS < ttl {
		ttl = r.req.TTLS
	}
	return time.Duration(ttl) * time.Second
}

func estimateSize(e *store.Entry) int {
	n := 320 + len(e.Text) + len(e.Label) + len(e.Value.Text) + 4*len(e.Embedding) + 48*len(e.Sources) + 96*len(e.Deps)
	for k, v := range e.Args {
		n += len(k) + 16
		if s, ok := v.(string); ok {
			n += len(s)
		}
	}
	for _, q := range e.Value.Quotes {
		n += len(q.Text) + len(q.Doc) + 24
	}
	return n + 96*len(e.Value.Items)
}

// computeLeaf computes one missed leaf, or joins a computation of the same
// key that is already running, here or in another server process.
func (r *run) computeLeaf(ctx context.Context, i int) *Error {
	s, sc, cfg := r.s, r.sc, r.cfg
	cn := &r.c.nodes[i]
	key := r.keys[i]
	persist := key != "" && r.mode != "bypass" && !r.storeDown

	set := func(v *graph.Value, e *store.Entry, action, reason string, stored *bool) {
		r.mu.Lock()
		r.vals[i], r.ents[i] = v, e
		rep := &r.reports[i]
		rep.Action, rep.Stored = action, stored
		if reason != "" {
			rep.Reason = reason
		}
		rep.Source = r.sourceLabel(cn)
		switch action {
		case "compute":
			r.cacheInfo.Computed++
			r.work.LeafExecutions++
		case "join":
			r.cacheInfo.Joined++
		}
		r.mu.Unlock()
		s.Metrics.Nodes.With(`action="` + action + `"`).Add(1)
		if r.progress != nil {
			r.emit("progress", map[string]any{"node": cn.n.ID, "action": action})
		}
	}

	if !persist {
		v, e := r.runLeaf(ctx, i)
		if e != nil {
			return e
		}
		no := false
		set(v, nil, "compute", "", &no)
		return nil
	}

	fid := sc.id + key
	fl, leader := s.flights.Join(fid)
	if !leader {
		select {
		case <-fl.Done():
			if fl.Err != nil {
				var ce *Error
				if !errors.As(fl.Err, &ce) {
					return errf(500, "COMPUTE_FAILED", true, "%v", fl.Err)
				}
				// The leader stopped for reasons of its own request (it was
				// cancelled or ran out of time): compute here instead.
				if (ce.Code == "CANCELLED" || ce.Code == "DEADLINE_EXCEEDED") && ctx.Err() == nil {
					return r.computeLeaf(ctx, i)
				}
				own := *ce // each request reports the failure under its own id
				return &own
			}
			set(&fl.Entry.Value, fl.Entry, "join", "in_flight", nil)
			return nil
		case <-ctx.Done():
			return ctxError(ctx.Err())
		}
	}
	var entry *store.Entry
	var failure *Error
	defer func() {
		var err error
		if failure != nil {
			err = failure
		}
		s.flights.Finish(fid, fl, entry, err)
	}()

	cond := store.Cond{Epoch: r.epoch, MaxBytes: cfg.Storage.MaxNamespaceBytes, MaxEntries: cfg.Resources.MaxEntriesPerNamespace}
	unowned := false
	for _, si := range cn.src {
		id := r.c.sourceIDs[si]
		var rev int64
		if row := r.rows[si]; row != nil {
			rev = row.Rev
		}
		cond.Sources = append(cond.Sources, store.SourceCheck{ID: id, Want: rev, Base: baseRev(s.Catalog(), id)})
	}

	// A concurrent request may have stored this result between this
	// request's lookup and its taking the lead: look once more.
	if s.local && r.mode != "refresh" {
		if got, err := s.Store.Get(ctx, sc.id, []string{key}); err == nil && got[0] != nil && got[0].Epoch == r.epoch {
			entry = got[0]
			set(&entry.Value, entry, "join", "just_stored", nil)
			return nil
		}
	}

	if !s.local {
		// Another server may already own this computation.
		lease := time.Duration(cfg.Storage.LeaseTTLMs) * time.Millisecond
		deadline := time.Now().Add(time.Duration(cfg.Limits.WaitForLeaderMs) * time.Millisecond)
		wait := 15 * time.Millisecond
	acquire:
		for {
			token, held, err := s.Store.Acquire(ctx, sc.id, key, s.owner, lease)
			if err != nil {
				s.Metrics.StoreErrors.With(`op="lease"`).Add(1)
				s.markDegraded("store_writes", err)
				failure = errf(503, "STORE_UNAVAILABLE", true, "could not coordinate the computation")
				return failure
			}
			if held {
				cond.Owner, cond.Token = s.owner, token
				// A computation may outlast the lease: keep renewing it for
				// as long as this server is alive and working on it.
				// Renewal stops once the computation has run as long as any
				// request may run: a stuck owner cannot hold others off for longer.
				stop := make(chan struct{})
				holdUntil := time.Now().Add(time.Duration(cfg.Server.RequestTimeoutMs) * time.Millisecond)
				go func() {
					t := time.NewTicker(lease / 3)
					defer t.Stop()
					for {
						select {
						case <-stop:
							return
						case <-t.C:
							if (s.Hooks.Frozen != nil && s.Hooks.Frozen()) || time.Now().After(holdUntil) {
								return
							}
							rctx, cancel := context.WithTimeout(context.Background(), lease/3)
							ok, err := s.Store.Renew(rctx, sc.id, key, s.owner, token, lease)
							cancel()
							if err == nil && !ok {
								return // ownership was lost; the publish will be refused
							}
						}
					}
				}()
				defer func() {
					close(stop)
					s.Store.Release(context.WithoutCancel(ctx), sc.id, key, s.owner, token)
				}()
				break
			}
			if time.Now().After(deadline) {
				// Another server owns the computation and is slow. Rather than
				// fail, compute here; the result is answered but not stored,
				// so the owner's result is the only one written.
				unowned = true
				s.Metrics.Nodes.With(`action="compute_unowned"`).Add(1)
				break acquire
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				failure = ctxError(ctx.Err())
				return failure
			}
			if wait < 120*time.Millisecond {
				wait *= 2
			}
			if got, err := s.Store.Get(ctx, sc.id, []string{key}); err == nil && got[0] != nil && got[0].Epoch == r.epoch {
				entry = got[0]
				set(&entry.Value, entry, "join", "other_server", nil)
				return nil
			}
		}
		// Re-check after taking ownership: the previous owner may have just published.
		if !unowned && r.mode != "refresh" {
			if got, err := s.Store.Get(ctx, sc.id, []string{key}); err == nil && got[0] != nil && got[0].Epoch == r.epoch {
				entry = got[0]
				set(&entry.Value, entry, "join", "other_server", nil)
				return nil
			}
		}
	}

	began := time.Now()
	v, e := r.runLeaf(ctx, i)
	if e != nil {
		failure = e
		return e
	}
	now := store.NowMs()
	entry = &store.Entry{
		Key: key, Namespace: sc.namespace, Op: cn.op.Name, OpVersion: cn.op.Version, SchemaVersion: version.DataSchema,
		PolicyVersion: version.Policy, Label: cn.n.Label, Args: cn.n.Args, Text: cn.semText, Value: *v, ValueDigest: v.Digest(),
		Sources: r.sourceRefs(cn), CreatedMs: now, ExpiresMs: now + r.ttl(cn.op).Milliseconds(), Epoch: r.epoch,
		CostNs: int64(time.Since(began)), State: store.StateReady,
	}
	if s.modelBound(cn.op) {
		entry.Model, entry.Prompt = r.modelRev, s.promptIdentity(cfg)
	}
	if r.vecs != nil && r.vecs[i] != nil {
		entry.Embedding, entry.EmbModel, entry.IndexVersion = r.vecs[i], s.embedIdentity(cfg), version.Index
	}
	if r.req.ContextRef != "" && cn.op.Name == "llm_answer" {
		entry.Context = canon.Fold(r.req.ContextRef)
	}
	entry.Size = estimateSize(entry)
	stored := false
	switch {
	case unowned:
		set(&entry.Value, entry, "compute", "owner_slow", &stored)
		return nil
	case entry.Size > cfg.Storage.MaxEntryBytes:
		s.Metrics.PublishRefused.With(`reason="too_large"`).Add(1)
	case ctx.Err() != nil:
		// A cancelled request publishes nothing.
		failure = ctxError(ctx.Err())
		return failure
	default:
		refused, err := s.Store.Publish(ctx, sc.id, entry, cond)
		switch {
		case err != nil:
			s.Metrics.StoreErrors.With(`op="publish"`).Add(1)
			s.markDegraded("store_writes", err)
		case refused == "":
			stored = true
			if !s.local {
				s.clearDegraded("store_writes")
			}
			if s.tier != nil {
				s.tier.Put(sc.id, entry, now)
			}
			if entry.Embedding != nil {
				s.Index.Add(semantic.Partition(sc.id, r.binding(ctx, i)), key, cn.semText, entry.Embedding, entry.ExpiresMs)
			}
		default:
			s.Metrics.PublishRefused.With(`reason="` + refused + `"`).Add(1)
			if refused == store.RefusedEpoch || refused == store.RefusedSource {
				// The value was computed from a revision that is no longer current.
				r.mu.Lock()
				r.stale = true
				r.mu.Unlock()
			}
		}
	}
	set(&entry.Value, entry, "compute", "", &stored)
	return nil
}

// aggregate evaluates one non-leaf node for the current request.
func (r *run) aggregate(ctx context.Context, i int, useCache bool) *Error {
	s := r.s
	cn := &r.c.nodes[i]
	deps := make([]*graph.Value, len(cn.deps))
	for k, d := range cn.deps {
		deps[k] = r.vals[d]
	}
	rep := &r.reports[i]
	if !s.cacheable(cn.op) {
		v, err := compose.Apply(cn.n, deps)
		if err != nil {
			return errf(422, "CANNOT_COMBINE", false, "%v", err)
		}
		r.vals[i] = &v
		rep.Action = "aggregate"
		r.work.AggregateOps++
		s.Metrics.Nodes.With(`action="aggregate"`).Add(1)
		return nil
	}
	// A model-written synthesis is itself a cacheable result, keyed by the
	// content of what it was built from.
	digests := make([]string, len(deps))
	for k, d := range deps {
		digests[k] = d.Digest()
	}
	if !cn.op.Ordered {
		digests = cache.SortedCopy(digests)
	}
	key := r.keyFor(ctx, i, digests)
	r.keys[i] = key
	if key == "" {
		if r.mode == "only" {
			return errf(409, "CACHE_INCOMPLETE", false, "the combined answer cannot be cached while the model build is unknown, and cache=only forbids generating it")
		}
		useCache = false
	} else {
		r.cacheInfo.Eligible++
	}
	if useCache {
		if got, err := s.getEntries(ctx, r.sc, []string{key}); err == nil && got[0] != nil && got[0].Epoch == r.epoch {
			r.reuse(i, got[0], "exact", 0)
			return nil
		}
		if r.mode == "only" {
			return errf(409, "CACHE_INCOMPLETE", false, "the combined answer is not cached and cache=only forbids generating it")
		}
	}
	began := time.Now()
	v, e := s.runSynthesis(ctx, r, cn, deps)
	if e != nil {
		return e
	}
	r.vals[i] = v
	rep.Action = "compute"
	r.cacheInfo.Computed++
	stored := false
	if key != "" && r.mode != "bypass" && !r.storeDown && ctx.Err() == nil {
		now := store.NowMs()
		entry := &store.Entry{Key: key, Namespace: r.sc.namespace, Op: cn.op.Name, OpVersion: cn.op.Version, SchemaVersion: version.DataSchema,
			PolicyVersion: version.Policy, Label: cn.n.Label, Args: cn.n.Args, Value: *v, ValueDigest: v.Digest(), CreatedMs: now,
			ExpiresMs: now + r.ttl(cn.op).Milliseconds(), Epoch: r.epoch, CostNs: int64(time.Since(began)), State: store.StateReady,
			Model: r.modelRev, Prompt: r.s.promptIdentity(r.cfg)}
		complete := true
		for k, d := range cn.deps {
			if r.ents[d] == nil || r.keys[d] == "" {
				complete = false
				break
			}
			entry.Deps = append(entry.Deps, store.DepRef{Key: r.keys[d], Digest: deps[k].Digest()})
			// A combination must not outlive anything it was built from.
			if r.ents[d].ExpiresMs < entry.ExpiresMs {
				entry.ExpiresMs = r.ents[d].ExpiresMs
			}
		}
		entry.Size = estimateSize(entry)
		if complete && entry.Size <= r.cfg.Storage.MaxEntryBytes {
			refused, err := s.Store.Publish(ctx, r.sc.id, entry, store.Cond{Epoch: r.epoch, Deps: entry.Deps,
				MaxBytes: r.cfg.Storage.MaxNamespaceBytes, MaxEntries: r.cfg.Resources.MaxEntriesPerNamespace})
			if err != nil {
				s.Metrics.StoreErrors.With(`op="publish"`).Add(1)
			} else if refused == "" {
				stored = true
				r.ents[i] = entry
			} else {
				s.Metrics.PublishRefused.With(`reason="` + refused + `"`).Add(1)
			}
		}
	}
	rep.Stored = &stored
	return nil
}

// sameRows reports whether rows are the revisions and the content the keys
// were derived from. The content counts as well as the revision number: a
// catalog edited in place keeps revision 1 but changes the digest.
func (km *keyMemo) sameRows(rows []*source.Row) bool {
	if len(km.revs) != len(rows) {
		return false
	}
	for i, row := range rows {
		var rev int64
		var digest string
		if row != nil {
			rev, digest = row.Rev, row.Digest()
		}
		if km.revs[i] != rev || km.digests[i] != digest {
			return false
		}
	}
	return true
}

// body is the part of an encoded response that does not change between
// requests reusing the same assembled answer.
type body struct {
	Answer     string         `json:"answer"`
	Data       map[string]any `json:"data,omitempty"`
	Cache      CacheInfo      `json:"cache"`
	Work       Work           `json:"work"`
	ModelCache ModelCache     `json:"model_cache"`
	Nodes      []NodeReport   `json:"nodes,omitempty"`
}

func (r *run) respond() *Response {
	s, c := r.s, r.c
	if hm := r.memo; hm != nil {
		resp := &Response{RequestID: r.id, TraceID: r.id, Answer: hm.answer, Data: hm.data, Cache: hm.cache, ModelCache: s.modelCacheIdle()}
		which := 0
		if r.req.Explain {
			resp.Nodes, which = hm.reports, 1
		}
		resp.pre = hm.body[which]
		resp.ElapsedMs = float64(time.Since(r.start).Microseconds()) / 1000
		return resp
	}
	ci := &r.cacheInfo
	switch {
	case ci.Eligible == 0 || r.mode == "bypass" || r.storeDown:
		ci.Status = "bypass"
	case ci.Reused == ci.Eligible:
		ci.Status = "full"
	case ci.Reused == 0:
		ci.Status = "miss"
	default:
		ci.Status = "partial"
	}
	out := c.plan.Find(c.plan.Output)
	var val *graph.Value
	for i := range c.nodes {
		if c.nodes[i].n.ID == out.ID {
			val = r.vals[i]
		}
	}
	format := r.req.ResponseFormat
	if format == "" {
		format = c.plan.Format // the question itself may ask for a table; an explicit request format wins
	}
	answer, data := compose.Render(out, val, c.plan.Lang, format, s.names())
	resp := &Response{RequestID: r.id, TraceID: r.id, Answer: answer, Data: data, Cache: *ci, Work: r.work,
		ModelCache: r.modelCache(), Notes: r.notes, Degraded: r.degraded}
	if r.req.ResponseFormat == "json" {
		resp.Answer = ""
	}
	if r.req.Explain {
		resp.Nodes = r.reports
	}
	resp.ElapsedMs = float64(time.Since(r.start).Microseconds()) / 1000

	// Every result came from the store and the plan only combines them with
	// pure functions: keep the assembled answer for identical requests. It is
	// tied to these exact entries and is used again only while a fresh lookup
	// returns the same ones.
	if c.shared && c.pureAggs && r.cfg.Storage.ResponseCache && r.mode == "normal" && ci.Status == "full" &&
		r.req.ResponseFormat == "" && r.req.ConversationID == "" && len(r.notes) == 0 && len(r.degraded) == 0 {
		hm := &hitMemo{cfg: r.cfg, ents: r.ents, answer: answer, data: data, reports: r.reports, cache: *ci}
		hm.cache.ResponseReused = true
		b := body{Answer: answer, Data: data, Cache: hm.cache, ModelCache: s.modelCacheIdle()}
		plain, err1 := json.Marshal(b)
		b.Nodes = r.reports
		full, err2 := json.Marshal(b)
		if err1 == nil && err2 == nil {
			hm.body[0], hm.body[1] = plain[1:len(plain)-1], full[1:len(full)-1]
			c.hit.Store(hm)
		}
	}

	if r.req.ConversationID != "" && c.state != nil {
		// Only a completed answer confirms conditions a follow-up may inherit.
		if raw, err := json.Marshal(c.state); err == nil {
			ttl := time.Duration(r.cfg.Limits.ConversationTTLS) * time.Second
			if s.Store.PutBlob(context.Background(), r.sc.id, "conv", r.req.ConversationID, raw, ttl) != nil {
				s.Metrics.StoreErrors.With(`op="blob"`).Add(1)
			}
		}
	}
	return resp
}

func (s *Service) names() compose.Names {
	return compose.Names{
		Reading: func(label string) string {
			for _, n := range s.Catalog().Services {
				if n.Name == label {
					return n.NameKo
				}
			}
			return ""
		},
		Region: func(id, lang string) string {
			if n := s.Catalog().Region(id); n != nil {
				if lang == "ko" && n.NameKo != "" {
					return n.NameKo
				}
				return n.Name
			}
			return id
		},
	}
}

// finish records the request in the statistics, the trace buffer and, when it
// was slow, the slow log. None of them receive the question text by default.
func (r *run) finish(resp *Response, e *Error) {
	s := r.s
	elapsed := time.Since(r.start)
	status := "error"
	if resp != nil {
		status = resp.Cache.Status
	}
	if e != nil {
		e.RequestID, e.TraceID = r.id, r.id
	}
	s.requestCounter(r.iface, status).Add(1)
	s.Metrics.Duration.Observe(elapsed)
	sample := ops.Sample{Duration: elapsed, Failed: e != nil, ServerError: e != nil && e.Status >= 500,
		Eligible: r.cacheInfo.Eligible, Reused: r.cacheInfo.Reused, Computed: r.cacheInfo.Computed, Join: r.cacheInfo.Joined}
	s.Global.Record(r.start, sample)
	if r.sc != nil {
		r.sc.window.Record(r.start, sample)
	}
	if r.req.PlanOnly || r.sc == nil {
		return
	}
	queryHash := ""
	if r.c != nil && r.c.shared {
		queryHash = r.c.queryHash
	} else {
		sum := sha256.Sum256([]byte(canon.Fold(r.req.Query)))
		queryHash = hex.EncodeToString(sum[:8])
	}
	tr := &Trace{RequestID: r.id, TraceID: r.id, Time: r.start.UTC(), Interface: r.iface, QueryHash: queryHash,
		Status: status, Cache: r.cacheInfo, Work: r.work, Model: r.modelCache(), Nodes: r.reports, StagesUs: r.stages,
		ElapsedMs: float64(elapsed.Microseconds()) / 1000, scope: r.sc.id}
	tr.Cache.Status = status
	if r.c != nil {
		tr.Planner = r.c.plan.Planner
	}
	if e != nil {
		tr.Error = e.Code
	}
	if r.cfg.Observability.LogRawQueries {
		tr.Query = r.req.Query
	}
	s.traces.put(r.seq, tr)
	s.shareTrace(tr)
	if slow := r.cfg.Observability.SlowlogMs; slow > 0 && elapsed >= time.Duration(slow)*time.Millisecond {
		slowest, max := "", -1
		for k, v := range r.stages {
			if v > max {
				slowest, max = k, v
			}
		}
		s.Slow.Add(r.sc.id, ops.SlowEntry{Time: r.start.UTC(), RequestID: r.id, DurationMs: tr.ElapsedMs, Status: status,
			Planner: tr.Planner, Nodes: len(r.reports), Computed: r.cacheInfo.Computed, Slowest: slowest})
	}
}
