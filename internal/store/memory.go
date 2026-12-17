package store

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/snclabs/splice-cache/internal/source"
)

type lease struct {
	owner string
	token int64
	until int64
}

type blob struct {
	data  []byte
	until int64
}

type memScope struct {
	mu       sync.RWMutex
	epoch    int64
	sources  map[string]*source.Row
	entries  map[string]*Entry
	bySource map[string]map[string]struct{}
	parents  map[string]map[string]struct{}
	leases   map[string]lease
	leaseSeq int64
	blobs    map[string]blob
	bytes    int64

	// Lock-free mirrors for the lookup path: the generation, and an
	// immutable snapshot of the source rows replaced on every change.
	epochNow atomic.Int64
	rowsNow  atomic.Pointer[map[string]*source.Row]
}

// MemView reads the generation and source rows of one scope without taking
// a lock.
type MemView struct{ s *memScope }

// Viewer returns the lock-free reader of a scope.
func (m *Memory) Viewer(scope string) *MemView { return &MemView{m.scope(scope)} }

// Read fills rows with the stored revision of each id (nil where there is
// none) and returns the generation.
func (v *MemView) Read(ids []string, rows []*source.Row) int64 {
	epoch := v.s.epochNow.Load()
	snap := v.s.rowsNow.Load()
	for i, id := range ids {
		rows[i] = (*snap)[id]
	}
	return epoch
}

// Memory is the in-process store. It is the whole store in demo mode and the
// reference implementation the remote store is tested against.
type Memory struct {
	mu     sync.RWMutex
	scopes map[string]*memScope
	total  atomic.Int64 // bytes held across every scope
	budget atomic.Int64 // process-wide cap on total; 0 means none
	onPut  atomic.Uint64

	limitMu sync.Mutex
	admits  map[string]map[string]int64 // key -> holder -> until
	buckets map[string]*tokenState
}

type tokenState struct {
	tokens float64
	atMs   int64
}

// Admit implements Store.
func (m *Memory) Admit(_ context.Context, key, id string, limit int, untilMs int64) (bool, error) {
	now := NowMs()
	m.limitMu.Lock()
	defer m.limitMu.Unlock()
	if m.admits == nil {
		m.admits = map[string]map[string]int64{}
	}
	set := m.admits[key]
	if set == nil {
		set = map[string]int64{}
		m.admits[key] = set
	}
	for h, until := range set {
		if until <= now {
			delete(set, h)
		}
	}
	if _, held := set[id]; !held && len(set) >= limit {
		return false, nil
	}
	set[id] = untilMs
	return true, nil
}

// Leave implements Store.
func (m *Memory) Leave(_ context.Context, key, id string) error {
	m.limitMu.Lock()
	defer m.limitMu.Unlock()
	delete(m.admits[key], id)
	return nil
}

// Take implements Store.
func (m *Memory) Take(_ context.Context, key string, rate, burst float64) (bool, error) {
	now := NowMs()
	m.limitMu.Lock()
	defer m.limitMu.Unlock()
	if m.buckets == nil {
		m.buckets = map[string]*tokenState{}
	}
	b := m.buckets[key]
	if b == nil {
		b = &tokenState{tokens: burst, atMs: now}
		m.buckets[key] = b
	}
	if now > b.atMs {
		b.tokens += float64(now-b.atMs) * rate / 1000
		if b.tokens > burst {
			b.tokens = burst
		}
		b.atMs = now
	}
	if b.tokens < 1 {
		return false, nil
	}
	b.tokens--
	return true, nil
}

// EvictedOnWrite implements WriteEvictions.
func (m *Memory) EvictedOnWrite() uint64 { return m.onPut.Load() }

// SetBudget caps the bytes held across all scopes.
func (m *Memory) SetBudget(bytes int64) { m.budget.Store(bytes) }

// TotalBytes returns the bytes held across all scopes.
func (m *Memory) TotalBytes() int64 { return m.total.Load() }

// NewMemory returns an empty in-process store.
func NewMemory() *Memory { return &Memory{scopes: map[string]*memScope{}} }

func (m *Memory) scope(id string) *memScope {
	m.mu.RLock()
	s := m.scopes[id]
	m.mu.RUnlock()
	if s != nil {
		return s
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s = m.scopes[id]; s == nil {
		s = &memScope{
			epoch: 1, sources: map[string]*source.Row{}, entries: map[string]*Entry{},
			bySource: map[string]map[string]struct{}{}, parents: map[string]map[string]struct{}{},
			leases: map[string]lease{}, blobs: map[string]blob{},
		}
		s.epochNow.Store(1)
		empty := map[string]*source.Row{}
		s.rowsNow.Store(&empty)
		m.scopes[id] = s
	}
	return s
}

// Kind names the backend.
func (m *Memory) Kind() string { return "memory" }

// Ping always succeeds.
func (m *Memory) Ping(context.Context) error { return nil }

// Close releases nothing.
func (m *Memory) Close() error { return nil }

// View implements Store.
func (m *Memory) View(_ context.Context, scope string, ids []string) (int64, []*source.Row, error) {
	s := m.scope(scope)
	rows := make([]*source.Row, len(ids))
	s.mu.RLock()
	for i, id := range ids {
		rows[i] = s.sources[id]
	}
	epoch := s.epoch
	s.mu.RUnlock()
	return epoch, rows, nil
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, scope string, keys []string) ([]*Entry, error) {
	s := m.scope(scope)
	out := make([]*Entry, len(keys))
	now := NowMs()
	s.mu.RLock()
	for i, k := range keys {
		if e := s.entries[k]; e != nil && e.ExpiresMs > now && e.State == StateReady {
			out[i] = e
		}
	}
	s.mu.RUnlock()
	return out, nil
}

func (s *memScope) remove(key string) bool {
	e := s.entries[key]
	if e == nil {
		return false
	}
	delete(s.entries, key)
	e.Retire()
	s.bytes -= int64(e.Size)
	for _, src := range e.Sources {
		if set := s.bySource[src.ID]; set != nil {
			delete(set, key)
			if len(set) == 0 {
				delete(s.bySource, src.ID)
			}
		}
	}
	for _, d := range e.Deps {
		if set := s.parents[d.Key]; set != nil {
			delete(set, key)
			if len(set) == 0 {
				delete(s.parents, d.Key)
			}
		}
	}
	return true
}

// Publish implements Store.
func (m *Memory) Publish(_ context.Context, scope string, e *Entry, c Cond) (string, error) {
	s := m.scope(scope)
	now := NowMs()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.epoch != c.Epoch {
		return RefusedEpoch, nil
	}
	for _, sc := range c.Sources {
		cur := sc.Base
		if r := s.sources[sc.ID]; r != nil {
			cur = r.Rev
		}
		if cur != sc.Want {
			return RefusedSource, nil
		}
	}
	if c.Owner != "" {
		l, ok := s.leases[e.Key]
		if !ok || l.owner != c.Owner || l.token != c.Token || l.until <= now {
			return RefusedLease, nil
		}
	}
	for _, d := range c.Deps {
		dep := s.entries[d.Key]
		if dep == nil || dep.ValueDigest != d.Digest || dep.ExpiresMs <= now {
			return RefusedDep, nil
		}
		// A result must not outlive what it was built from.
		if dep.ExpiresMs < e.ExpiresMs {
			e.ExpiresMs = dep.ExpiresMs
		}
	}
	if old := s.entries[e.Key]; old != nil {
		m.total.Add(-int64(old.Size))
		s.remove(e.Key)
	}
	if c.MaxBytes > 0 && s.bytes+int64(e.Size) > c.MaxBytes {
		before := s.bytes
		_, ev := s.evictLocked(c.MaxBytes-int64(e.Size), 0, now)
		m.onPut.Add(uint64(ev))
		m.total.Add(s.bytes - before)
		if s.bytes+int64(e.Size) > c.MaxBytes {
			return RefusedCapacity, nil
		}
	}
	if c.MaxEntries > 0 && int64(len(s.entries)) >= c.MaxEntries {
		before := s.bytes
		_, ev := s.evictLocked(1<<62, int(c.MaxEntries)-1, now)
		m.onPut.Add(uint64(ev))
		m.total.Add(s.bytes - before)
		if int64(len(s.entries)) >= c.MaxEntries {
			return RefusedCapacity, nil
		}
	}
	if budget := m.budget.Load(); budget > 0 && m.total.Load()+int64(e.Size) > budget {
		// The process-wide budget is full: make room here first.
		before := s.bytes
		_, ev := s.evictLocked(s.bytes-(m.total.Load()+int64(e.Size)-budget), 0, now)
		m.onPut.Add(uint64(ev))
		m.total.Add(s.bytes - before)
		if m.total.Load()+int64(e.Size) > budget {
			return RefusedCapacity, nil
		}
	}
	m.total.Add(int64(e.Size))
	e.State = StateReady
	s.entries[e.Key] = e
	s.bytes += int64(e.Size)
	for _, src := range e.Sources {
		set := s.bySource[src.ID]
		if set == nil {
			set = map[string]struct{}{}
			s.bySource[src.ID] = set
		}
		set[e.Key] = struct{}{}
	}
	for _, d := range e.Deps {
		set := s.parents[d.Key]
		if set == nil {
			set = map[string]struct{}{}
			s.parents[d.Key] = set
		}
		set[e.Key] = struct{}{}
	}
	return "", nil
}

// evictLocked drops expired entries, then the least valuable ones, until the
// scope holds at most target bytes and, when maxEntries > 0, that many entries.
func (s *memScope) evictLocked(target int64, maxEntries int, now int64) (expired, evicted int) {
	for k, e := range s.entries {
		if e.ExpiresMs <= now {
			s.remove(k)
			expired++
		}
	}
	over := func() bool { return s.bytes > target || (maxEntries > 0 && len(s.entries) > maxEntries) }
	if !over() {
		return
	}
	type scored struct {
		key string
		val float64
	}
	list := make([]scored, 0, len(s.entries))
	for k, e := range s.entries {
		list = append(list, scored{k, Value(e, now)})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].val < list[j].val })
	for _, c := range list {
		if !over() {
			break
		}
		s.remove(c.key)
		evicted++
	}
	return
}

// Delete implements Store.
func (m *Memory) Delete(_ context.Context, scope string, keys []string) (int, error) {
	s := m.scope(scope)
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	before := s.bytes
	for _, k := range keys {
		if s.remove(k) {
			n++
		}
	}
	m.total.Add(s.bytes - before)
	return n, nil
}

// SetSource implements Store.
func (m *Memory) SetSource(_ context.Context, scope, id string, data []byte, base int64) (int64, error) {
	s := m.scope(scope)
	s.mu.Lock()
	defer s.mu.Unlock()
	rev := base
	if cur := s.sources[id]; cur != nil && cur.Rev > rev {
		rev = cur.Rev
	}
	row, err := source.NewRow(id, rev+1, data)
	if err != nil {
		return 0, err
	}
	s.sources[id] = row
	snap := make(map[string]*source.Row, len(s.sources))
	for k, v := range s.sources {
		snap[k] = v
	}
	s.rowsNow.Store(&snap)
	return row.Rev, nil
}

// Dependents implements Store.
func (m *Memory) Dependents(_ context.Context, scope, sourceID string, limit int) ([]string, error) {
	s := m.scope(scope)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.bySource[sourceID]))
	for k := range s.bySource[sourceID] {
		if limit > 0 && len(out) >= limit {
			break
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// Parents implements Store.
func (m *Memory) Parents(_ context.Context, scope, key string) ([]string, error) {
	s := m.scope(scope)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.parents[key]))
	for k := range s.parents[key] {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// BumpEpoch implements Store.
func (m *Memory) BumpEpoch(_ context.Context, scope string) (int64, error) {
	s := m.scope(scope)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch++
	s.epochNow.Store(s.epoch)
	return s.epoch, nil
}

// Acquire implements Store.
func (m *Memory) Acquire(_ context.Context, scope, key, owner string, ttl time.Duration) (int64, bool, error) {
	s := m.scope(scope)
	now := NowMs()
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.leases[key]; ok && l.until > now && l.owner != owner {
		return l.token, false, nil
	}
	s.leaseSeq++
	s.leases[key] = lease{owner: owner, token: s.leaseSeq, until: now + ttl.Milliseconds()}
	return s.leaseSeq, true, nil
}

// Renew implements Store.
func (m *Memory) Renew(_ context.Context, scope, key, owner string, token int64, ttl time.Duration) (bool, error) {
	s := m.scope(scope)
	now := NowMs()
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.leases[key]
	if !ok || l.owner != owner || l.token != token || l.until <= now {
		return false, nil
	}
	l.until = now + ttl.Milliseconds()
	s.leases[key] = l
	return true, nil
}

// Release implements Store.
func (m *Memory) Release(_ context.Context, scope, key, owner string, token int64) error {
	s := m.scope(scope)
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.leases[key]; ok && l.owner == owner && l.token == token {
		delete(s.leases, key)
	}
	return nil
}

// PutBlob implements Store.
func (m *Memory) PutBlob(_ context.Context, scope, kind, id string, data []byte, ttl time.Duration) error {
	s := m.scope(scope)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.blobs) > 4096 {
		now := NowMs()
		for k, b := range s.blobs {
			if b.until <= now {
				delete(s.blobs, k)
			}
		}
	}
	s.blobs[kind+"/"+id] = blob{data: append([]byte(nil), data...), until: NowMs() + ttl.Milliseconds()}
	return nil
}

// GetBlob implements Store.
func (m *Memory) GetBlob(_ context.Context, scope, kind, id string) ([]byte, error) {
	s := m.scope(scope)
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.blobs[kind+"/"+id]
	if !ok || b.until <= NowMs() {
		return nil, nil
	}
	return b.data, nil
}

// DelBlob implements Store.
func (m *Memory) DelBlob(_ context.Context, scope, kind, id string) error {
	s := m.scope(scope)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.blobs, kind+"/"+id)
	return nil
}

// Usage implements Store.
func (m *Memory) Usage(_ context.Context, scope string) (int64, int64, error) {
	s := m.scope(scope)
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.bytes, int64(len(s.entries)), nil
}

// Sweep implements Store.
func (m *Memory) Sweep(_ context.Context, scope string, maxBytes int64) (int, int, error) {
	s := m.scope(scope)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := NowMs()
	for k, l := range s.leases {
		if l.until <= now {
			delete(s.leases, k)
		}
	}
	for k, b := range s.blobs {
		if b.until <= now {
			delete(s.blobs, k)
		}
	}
	target := maxBytes
	if maxBytes <= 0 {
		target = 1 << 62
	}
	before := s.bytes
	expired, evicted := s.evictLocked(target, 0, now)
	m.total.Add(s.bytes - before)
	return expired, evicted, nil
}

// Scan implements Store. The cursor is the position in key order.
func (m *Memory) Scan(_ context.Context, scope, cursor string, n int) ([]*Entry, string, error) {
	s := m.scope(scope)
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make([]string, 0, len(s.entries))
	for k := range s.entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	start, _ := strconv.Atoi(cursor)
	now := NowMs()
	var out []*Entry
	i := start
	for ; i < len(keys) && len(out) < n; i++ {
		if e := s.entries[keys[i]]; e.ExpiresMs > now {
			out = append(out, e)
		}
	}
	if i >= len(keys) {
		return out, "", nil
	}
	return out, strconv.Itoa(i), nil
}

// Scopes implements Store.
func (m *Memory) Scopes(context.Context) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.scopes))
	for k := range m.scopes {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}
