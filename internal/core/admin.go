package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
	"github.com/snclabs/splice-cache/internal/version"
)

func (s *Service) markDegraded(dep string, err error) {
	msg := "unavailable"
	if err != nil {
		msg = err.Error()
	}
	if _, loaded := s.degraded.Swap(dep, msg); !loaded && s.Log != nil {
		s.Log.Warn("dependency degraded", "dependency", dep, "reason", msg)
	}
}

func (s *Service) clearDegraded(dep string) {
	if _, was := s.degraded.LoadAndDelete(dep); was && s.Log != nil {
		s.Log.Info("dependency recovered", "dependency", dep)
	}
}

// Degraded lists dependencies currently failing.
func (s *Service) Degraded() map[string]string {
	out := map[string]string{}
	s.degraded.Range(func(k, v any) bool { out[k.(string)] = v.(string); return true })
	return out
}

// shareTrace copies a trace to the store so another server of the same
// deployment can explain it. It is best effort and never blocks a request.
func (s *Service) shareTrace(t *Trace) {
	if s.traceQueue == nil {
		return
	}
	select {
	case s.traceQueue <- t:
	default:
	}
}

func (s *Service) traceWriter() {
	for tr := range s.traceQueue {
		raw, _ := json.Marshal(tr)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		ttl := time.Duration(s.Config().Observability.TraceTTLS) * time.Second
		if s.Store.PutBlob(ctx, tr.scope, "trace", tr.RequestID, raw, ttl) != nil {
			s.Metrics.StoreErrors.With(`op="trace"`).Add(1)
		}
		cancel()
	}
}

func (s *Service) scopeOf(p *Principal, namespace string) (*scopeState, *Error) {
	if namespace == "" {
		namespace = p.DefaultNamespace()
	}
	if !validName(namespace) {
		return nil, errf(400, "BAD_NAMESPACE", false, "namespace may hold letters, digits, '-', '_' and '.' only")
	}
	if !p.Allows(namespace) {
		return nil, errf(403, "NAMESPACE_FORBIDDEN", false, "this credential may not use that namespace")
	}
	return s.scopeFor(p, namespace)
}

// Explain returns the record of a request. A request of another scope is
// indistinguishable from one that does not exist.
func (s *Service) Explain(ctx context.Context, p *Principal, namespace, id string) (*Trace, *Error) {
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	if t := s.traces.get(id); t != nil && t.scope == sc.id {
		return t, nil
	}
	if !s.local && validName(id) {
		if raw, err := s.Store.GetBlob(ctx, sc.id, "trace", id); err == nil && raw != nil {
			var t Trace
			if json.Unmarshal(raw, &t) == nil {
				return &t, nil
			}
		}
	}
	return nil, errf(404, "NOT_FOUND", false, "no such request in this namespace (records are kept for a short time)")
}

// EntryInfo is the metadata of a stored result.
type EntryInfo struct {
	ID        string            `json:"entry_id"`
	Namespace string            `json:"namespace"`
	Op        string            `json:"op"`
	OpVersion int               `json:"op_version"`
	Label     string            `json:"label,omitempty"`
	Args      map[string]any    `json:"args,omitempty"`
	Sources   []store.SourceRef `json:"sources,omitempty"`
	Deps      []store.DepRef    `json:"depends_on,omitempty"`
	Parents   []string          `json:"used_by,omitempty"`
	State     string            `json:"state"`
	Created   time.Time         `json:"created"`
	Expires   time.Time         `json:"expires"`
	TTLMs     int64             `json:"ttl_ms"`
	Epoch     int64             `json:"generation"`
	Current   bool              `json:"current"`
	Stale     string            `json:"stale_reason,omitempty"`
	Size      int               `json:"size_bytes"`
	CostUs    int64             `json:"compute_cost_us"`
	Hits      int64             `json:"hits_this_process"`
	Schema    int               `json:"schema"`
	Policy    int               `json:"policy"`
	Model     string            `json:"model_revision,omitempty"`
	Value     *graph.Value      `json:"value,omitempty"`
}

// Entry returns the metadata of a stored result in the caller's scope.
func (s *Service) Entry(ctx context.Context, p *Principal, namespace, id string) (*EntryInfo, *Error) {
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	if len(id) != 64 {
		return nil, errf(404, "NOT_FOUND", false, "no such entry in this namespace")
	}
	got, err := s.Store.Get(ctx, sc.id, []string{id})
	if err != nil {
		return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
	}
	ent := got[0]
	if ent == nil {
		return nil, errf(404, "NOT_FOUND", false, "no such entry in this namespace")
	}
	info := &EntryInfo{ID: ent.Key, Namespace: sc.namespace, Op: ent.Op, OpVersion: ent.OpVersion, Label: ent.Label, Args: ent.Args,
		Sources: ent.Sources, Deps: ent.Deps, State: ent.State, Created: time.UnixMilli(ent.CreatedMs).UTC(),
		Expires: time.UnixMilli(ent.ExpiresMs).UTC(), TTLMs: ent.ExpiresMs - store.NowMs(), Epoch: ent.Epoch, Current: true,
		Size: ent.Size, CostUs: ent.CostNs / 1000, Hits: ent.Hits(), Schema: ent.SchemaVersion, Policy: ent.PolicyVersion, Model: ent.Model}
	ids := make([]string, len(ent.Sources))
	for i, src := range ent.Sources {
		ids[i] = src.ID
	}
	if epoch, rows, err := s.rowsFor(ctx, sc, ids, false); err == nil {
		if epoch != ent.Epoch {
			info.Current, info.Stale = false, "generation_changed"
		}
		for i, src := range ent.Sources {
			if rows[i] == nil || rows[i].Rev != src.Rev {
				info.Current, info.Stale = false, "source_changed:"+src.ID
			}
		}
	}
	info.Parents, _ = s.Store.Parents(ctx, sc.id, ent.Key)
	if p.Role >= RoleOperator {
		info.Value = &ent.Value
	}
	return info, nil
}

// InvalidationPlan is a previewed invalidation. Applying it re-checks that
// nothing it was computed from has moved.
type InvalidationPlan struct {
	ID        string    `json:"plan_id"`
	Namespace string    `json:"namespace"`
	Source    string    `json:"source"`
	SourceRev int64     `json:"source_revision"`
	Epoch     int64     `json:"generation"`
	Affected  int       `json:"affected_entries"`
	Truncated bool      `json:"affected_truncated"`
	Sample    []string  `json:"sample_entries,omitempty"`
	Expires   time.Time `json:"expires"`
	By        string    `json:"created_by"`
	Scope     string    `json:"scope_wide"`
}

const affectedCap = 20000

func (s *Service) affected(ctx context.Context, sc *scopeState, sourceID string) ([]string, bool, error) {
	keys, err := s.Store.Dependents(ctx, sc.id, sourceID, affectedCap)
	if err != nil {
		return nil, false, err
	}
	return s.withConsumers(ctx, sc, keys)
}

// withConsumers extends keys with every result built on them, transitively.
func (s *Service) withConsumers(ctx context.Context, sc *scopeState, keys []string) ([]string, bool, error) {
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		seen[k] = true
	}
	// Follow consumers so everything built on an affected result goes too.
	for i := 0; i < len(keys) && len(keys) < affectedCap; i++ {
		parents, err := s.Store.Parents(ctx, sc.id, keys[i])
		if err != nil {
			return nil, false, err
		}
		for _, pk := range parents {
			if !seen[pk] {
				seen[pk] = true
				keys = append(keys, pk)
			}
		}
	}
	return keys, len(keys) >= affectedCap, nil
}

// PreviewInvalidation reports what invalidating a source ("*" for the whole
// namespace) would remove, and issues a short-lived plan for applying it.
func (s *Service) PreviewInvalidation(ctx context.Context, p *Principal, namespace, sourceID string) (*InvalidationPlan, *Error) {
	if p.Role < RoleOperator {
		return nil, errf(403, "FORBIDDEN", false, "previewing an invalidation needs the operator role")
	}
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	cfg := s.Config()
	plan := &InvalidationPlan{ID: s.newID("inv_"), Namespace: sc.namespace, Source: sourceID, By: p.ID,
		Expires: time.Now().Add(time.Duration(cfg.Limits.PreviewTTLS) * time.Second).UTC(), Scope: "no"}
	if sourceID == "*" {
		epoch, _, err := s.rowsFor(ctx, sc, nil, false)
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		_, n, _ := s.Store.Usage(ctx, sc.id)
		plan.Epoch, plan.Affected, plan.Scope = epoch, int(n), "yes"
	} else {
		epoch, rows, err := s.rowsFor(ctx, sc, []string{sourceID}, false)
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		if rows[0] == nil {
			return nil, errf(404, "NOT_FOUND", false, "no such source in this namespace")
		}
		keys, truncated, err := s.affected(ctx, sc, sourceID)
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		plan.Epoch, plan.SourceRev, plan.Affected, plan.Truncated = epoch, rows[0].Rev, len(keys), truncated
		if len(keys) > 5 {
			keys = keys[:5]
		}
		plan.Sample = keys
	}
	raw, _ := json.Marshal(plan)
	if err := s.Store.PutBlob(ctx, sc.id, "invalidation", plan.ID, raw, time.Duration(cfg.Limits.PreviewTTLS)*time.Second); err != nil {
		return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
	}
	return plan, nil
}

// ApplyInvalidation carries out a previewed plan if the generation and source
// revision it was computed against are still current.
func (s *Service) ApplyInvalidation(ctx context.Context, p *Principal, namespace, planID string) (map[string]any, *Error) {
	if p.Role < RoleAdmin {
		return nil, errf(403, "FORBIDDEN", false, "applying an invalidation needs the admin role")
	}
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	if !validName(planID) {
		return nil, errf(404, "PLAN_NOT_FOUND", false, "no such invalidation plan (plans expire quickly; preview again)")
	}
	raw, err := s.Store.GetBlob(ctx, sc.id, "invalidation", planID)
	if err != nil {
		return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
	}
	if raw == nil {
		return nil, errf(404, "PLAN_NOT_FOUND", false, "no such invalidation plan (plans expire quickly; preview again)")
	}
	var plan InvalidationPlan
	if json.Unmarshal(raw, &plan) != nil {
		return nil, errf(404, "PLAN_NOT_FOUND", false, "the invalidation plan cannot be read; preview again")
	}
	out := map[string]any{"plan_id": plan.ID, "namespace": sc.namespace, "source": plan.Source}
	stale := func() *Error {
		_ = s.Store.DelBlob(ctx, sc.id, "invalidation", planID)
		return errf(409, "PLAN_STALE", false, "the namespace changed after this plan was previewed; preview again")
	}
	if plan.Source == "*" {
		epoch, _, err := s.rowsFor(ctx, sc, nil, false)
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		if epoch != plan.Epoch {
			return nil, stale()
		}
		// The generation moves first; entries of the old one can no longer
		// be read and are removed in batches afterwards.
		newEpoch, err := s.Store.BumpEpoch(ctx, sc.id)
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		sc.view.Store(nil)
		if s.tier != nil {
			s.tier.DropScope(sc.id)
		}
		s.Index.DropScope(sc.id)
		removed := s.purgeGeneration(ctx, sc, newEpoch)
		out["generation"], out["removed_entries"] = newEpoch, removed
	} else {
		epoch, rows, err := s.rowsFor(ctx, sc, []string{plan.Source}, false)
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		if epoch != plan.Epoch || rows[0] == nil || rows[0].Rev != plan.SourceRev {
			return nil, stale()
		}
		keys, _, err := s.affected(ctx, sc, plan.Source)
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		rev, err := s.Store.SetSource(ctx, sc.id, plan.Source, rows[0].Data, baseRev(s.Catalog(), plan.Source))
		if err != nil {
			return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
		}
		sc.view.Store(nil)
		out["source_revision"], out["removed_entries"] = rev, s.deleteKeys(ctx, sc, keys)
	}
	_ = s.Store.DelBlob(ctx, sc.id, "invalidation", planID)
	s.Metrics.Removed.With(`cause="invalidated"`).Add(uint64(out["removed_entries"].(int)))
	s.Audit.Record("invalidation.apply", p.ID, map[string]any{"namespace": sc.namespace, "source": plan.Source, "removed": out["removed_entries"]})
	return out, nil
}

func (s *Service) deleteKeys(ctx context.Context, sc *scopeState, keys []string) int {
	removed := 0
	for len(keys) > 0 {
		n := len(keys)
		if n > 500 {
			n = 500
		}
		if d, err := s.Store.Delete(ctx, sc.id, keys[:n]); err == nil {
			removed += d
		} else {
			s.Metrics.StoreErrors.With(`op="delete"`).Add(1)
		}
		if s.tier != nil {
			for _, k := range keys[:n] {
				s.tier.Drop(sc.id, k)
			}
		}
		keys = keys[n:]
	}
	return removed
}

func (s *Service) purgeGeneration(ctx context.Context, sc *scopeState, epoch int64) int {
	removed, cursor := 0, ""
	for {
		entries, next, err := s.Store.Scan(ctx, sc.id, cursor, 500)
		if err != nil {
			break
		}
		var old []string
		for _, e := range entries {
			if e.Epoch != epoch {
				old = append(old, e.Key)
			}
		}
		deleted := s.deleteKeys(ctx, sc, old)
		removed += deleted
		if next == "" || (len(old) > 0 && deleted == 0) || ctx.Err() != nil {
			break // done, or deleting is failing: do not spin
		}
		if len(old) == 0 {
			cursor = next
		}
	}
	return removed
}

// SetSource stores a new revision of a source. Results computed from earlier
// revisions stop being reachable at once, because their keys name the
// revision they read; they are then removed in the background.
func (s *Service) SetSource(ctx context.Context, p *Principal, namespace, id string, data []byte) (map[string]any, *Error) {
	if p.Role < RoleAdmin {
		return nil, errf(403, "FORBIDDEN", false, "changing a source needs the admin role")
	}
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	if _, err := source.NewRow(id, 1, data); err != nil {
		return nil, errf(400, "BAD_SOURCE", false, "%v", err)
	}
	// A write of content the source already holds is not a change: it keeps
	// the revision and every result computed from it. Synchronisation jobs
	// can therefore push all rows periodically and only real edits
	// invalidate anything.
	if _, cur, err := s.rowsFor(ctx, sc, []string{id}, false); err == nil && cur[0] != nil && cur[0].SameContent(id, data) {
		s.Metrics.SourceWrites.With(`outcome="unchanged"`).Add(1)
		return map[string]any{"source": id, "revision": cur[0].Rev, "namespace": sc.namespace, "removed_entries": 0,
			"unchanged": true, "digest": cur[0].Digest()}, nil
	}
	keys, _, _ := s.affected(ctx, sc, id)
	rev, err := s.Store.SetSource(ctx, sc.id, id, data, baseRev(s.Catalog(), id))
	if err != nil {
		s.Metrics.StoreErrors.With(`op="source"`).Add(1)
		return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
	}
	sc.view.Store(nil)
	removed := s.deleteKeys(ctx, sc, keys)
	s.Metrics.Removed.With(`cause="source_updated"`).Add(uint64(removed))
	s.Metrics.SourceWrites.With(`outcome="changed"`).Add(1)
	s.Audit.Record("source.update", p.ID, map[string]any{"namespace": sc.namespace, "source": id, "revision": rev})
	return map[string]any{"source": id, "revision": rev, "namespace": sc.namespace, "removed_entries": removed, "unchanged": false}, nil
}

// Source returns the current revision of a source.
func (s *Service) Source(ctx context.Context, p *Principal, namespace, id string) (*source.Row, *Error) {
	if p.Role < RoleOperator {
		return nil, errf(403, "FORBIDDEN", false, "reading a source needs the operator role")
	}
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	_, rows, err := s.rowsFor(ctx, sc, []string{id}, false)
	if err != nil {
		return nil, errf(503, "STORE_UNAVAILABLE", true, "the result store is unreachable")
	}
	if rows[0] == nil {
		return nil, errf(404, "NOT_FOUND", false, "no such source in this namespace")
	}
	return rows[0], nil
}

// ensureIndex loads the candidate index of a scope from a shared store the
// first time the scope searches by meaning. Exact lookups never wait for it.
func (s *Service) ensureIndex(sc *scopeState) {
	if s.local || !sc.indexState.CompareAndSwap(0, 1) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := s.rebuildIndex(ctx, sc, false); err != nil {
			sc.indexState.Store(0)
			return
		}
		sc.indexState.Store(2)
	}()
}

// rebuildIndex re-derives the candidate index of one scope from stored
// entries and swaps it in when complete. The index is disposable: losing it
// costs candidates, never correctness.
func (s *Service) rebuildIndex(ctx context.Context, sc *scopeState, reembed bool) (int, error) {
	fresh := semantic.NewIndex(0)
	cfg := s.Config()
	model, syn := s.embedIdentity(cfg), s.synonymsOf(cfg)
	cursor, n := "", 0
	for {
		entries, next, err := s.Store.Scan(ctx, sc.id, cursor, 200)
		if err != nil {
			return 0, err
		}
		for _, e := range entries {
			op := graph.Registry[e.Op]
			if op == nil || !op.Semantic || e.Text == "" {
				continue
			}
			vec := e.Embedding
			if (vec == nil || e.EmbModel != model || e.IndexVersion != version.Index) && reembed && s.Embedder != nil {
				vs, err := s.Embedder.Embed(ctx, []string{syn.Rewrite(e.Text)})
				if err != nil {
					return 0, err
				}
				vec = vs[0]
			}
			if vec == nil || (e.EmbModel != model && !reembed) {
				continue
			}
			fresh.Add(semantic.Partition(sc.id, entryBinding(s, e, model)), e.Key, e.Text, vec, e.ExpiresMs)
			n++
		}
		if next == "" {
			break
		}
		cursor = next
	}
	s.Index.ReplaceScope(sc.id, fresh)
	return n, nil
}

// RebuildIndex rebuilds the candidate index of the caller's namespace.
func (s *Service) RebuildIndex(ctx context.Context, p *Principal, namespace string) (map[string]any, *Error) {
	if p.Role < RoleOperator {
		return nil, errf(403, "FORBIDDEN", false, "rebuilding the index needs the operator role")
	}
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	start := time.Now()
	n, err := s.rebuildIndex(ctx, sc, true)
	if err != nil {
		return nil, errf(503, "INDEX_REBUILD_FAILED", true, "the index was left as it was: %v", err)
	}
	sc.indexState.Store(2)
	s.Audit.Record("index.rebuild", p.ID, map[string]any{"namespace": sc.namespace, "vectors": n})
	return map[string]any{"namespace": sc.namespace, "vectors": n, "elapsed_ms": time.Since(start).Milliseconds(), "embedding_model": s.embedModel()}, nil
}

// Housekeep removes expired entries and enforces namespace budgets until ctx ends.
func (s *Service) Housekeep(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.SweepOnce(ctx)
		}
	}
}

// SweepOnce runs one housekeeping pass over the scopes this process has seen.
func (s *Service) SweepOnce(ctx context.Context) (expired, evicted int) {
	max := s.Config().Storage.MaxNamespaceBytes
	ids := map[string]bool{}
	s.scopes.Range(func(_, v any) bool { ids[v.(*scopeState).id] = true; return true })
	if !s.local {
		// A shared store also holds scopes this process has not served yet
		// (after a restart, or served by another server only).
		if all, err := s.Store.Scopes(ctx); err == nil {
			for _, id := range all {
				ids[id] = true
			}
		}
	}
	for id := range ids {
		if ctx.Err() != nil {
			break
		}
		ex, ev, err := s.Store.Sweep(ctx, id, max)
		if err != nil {
			s.Metrics.StoreErrors.With(`op="sweep"`).Add(1)
			continue
		}
		expired, evicted = expired+ex, evicted+ev
	}
	if expired > 0 {
		s.Metrics.Removed.With(`cause="expired"`).Add(uint64(expired))
	}
	if evicted > 0 {
		s.Metrics.Removed.With(`cause="evicted"`).Add(uint64(evicted))
	}
	return
}

// Stats reports traffic and storage for the caller's namespace and, for
// operators, for the whole server.
func (s *Service) Stats(ctx context.Context, p *Principal, namespace string, window time.Duration) (map[string]any, *Error) {
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	now := time.Now()
	execs := map[string]uint64{}
	sc.execs.Range(func(k, v any) bool { execs[k.(string)] = v.(*atomic.Uint64).Load(); return true })
	ns := map[string]any{
		"namespace": sc.namespace, "window": sc.window.Summarize(now, window), "since_start": sc.window.Summarize(now, 0),
		"executions": execs, "index_vectors": s.Index.Count(sc.id),
	}
	if b, n, err := s.Store.Usage(ctx, sc.id); err == nil {
		ns["stored_bytes"], ns["stored_entries"] = b, n
		ns["budget_bytes"] = s.Config().Storage.MaxNamespaceBytes
	}
	out := map[string]any{"namespace": ns}
	if p.Role >= RoleOperator {
		srv := map[string]any{
			"window": s.Global.Summarize(now, window), "since_start": s.Global.Summarize(now, 0),
			"in_flight": s.Metrics.InFlight.Load(), "queued": s.Metrics.Queued.Load(), "computations_in_progress": s.flights.Active(),
			"namespaces": s.nScopes.Load(), "uptime_s": int64(time.Since(s.started).Seconds()), "degraded": s.Degraded(),
			"removed": s.Metrics.Removed.Values(), "publish_refused": s.Metrics.PublishRefused.Values(),
			"reuse_rejected": s.Metrics.ReuseRejected.Values(), "store_errors": s.Metrics.StoreErrors.Values(),
			"model_cached_tokens": s.Metrics.CachedTokens.Load(), "model_prompt_tokens": s.Metrics.PromptTokens.Load(),
		}
		if s.tier != nil {
			srv["local_tier_bytes"] = s.tier.Bytes()
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		srv["heap_bytes"], srv["goroutines"] = ms.HeapAlloc, runtime.NumGoroutine()
		out["server"] = srv
	}
	return out, nil
}

// Slowlog lists slow requests of the caller's namespace (all, for operators
// who pass namespace "*").
func (s *Service) Slowlog(p *Principal, namespace string, limit int) (any, *Error) {
	if limit <= 0 || limit > 1000 {
		limit = 20
	}
	if namespace == "*" && p.Role >= RoleOperator {
		return s.Slow.List("", limit), nil
	}
	sc, e := s.scopeOf(p, namespace)
	if e != nil {
		return nil, e
	}
	return s.Slow.List(sc.id, limit), nil
}

// Info reports the build, the mode and what the server can currently do.
func (s *Service) Info(p *Principal) map[string]any {
	cfg := s.Config()
	deg := s.Degraded()
	status := func(dep string) string {
		if _, bad := deg[dep]; bad {
			return "degraded"
		}
		return "ok"
	}
	storage := map[string]any{"backend": s.Store.Kind(), "persistent": !s.local, "status": status("store"),
		"read_consistency": cfg.Storage.ReadConsistency, "default_ttl_s": cfg.Storage.DefaultTTLS,
		"max_entry_bytes": cfg.Storage.MaxEntryBytes, "max_namespace_bytes": cfg.Storage.MaxNamespaceBytes}
	sem := map[string]any{"enabled": cfg.Semantic.Enabled && s.Embedder != nil}
	if s.Embedder != nil && cfg.Semantic.Enabled {
		sem["embedder"], sem["model"], sem["status"] = cfg.Semantic.Embedder, s.Embedder.Model(), status("embedding")
		sem["min_similarity"], sem["top_k"], sem["condition_check"] = cfg.Semantic.MinSimilarity, cfg.Semantic.TopK, cfg.Semantic.RequireConditionCheck
	}
	eng := map[string]any{"configured": s.Engine != nil}
	kv := "unsupported"
	if s.Engine != nil {
		eng["engine"], eng["model"], eng["status"] = s.Engine.Name(), s.Engine.Model(), status("engine")
		if rev := s.modelRev.Load(); rev != nil {
			eng["model_revision"] = *rev
		}
		for k, v := range s.fingerprintInfo(cfg) {
			eng[k] = v
		}
		switch {
		case cfg.Inference.PrefixCache == "off":
			kv = "disabled"
		case s.kvVerified.Load() == 1:
			kv = "verified"
		case s.kvVerified.Load() == 2:
			kv = "failed"
		default:
			kv = "unverified"
		}
		eng["isolate_by_scope"] = cfg.Inference.IsolateByScope
	}
	eng["prefix_reuse"] = kv

	feature := func(ok bool, dep string) string {
		switch {
		case !ok:
			return "unavailable"
		case dep != "" && status(dep) != "ok":
			return "degraded"
		}
		return "ready"
	}
	f10 := "unavailable"
	switch kv {
	case "verified":
		f10 = "ready"
	case "unverified", "failed":
		f10 = kv
	case "disabled":
		f10 = "disabled"
	}
	features := map[string]string{
		"F01_decomposition": "ready", "F02_per_node_caching": feature(true, "store"), "F03_cross_request_reuse": feature(true, "store"),
		"F04_semantic_candidates":   feature(cfg.Semantic.Enabled && s.Embedder != nil, "embedding"),
		"F05_recompute_only_misses": "ready", "F06_reassembly": "ready", "F07_expiry_and_cleanup": feature(true, "store"),
		"F08_dependency_validation": feature(true, "store"), "F09_persistence": feature(!s.local, "store"),
		"F10_model_prefix_reuse": f10,
	}
	out := map[string]any{
		"name": "SpliceCache", "version": version.Get(), "mode": cfg.Mode, "status": map[bool]string{true: "degraded", false: "ok"}[len(deg) > 0],
		"draining": s.draining.Load(), "storage": storage, "semantic": sem, "inference": eng, "features": features,
		"limits": map[string]any{
			"max_request_bytes": cfg.Server.MaxRequestBytes, "max_query_bytes": cfg.Limits.MaxQueryBytes,
			"request_timeout_ms": cfg.Server.RequestTimeoutMs, "max_nodes": cfg.Planner.MaxNodes, "max_depth": cfg.Planner.MaxDepth,
			"max_parallel": cfg.Planner.MaxParallel, "max_concurrent": cfg.Limits.MaxConcurrent, "queue_limit": cfg.Limits.QueueLimit,
			"tenant_concurrent": cfg.Limits.TenantConcurrent, "tenant_rate_per_s": cfg.Limits.TenantRatePerS,
		},
		"catalog":   s.catalogInfo(),
		"principal": map[string]any{"role": p.Role.String(), "default_namespace": p.DefaultNamespace()},
	}
	if p.Role >= RoleOperator {
		out["degraded"] = deg
		out["resources"] = map[string]any{
			"cpu_threads": runtime.GOMAXPROCS(0), "max_memory": cfg.Resources.MaxMemory, "cache_memory": cfg.Resources.CacheMemory,
			"max_connections": cfg.Resources.MaxConnections, "max_entries_per_namespace": cfg.Resources.MaxEntriesPerNamespace,
			"max_namespaces": cfg.Resources.MaxNamespaces,
		}
	}
	return out
}

// Check is one finding of the doctor.
type Check struct {
	Name     string `json:"name"`
	Status   string `json:"status"` // PASS, FAIL, WARN, SKIP, UNKNOWN
	Detail   string `json:"detail,omitempty"`
	Fix      string `json:"fix,omitempty"`
	Required bool   `json:"required"`
	Evidence any    `json:"evidence,omitempty"`
}

// Persister is implemented by stores that can report how durable they are.
type Persister interface {
	Durability(ctx context.Context) (mode string, err error)
}

// Doctor examines the running server. It writes only inside a throwaway
// diagnostic scope and calls the model engine only with synthetic text.
func (s *Service) Doctor(ctx context.Context, p *Principal, strict bool) (map[string]any, *Error) {
	if p.Role < RoleOperator {
		return nil, errf(403, "FORBIDDEN", false, "the doctor needs the operator role")
	}
	cfg := s.Config()
	var checks []Check
	add := func(c Check) { checks = append(checks, c) }

	add(Check{Name: "configuration", Status: "PASS", Detail: "mode " + cfg.Mode + ", schema " + fmt.Sprint(cfg.Version), Required: true})

	for _, f := range []struct{ name, path string }{{"credentials file", cfg.Auth.CredentialsFile}, {"scope secret file", cfg.Auth.ScopeSecretFile}} {
		switch {
		case f.path == "":
			add(Check{Name: f.name, Status: "SKIP", Detail: "not configured (demo mode generates a local secret)", Required: cfg.Mode != config.ModeDemo})
		default:
			if _, err := os.Stat(f.path); err != nil {
				add(Check{Name: f.name, Status: "FAIL", Detail: err.Error(), Required: true})
			} else if _, err := config.ReadSecretFile(f.path); err != nil && strings.Contains(err.Error(), "readable by other users") {
				add(Check{Name: f.name, Status: "FAIL", Detail: err.Error(), Fix: "chmod 600 " + f.path, Required: true})
			} else {
				add(Check{Name: f.name, Status: "PASS", Detail: "present, owner-only", Required: true})
			}
		}
	}

	diag := "diag-" + s.newID("")
	if err := s.Store.Ping(ctx); err != nil {
		add(Check{Name: "store reachable", Status: "FAIL", Detail: err.Error(), Fix: "check storage.url_file and that the store accepts connections", Required: true})
	} else {
		add(Check{Name: "store reachable", Status: "PASS", Detail: s.Store.Kind(), Required: true})
		now := store.NowMs()
		probe := &store.Entry{Key: strings.Repeat("d", 64), Namespace: "diagnostic", Op: "service_cost", OpVersion: 1, SchemaVersion: version.DataSchema,
			Value: graph.Value{Kind: graph.KindMoney, Amount: 1, Currency: "KRW"}, ValueDigest: "probe", CreatedMs: now, ExpiresMs: now + 10000,
			Epoch: 1, Size: 256, State: store.StateReady}
		epoch, _, err := s.Store.View(ctx, diag, nil)
		probe.Epoch = epoch
		var refused string
		if err == nil {
			refused, err = s.Store.Publish(ctx, diag, probe, store.Cond{Epoch: epoch})
		}
		var got []*store.Entry
		if err == nil && refused == "" {
			got, err = s.Store.Get(ctx, diag, []string{probe.Key})
		}
		switch {
		case err != nil:
			add(Check{Name: "store write and read", Status: "FAIL", Detail: err.Error(), Required: true})
		case refused != "" || len(got) != 1 || got[0] == nil || got[0].Value.Amount != 1:
			add(Check{Name: "store write and read", Status: "FAIL", Detail: "a written result could not be read back (" + refused + ")", Required: true})
		default:
			add(Check{Name: "store write and read", Status: "PASS", Detail: "conditional write, read and delete in an isolated diagnostic scope", Required: true})
		}
		_, _ = s.Store.Delete(ctx, diag, []string{probe.Key})
	}
	if per, ok := s.Store.(Persister); ok {
		mode, err := per.Durability(ctx)
		switch {
		case err != nil:
			add(Check{Name: "store durability", Status: "UNKNOWN", Detail: "the store did not disclose its persistence settings: " + err.Error(), Required: false})
		case strings.Contains(mode, "appendonly=yes"):
			add(Check{Name: "store durability", Status: "PASS", Detail: mode, Required: cfg.Mode != config.ModeDemo})
		default:
			add(Check{Name: "store durability", Status: "WARN", Detail: mode, Fix: "enable the append-only file: appendonly yes, appendfsync everysec", Required: cfg.Mode != config.ModeDemo})
		}
	} else {
		st := "SKIP"
		if cfg.Mode != config.ModeDemo {
			st = "WARN"
		}
		add(Check{Name: "store durability", Status: st, Detail: "in-process storage; results do not survive a restart", Required: false})
	}

	switch {
	case !cfg.Semantic.Enabled || s.Embedder == nil:
		add(Check{Name: "embedding", Status: "SKIP", Detail: "semantic candidates are disabled; exact keys only"})
	default:
		ectx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Semantic.TimeoutMs)*time.Millisecond)
		vecs, err := s.Embedder.Embed(ectx, []string{"diagnostic sentence one", "diagnostic sentence two"})
		cancel()
		switch {
		case err != nil:
			add(Check{Name: "embedding", Status: "FAIL", Detail: err.Error(), Fix: "check semantic.embeddings_url and semantic.embedding_model", Required: true})
		case len(vecs) != 2 || len(vecs[0]) == 0 || len(vecs[0]) != len(vecs[1]):
			add(Check{Name: "embedding", Status: "FAIL", Detail: "the service returned vectors of inconsistent size", Required: true})
		case cfg.Semantic.Embedder == "builtin" && cfg.Mode != config.ModeDemo:
			add(Check{Name: "embedding", Status: "WARN", Detail: "built-in lexical embedder: matches re-worded text, not synonyms", Fix: "set semantic.embedder: http"})
		default:
			add(Check{Name: "embedding", Status: "PASS", Detail: fmt.Sprintf("%s, %d dimensions", s.Embedder.Model(), len(vecs[0])), Required: true})
		}
	}

	needKV := cfg.Inference.PrefixCache == "required"
	switch {
	case s.Engine == nil:
		st := "SKIP"
		if cfg.Mode == config.ModeFull {
			st = "FAIL"
		}
		add(Check{Name: "model engine", Status: st, Detail: "no engine configured", Required: cfg.Mode == config.ModeFull})
		add(Check{Name: "model prefix reuse", Status: st, Detail: "no engine configured", Required: needKV})
	default:
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		rev, err := s.Engine.Revision(rctx)
		cancel()
		if err != nil {
			add(Check{Name: "model engine", Status: "FAIL", Detail: err.Error(), Fix: "check inference.base_url and inference.model", Required: true})
			add(Check{Name: "model prefix reuse", Status: "UNKNOWN", Detail: "not tested: the engine is unreachable", Required: needKV})
			break
		}
		add(Check{Name: "model engine", Status: "PASS", Detail: s.Engine.Name() + " serving " + s.Engine.Model() + " (revision " + rev + ")", Required: true})
		if cfg.Inference.PrefixCache == "off" {
			add(Check{Name: "model prefix reuse", Status: "SKIP", Detail: "inference.prefix_cache is off"})
			break
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Duration(cfg.Inference.TimeoutMs)*time.Millisecond)
		rep := engine.Probe(pctx, s.Engine)
		cancel()
		c := Check{Name: "model prefix reuse", Status: rep.Verdict, Detail: rep.Reason, Required: needKV, Evidence: rep.Steps}
		switch rep.Verdict {
		case "PASS":
			s.kvVerified.Store(1)
		case "FAIL":
			s.kvVerified.Store(2)
			c.Fix = "start the engine with prefix caching and prompt token details enabled, on a dedicated worker"
		default:
			s.kvVerified.Store(0)
			c.Fix = "enable per-request cached-token reporting or expose the engine's metrics page (inference.metrics_url)"
		}
		add(c)
	}

	ok := true
	counts := map[string]int{}
	for _, c := range checks {
		counts[c.Status]++
		if c.Status == "FAIL" && (c.Required || strict) {
			ok = false
		}
		if strict && c.Required && (c.Status == "UNKNOWN" || c.Status == "WARN") {
			ok = false
		}
	}
	return map[string]any{"ok": ok, "strict": strict, "mode": cfg.Mode, "summary": counts, "checks": checks,
		"diagnostic_scope": diag, "version": version.Get().Release}, nil
}

func entryBinding(s *Service, e *store.Entry, identity string) string {
	// Mirrors run.binding for a stored entry, so a rebuilt index lands in
	// the same partitions the live path writes to.
	args := map[string]any{}
	for k, v := range e.Args {
		if k != "topic" && k != "question" {
			args[k] = v
		}
	}
	srcs := make([]any, 0, len(e.Sources))
	for _, ref := range e.Sources {
		srcs = append(srcs, []any{ref.ID, ref.Rev, ref.Digest})
	}
	return bindingOf(e.Op, e.OpVersion, args, srcs, e.Model, e.Prompt, e.Context, identity)
}
