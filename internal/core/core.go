// Package core is the single executor behind every interface. HTTP, the RESP
// listener and the CLI all end up in Service.Ask, so they share one plan, one
// permission policy and one set of counters.
package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/snclabs/splice-cache/internal/cache"
	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/ops"
	"github.com/snclabs/splice-cache/internal/planner"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
	"github.com/snclabs/splice-cache/internal/verify"
)

// Role orders what a caller may do.
type Role int

// Roles, least to most privileged.
const (
	RoleReader Role = iota + 1
	RoleOperator
	RoleAdmin
)

func (r Role) String() string {
	switch r {
	case RoleReader:
		return "reader"
	case RoleOperator:
		return "operator"
	case RoleAdmin:
		return "admin"
	}
	return "none"
}

// ParseRole reads a role name.
func ParseRole(s string) (Role, bool) {
	switch s {
	case "reader":
		return RoleReader, true
	case "operator":
		return RoleOperator, true
	case "admin":
		return RoleAdmin, true
	}
	return 0, false
}

// Principal is an authenticated caller. Tenant and access group always come
// from the server's credential record, never from the request.
type Principal struct {
	ID         string
	Role       Role
	Tenant     string
	Group      string
	Namespaces []string // "*" allows any
	// Valid reports whether the credential is still accepted; it is asked
	// again right before a response is released.
	Valid func() bool

	scopes atomic.Pointer[[]scopeRef] // scopes this principal already resolved
}

type scopeRef struct {
	namespace string
	epoch     int
	sc        *scopeState
}

// Allows reports whether the principal may use a namespace.
func (p *Principal) Allows(ns string) bool {
	for _, n := range p.Namespaces {
		if n == "*" || n == ns {
			return true
		}
	}
	return false
}

// DefaultNamespace is the namespace used when a request names none.
func (p *Principal) DefaultNamespace() string {
	if len(p.Namespaces) > 0 && p.Namespaces[0] != "*" {
		return p.Namespaces[0]
	}
	return "default"
}

// Error is the structured failure every interface returns.
type Error struct {
	Status    int      `json:"-"`
	Code      string   `json:"code"`
	Message   string   `json:"message"`
	RequestID string   `json:"request_id,omitempty"`
	TraceID   string   `json:"trace_id,omitempty"`
	Retryable bool     `json:"retryable"`
	Hint      string   `json:"hint,omitempty"`
	Missing   []string `json:"missing_fields,omitempty"`
	Question  string   `json:"question,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func errf(status int, code string, retryable bool, format string, a ...any) *Error {
	return &Error{Status: status, Code: code, Retryable: retryable, Message: fmt.Sprintf(format, a...)}
}

// Hooks let tests hold a computation at a precise point. They are nil in
// production builds of the server.
type Hooks struct {
	BeforeLeaf func(n *graph.Node)
	// Frozen makes the process behave as if it had stopped: it no longer
	// renews the ownership of computations it started.
	Frozen func() bool
}

// Service executes questions.
type Service struct {
	cfg     atomic.Pointer[config.Config]
	Store   store.Store
	local   bool
	tier    *cache.Tier
	cat     atomic.Pointer[catalogState]
	catFile atomic.Pointer[catalogFile]
	genFP   atomic.Pointer[genFingerprint]
	secret  []byte
	flights *cache.Flights

	Embedder semantic.Embedder
	Index    *semantic.Index
	Engine   engine.Engine
	modelRev atomic.Pointer[string]
	revAt    atomic.Int64 // when modelRev was last confirmed, unix seconds

	Metrics *ops.Metrics
	Global  ops.Window
	Slow    *ops.SlowLog
	Audit   *ops.Audit
	Log     *ops.Logger

	scopes  sync.Map // scope id -> *scopeState
	nScopes atomic.Int64
	traces  *traceRing
	// traceQueue feeds the writer that shares traces through a remote store.
	traceQueue chan *Trace

	idPrefix string
	idSeq    atomic.Uint64
	owner    string

	sem      chan struct{}
	waiting  atomic.Int64
	draining atomic.Bool
	degraded sync.Map // dependency -> reason

	verifySeq  atomic.Uint64 // every request that could be sampled counts here once
	verifyOwed atomic.Int64  // samples the fast path handed to the full path
	tenantLoad sync.Map      // tenant -> *atomic.Int64, computations running in this process
	synonyms   atomic.Pointer[synonymsFor]
	counterMu  sync.RWMutex
	counters   map[counterKey]*atomic.Uint64
	nodeExact  *atomic.Uint64

	kvVerified atomic.Int32 // 0 unknown, 1 verified, 2 failed
	started    time.Time
	Hooks      Hooks
}

// Options configures a Service.
type Options struct {
	Config   *config.Config
	Store    store.Store
	Catalog  *source.Catalog
	Secret   []byte
	Embedder semantic.Embedder
	Engine   engine.Engine
	Log      *ops.Logger
	Audit    *ops.Audit
	TierSize int64
}

// New assembles a Service.
func New(o Options) *Service {
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	s := &Service{
		Store: o.Store, secret: o.Secret,
		flights: cache.NewFlights(), Embedder: o.Embedder, Index: semantic.NewIndex(0), Engine: o.Engine,
		Metrics: ops.NewMetrics(), Slow: ops.NewSlowLog(o.Config.Limits.SlowlogBufferSize),
		Audit: o.Audit, Log: o.Log, traces: newTraceRing(o.Config.Limits.TraceBufferSize),
		idPrefix: hex.EncodeToString(rnd[:4]), owner: hex.EncodeToString(rnd[:]),
		sem: make(chan struct{}, o.Config.Limits.MaxConcurrent), started: time.Now(),
	}
	s.cfg.Store(o.Config)
	s.cat.Store(newCatalogState(o.Catalog, time.Time{}))
	s.traces.owner = s
	s.counters = map[counterKey]*atomic.Uint64{}
	s.nodeExact = s.Metrics.Nodes.With(`action="reuse_exact"`)
	_, s.local = o.Store.(*store.Memory)
	if !s.local && o.TierSize > 0 {
		s.tier = cache.NewTier(o.TierSize)
	}
	if !s.local {
		s.traceQueue = make(chan *Trace, 1024)
		go s.traceWriter()
	}
	s.Metrics.Gauge("splicecache_flights", "Computations in progress.", func() float64 { return float64(s.flights.Active()) })
	s.Metrics.Gauge("splicecache_scopes", "Scopes seen by this process.", func() float64 { return float64(s.nScopes.Load()) })
	s.Metrics.Gauge("splicecache_index_vectors", "Vectors in the candidate index.", func() float64 { return float64(s.Index.Count("")) })
	s.Metrics.Gauge("splicecache_degraded", "Dependencies currently degraded.", func() float64 {
		n := 0
		s.degraded.Range(func(_, _ any) bool { n++; return true })
		return float64(n)
	})
	if s.tier != nil {
		s.Metrics.Gauge("splicecache_local_tier_bytes", "Bytes held by the local tier.", func() float64 { return float64(s.tier.Bytes()) })
	}
	if we, ok := o.Store.(store.WriteEvictions); ok {
		s.Metrics.RemovedExtra = func() map[string]uint64 {
			return map[string]uint64{`cause="evicted_on_write"`: we.EvictedOnWrite()}
		}
	}
	if m, ok := o.Store.(*store.Memory); ok {
		s.Metrics.Gauge("splicecache_cache_bytes", "Bytes held by the in-process store.", func() float64 { return float64(m.TotalBytes()) })
	}
	return s
}

// Config returns the current settings.
func (s *Service) Config() *config.Config { return s.cfg.Load() }

// SetConfig swaps the settings atomically.
func (s *Service) SetConfig(c *config.Config) { s.cfg.Store(c) }

// Drain stops accepting new work.
func (s *Service) Drain() { s.draining.Store(true) }

// Draining reports whether the service is shutting down.
func (s *Service) Draining() bool { return s.draining.Load() }

// sampled reports whether this request should re-verify the stored results
// it reuses (observability.verify_sample_rate).
func (s *Service) sampled(cfg *config.Config) bool {
	n := uint64(cfg.Observability.VerifySampleRate)
	if n == 0 {
		return false
	}
	// A request the fast path stepped aside for, because its turn had come,
	// is owed a sample: take it before counting this request.
	for {
		owed := s.verifyOwed.Load()
		if owed == 0 {
			break
		}
		if s.verifyOwed.CompareAndSwap(owed, owed-1) {
			return true
		}
	}
	return s.verifySeq.Add(1)%n == 0
}

type synonymsFor struct {
	cfg *config.Config
	syn *verify.Synonyms
}

// synonymsOf returns the declared synonyms of a configuration, built once
// per configuration.
func (s *Service) synonymsOf(cfg *config.Config) *verify.Synonyms {
	if cur := s.synonyms.Load(); cur != nil && cur.cfg == cfg {
		return cur.syn
	}
	syn, err := verify.NewSynonyms(cfg.Semantic.Synonyms)
	if err != nil {
		if s.Log != nil {
			s.Log.Error("synonyms ignored", "error", err.Error())
		}
		syn, _ = verify.NewSynonyms(nil)
	}
	s.synonyms.Store(&synonymsFor{cfg, syn})
	return syn
}

// embedIdentity names the vector space of the index: the embedding model and
// the synonyms texts are rewritten with before embedding.
func (s *Service) embedIdentity(cfg *config.Config) string {
	id := s.embedModel()
	if d := s.synonymsOf(cfg).Digest(); d != "" {
		id += "#" + d
	}
	return id
}

// sharedLimits reports whether tenant limits are counted in the store, so
// that every server using the store shares them.
func (s *Service) sharedLimits(cfg *config.Config) bool {
	switch cfg.Limits.Enforcement {
	case "cluster":
		return true
	case "server":
		return false
	}
	return !s.local
}

// tenantKey names a tenant in the store without revealing its name.
func (s *Service) tenantKey(tenant string) string {
	return "tenant:" + canon.MAC(s.secret, []any{"tenant-limits", tenant})[:24]
}

func (s *Service) newID(prefix string) string {
	id, _ := s.nextID(prefix)
	return id
}

func (s *Service) nextID(prefix string) (string, uint64) {
	seq := s.idSeq.Add(1)
	return prefix + s.idPrefix + strconv.FormatUint(seq, 16), seq
}

type counterKey struct{ iface, status string }

// requestCounter returns the request counter of an interface and outcome
// without building its label string on every request.
func (s *Service) requestCounter(iface, status string) *atomic.Uint64 {
	k := counterKey{iface, status}
	s.counterMu.RLock()
	c := s.counters[k]
	s.counterMu.RUnlock()
	if c != nil {
		return c
	}
	c = s.Metrics.Requests.With(`interface="` + iface + `",status="` + status + `"`)
	s.counterMu.Lock()
	s.counters[k] = c
	s.counterMu.Unlock()
	return c
}

// compiled is a plan prepared for repeated execution.
type compiled struct {
	plan      *graph.Plan
	state     *planner.Conversation
	nodes     []cnode
	sourceIDs []string

	// Set for plans kept in the per-scope memo and therefore shared by requests.
	shared    bool
	queryHash string
	pureAggs  bool // no aggregate of this plan is itself cacheable
	// cat is the catalog the plan was read with. A memoized plan is used
	// only while that catalog is current: a reloaded catalog may rename,
	// add or remove what the question's words resolve to.
	cat  *catalogState
	keys atomic.Pointer[keyMemo]
	hit  atomic.Pointer[hitMemo]
}

// keyMemo holds the entry keys of a plan's leaves for one set of source
// revisions. Keys are a pure function of those inputs, so they are derived
// once per revision set instead of once per request.
type keyMemo struct {
	revs          []int64
	digests       []string
	model, prompt string
	keys          []string
}

// hitMemo is the assembled answer of a plan for one exact set of stored
// entries. A later request may use it only after looking those entries up
// again and finding the very same ones still valid: every source revision,
// generation and deadline is re-checked on each request, only the arithmetic
// and formatting are not repeated.
type hitMemo struct {
	cfg     *config.Config
	ents    []*store.Entry
	answer  string
	data    map[string]any
	reports []NodeReport
	cache   CacheInfo
	body    [2][]byte // response JSON between the ids and elapsed_ms: plain, with nodes
}

type cnode struct {
	n       *graph.Node
	op      *graph.Op
	deps    []int
	src     []int  // indexes into compiled.sourceIDs
	semText string // text matched by meaning when the exact key misses
}

type viewSnap struct {
	at    time.Time
	epoch int64
	rows  map[string]*source.Row
}

// scopeState is what this process remembers about one scope.
type scopeState struct {
	id, namespace, tenant string
	window                ops.Window
	mu                    sync.RWMutex
	plans                 map[string]*compiled
	execs                 sync.Map // "op/label" -> *atomic.Uint64
	view                  atomic.Pointer[viewSnap]
	indexState            atomic.Int32 // 0 not loaded, 1 loading, 2 loaded
	tenantInFlight        *atomic.Int64
	bucket                *tokenBucket
	owner                 *Service
	mem                   *store.MemView // lock-free view, when the store is in-process
}

type tokenBucket struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (b *tokenBucket) take(rate, burst float64, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last.IsZero() {
		b.tokens = burst
	} else {
		b.tokens += now.Sub(b.last).Seconds() * rate
		if b.tokens > burst {
			b.tokens = burst
		}
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (s *Service) scopeFor(p *Principal, namespace string) (*scopeState, *Error) {
	cfg := s.Config()
	// Deriving a scope id costs a keyed hash; a principal resolves the same
	// few namespaces over and over, so remember them on the principal.
	if list := p.scopes.Load(); list != nil {
		for i := range *list {
			if r := &(*list)[i]; r.namespace == namespace && r.epoch == cfg.Auth.PolicyEpoch && r.sc.owner == s {
				return r.sc, nil
			}
		}
	}
	id := cache.ScopeID(s.secret, p.Tenant, p.Group, cfg.Auth.PolicyEpoch, namespace)
	var sc *scopeState
	if v, ok := s.scopes.Load(id); ok {
		sc = v.(*scopeState)
	} else {
		if int(s.nScopes.Load()) >= cfg.Resources.MaxNamespaces {
			return nil, errf(429, "NAMESPACE_LIMIT", false, "this server already tracks %d namespaces", cfg.Resources.MaxNamespaces)
		}
		load, _ := s.tenantLoad.LoadOrStore(p.Tenant, new(atomic.Int64))
		sc = &scopeState{id: id, namespace: namespace, tenant: p.Tenant, plans: map[string]*compiled{},
			tenantInFlight: load.(*atomic.Int64), bucket: &tokenBucket{}, owner: s}
		if m, ok := s.Store.(*store.Memory); ok {
			sc.mem = m.Viewer(id)
		}
		if v, loaded := s.scopes.LoadOrStore(id, sc); loaded {
			sc = v.(*scopeState)
		} else {
			s.nScopes.Add(1)
		}
	}
	var next []scopeRef
	if list := p.scopes.Load(); list != nil && len(*list) < 16 {
		next = append(next, *list...)
	}
	next = append(next, scopeRef{namespace, cfg.Auth.PolicyEpoch, sc})
	p.scopes.Store(&next)
	return sc, nil
}

func (sc *scopeState) countExec(label string) {
	if c, ok := sc.execs.Load(label); ok {
		c.(*atomic.Uint64).Add(1)
		return
	}
	c, _ := sc.execs.LoadOrStore(label, new(atomic.Uint64))
	c.(*atomic.Uint64).Add(1)
}

// rowsFor returns the current invalidation generation and source rows of a
// scope: what the store holds, falling back to the catalog's first revision.
func (s *Service) rowsFor(ctx context.Context, sc *scopeState, ids []string, allowStale bool) (int64, []*source.Row, error) {
	cfg := s.Config()
	if allowStale && !s.local && cfg.Storage.ReadConsistency == "bounded" {
		if v := sc.view.Load(); v != nil && time.Since(v.at) < time.Duration(cfg.Storage.BoundedStalenessMs)*time.Millisecond {
			rows := make([]*source.Row, len(ids))
			complete := true
			for i, id := range ids {
				r, ok := v.rows[id]
				if !ok {
					complete = false
					break
				}
				rows[i] = r
			}
			if complete {
				return v.epoch, rows, nil
			}
		}
	}
	epoch, rows, err := s.Store.View(ctx, sc.id, ids)
	if err != nil {
		s.Metrics.StoreErrors.With(`op="view"`).Add(1)
		return 0, nil, err
	}
	for i, id := range ids {
		if rows[i] == nil {
			rows[i] = s.Catalog().Rows[id]
		}
	}
	if !s.local && cfg.Storage.ReadConsistency == "bounded" {
		snap := &viewSnap{at: time.Now(), epoch: epoch, rows: make(map[string]*source.Row, len(ids))}
		if old := sc.view.Load(); old != nil && old.epoch == epoch && time.Since(old.at) < time.Duration(cfg.Storage.BoundedStalenessMs)*time.Millisecond {
			for k, v := range old.rows {
				snap.rows[k] = v
			}
			snap.at = old.at
		}
		for i, id := range ids {
			snap.rows[id] = rows[i]
		}
		sc.view.Store(snap)
	}
	return epoch, rows, nil
}

func baseRev(c *source.Catalog, id string) int64 {
	if r := c.Rows[id]; r != nil {
		return r.Rev
	}
	return 0
}

// Trace is the sanitized record of one request. It never holds the question
// text unless raw query logging was switched on explicitly.
type Trace struct {
	RequestID string         `json:"request_id"`
	TraceID   string         `json:"trace_id"`
	Time      time.Time      `json:"time"`
	Interface string         `json:"interface"`
	Query     string         `json:"query,omitempty"`
	QueryHash string         `json:"query_sha256"`
	Planner   string         `json:"planner"`
	Status    string         `json:"status"`
	Error     string         `json:"error,omitempty"`
	Cache     CacheInfo      `json:"cache"`
	Work      Work           `json:"work"`
	Model     ModelCache     `json:"model_cache"`
	Nodes     []NodeReport   `json:"nodes"`
	StagesUs  map[string]int `json:"stages_us,omitempty"`
	ElapsedMs float64        `json:"elapsed_ms"`
	scope     string
}

// traceRing keeps the most recent traces without a lock: a request id carries
// its sequence number, which is also its slot.
type traceRing struct {
	slots []atomic.Pointer[Trace]
	lazy  []atomic.Pointer[lazyTrace]
	owner *Service
}

func (r *traceRing) putLazy(t *lazyTrace) { r.lazy[t.seq%uint64(len(r.lazy))].Store(t) }

func newTraceRing(n int) *traceRing {
	if n <= 0 {
		n = 1024
	}
	return &traceRing{slots: make([]atomic.Pointer[Trace], n), lazy: make([]atomic.Pointer[lazyTrace], n)}
}

func (r *traceRing) put(seq uint64, t *Trace) { r.slots[seq%uint64(len(r.slots))].Store(t) }

func (r *traceRing) get(id string) *Trace {
	// "req_" + 8 hex characters of process prefix + hexadecimal sequence
	if len(id) <= 12 {
		return nil
	}
	seq, err := strconv.ParseUint(id[12:], 16, 64)
	if err != nil {
		return nil
	}
	if t := r.slots[seq%uint64(len(r.slots))].Load(); t != nil && t.RequestID == id {
		return t
	}
	if t := r.lazy[seq%uint64(len(r.lazy))].Load(); t != nil && t.seq == seq && r.owner != nil {
		if full := t.build(r.owner); full.RequestID == id {
			return full
		}
	}
	return nil
}
