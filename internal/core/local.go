package core

import (
	"strconv"
	"time"

	"github.com/snclabs/splice-cache/internal/ops"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
)

// Local is the private workspace of one I/O thread (or one connection). It
// lets a hot lookup be answered without touching memory other threads write
// to: plans are remembered per thread, request ids are taken in blocks, and
// statistics are gathered here and applied to the shared counters once per
// batch of requests instead of once per request.
//
// A Local must not be used from two goroutines at once.
type Local struct {
	s      *Service
	iface  string
	plans  map[*scopeState]map[string]*compiled
	rows   []*source.Row
	idNext uint64
	idEnd  uint64
	pend   []localScope
	hits   []localHit
}

type localScope struct {
	sc    *scopeState
	batch ops.Batch
}

type localHit struct {
	e *store.Entry
	n int64
}

// NewLocal returns a workspace for one I/O thread serving iface.
func (s *Service) NewLocal(iface string) *Local {
	return &Local{s: s, iface: iface, plans: map[*scopeState]map[string]*compiled{}}
}

func (l *Local) nextSeq() uint64 {
	if l.idNext == l.idEnd {
		const block = 256
		l.idEnd = l.s.idSeq.Add(block)
		l.idNext = l.idEnd - block
	}
	l.idNext++
	return l.idNext
}

func (l *Local) plan(sc *scopeState, query []byte) *compiled {
	m := l.plans[sc]
	if c := m[string(query)]; c != nil {
		return c
	}
	sc.mu.RLock()
	c := sc.plans[string(query)]
	sc.mu.RUnlock()
	if c == nil {
		return nil
	}
	if m == nil {
		m = map[string]*compiled{}
		l.plans[sc] = m
	}
	if len(m) >= 8192 {
		clear(m)
	}
	m[string(query)] = c
	return c
}

// lazyTrace is the record of a request answered by AskLocal. The full trace
// is built from it only if somebody asks for the explanation.
type lazyTrace struct {
	seq       uint64
	at        time.Time
	elapsedNs int64
	iface     string
	memo      *hitMemo
	c         *compiled
	sc        *scopeState
}

// AppendAnswer answers a plain question (no options) if memory alone can
// answer it, appending the encoded response to dst. It reports ok == false,
// having changed nothing, when the question needs the full path; the caller
// then uses Ask.
//
// Nothing is taken on trust here. The current generation and source
// revisions are read, compared with the ones the stored keys were derived
// from, and every entry behind the answer is checked to be alive, unexpired
// and of the current generation. What is skipped is only what cannot have
// changed: re-deriving identical keys and re-formatting an identical answer.
func (l *Local) AppendAnswer(dst []byte, p *Principal, query []byte) (out []byte, ok bool) {
	s := l.s
	cfg := s.Config()
	if s.draining.Load() || len(query) == 0 || len(query) > cfg.Limits.MaxQueryBytes || !cfg.Storage.ResponseCache ||
		s.Hooks.BeforeLeaf != nil || cfg.Limits.TenantRatePerS > 0 {
		return dst, false
	}
	// Sampled verification needs the full path: leave every n-th request to it.
	// (the next tick of the shared counter is the one the full path samples on)
	// Fast-path answers count toward the sampling rate like any other; when
	// this request's turn comes it is handed to the full path, which owes it
	// a sample.
	if n := uint64(cfg.Observability.VerifySampleRate); n > 0 && s.verifySeq.Add(1)%n == 0 {
		s.verifyOwed.Add(1)
		return dst, false
	}
	start := time.Now()
	ns := p.DefaultNamespace()
	if !p.Allows(ns) {
		return dst, false
	}
	sc, e := s.scopeFor(p, ns)
	if e != nil {
		return dst, false
	}
	c := l.plan(sc, query)
	if c == nil {
		return dst, false
	}
	hm, km := c.hit.Load(), c.keys.Load()
	if hm == nil || km == nil || hm.cfg != cfg {
		return dst, false
	}
	if s.Engine != nil {
		rev := s.modelRev.Load()
		if rev == nil || start.Unix()-s.revAt.Load() >= 60 || *rev != km.model || cfg.Inference.PromptRevision != km.prompt {
			return dst, false
		}
	}

	// The current view of the sources this plan reads.
	n := len(c.sourceIDs)
	if cap(l.rows) < n {
		l.rows = make([]*source.Row, n)
	}
	rows := l.rows[:n]
	var epoch int64
	switch {
	case sc.mem != nil:
		epoch = sc.mem.Read(c.sourceIDs, rows)
		for i, id := range c.sourceIDs {
			if rows[i] == nil {
				rows[i] = s.Catalog.Rows[id]
			}
		}
	default:
		// A shared store: only a view confirmed recently enough for the
		// configured consistency may be used without asking the store.
		v := sc.view.Load()
		if cfg.Storage.ReadConsistency != "bounded" || v == nil || start.Sub(v.at) >= time.Duration(cfg.Storage.BoundedStalenessMs)*time.Millisecond {
			return dst, false
		}
		epoch = v.epoch
		for i, id := range c.sourceIDs {
			row, known := v.rows[id]
			if !known {
				return dst, false
			}
			rows[i] = row
		}
	}
	if !sameRevs(km.revs, rows) {
		return dst, false
	}
	nowMs := store.NowMs()
	for _, ent := range hm.ents {
		if ent != nil && (ent.Retired() || ent.ExpiresMs <= nowMs || ent.Epoch != epoch) {
			return dst, false
		}
	}
	if p.Valid != nil && !p.Valid() {
		return dst, false
	}

	seq := l.nextSeq()
	elapsed := time.Since(start)
	dst = append(dst, `{"request_id":"req_`...)
	dst = append(dst, s.idPrefix...)
	dst = strconv.AppendUint(dst, seq, 16)
	dst = append(dst, `","trace_id":"req_`...)
	dst = append(dst, s.idPrefix...)
	dst = strconv.AppendUint(dst, seq, 16)
	dst = append(dst, `",`...)
	dst = append(dst, hm.body[0]...)
	dst = append(dst, `,"elapsed_ms":`...)
	dst = strconv.AppendFloat(dst, float64(elapsed.Microseconds())/1000, 'f', -1, 64)
	dst = append(dst, '}')

	s.traces.putLazy(&lazyTrace{seq: seq, at: start, elapsedNs: int64(elapsed), iface: l.iface, memo: hm, c: c, sc: sc})
	l.record(sc, elapsed, hm)
	return dst, true
}

func (l *Local) record(sc *scopeState, elapsed time.Duration, hm *hitMemo) {
	var ls *localScope
	for i := range l.pend {
		if l.pend[i].sc == sc {
			ls = &l.pend[i]
			break
		}
	}
	if ls == nil {
		l.pend = append(l.pend, localScope{sc: sc})
		ls = &l.pend[len(l.pend)-1]
	}
	ls.batch.Add(elapsed, hm.cache.Eligible, hm.cache.Reused)
next:
	for _, e := range hm.ents {
		if e == nil {
			continue
		}
		for i := range l.hits {
			if l.hits[i].e == e {
				l.hits[i].n++
				continue next
			}
		}
		l.hits = append(l.hits, localHit{e, 1})
	}
	if len(l.hits) > 256 {
		l.Flush()
	}
}

// Flush applies the gathered statistics to the shared counters. Call it when
// a batch of requests has been answered.
func (l *Local) Flush() {
	if len(l.pend) == 0 {
		return
	}
	s := l.s
	now := time.Now()
	for i := range l.pend {
		b := &l.pend[i].batch
		l.pend[i].sc.window.RecordBatch(now, b)
		s.Global.RecordBatch(now, b)
		s.Metrics.Duration.Merge(b)
		s.requestCounter(l.iface, "full").Add(b.Requests)
		s.nodeExact.Add(b.Reused)
	}
	for _, h := range l.hits {
		h.e.AddHits(h.n)
	}
	l.pend, l.hits = l.pend[:0], l.hits[:0]
}

// build turns the compact record into the trace an explanation shows.
func (t *lazyTrace) build(s *Service) *Trace {
	id := "req_" + s.idPrefix + strconv.FormatUint(t.seq, 16)
	return &Trace{RequestID: id, TraceID: id, Time: t.at.UTC(), Interface: t.iface, QueryHash: t.c.queryHash, Planner: t.c.plan.Planner,
		Status: "full", Cache: t.memo.cache, Model: s.modelCacheIdle(), Nodes: t.memo.reports,
		ElapsedMs: float64(t.elapsedNs/1000) / 1000, scope: t.sc.id}
}
