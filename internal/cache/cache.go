// Package cache holds the pieces that make reuse safe and fast: key
// derivation, suppression of duplicate work inside one process, and a local
// tier in front of a remote store.
package cache

import (
	"sort"
	"sync"
	"sync/atomic"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/store"
	"github.com/snclabs/splice-cache/internal/version"
)

// ScopeID derives the isolation boundary of a caller. It is keyed with a
// server secret so a scope can be neither guessed nor chosen by a client.
func ScopeID(secret []byte, tenant, group string, policyEpoch int, namespace string) string {
	return canon.MAC(secret, []any{tenant, group, int64(policyEpoch), namespace})[:40]
}

// EntryKey derives the identity of a result from everything that changes its
// meaning, and from nothing else: not the wording of the question, not the
// request, not the position of the node in its plan.
func EntryKey(scope, op string, opVersion int, args map[string]any, context any, sources []store.SourceRef, depDigests []string, model, prompt string) string {
	srcs := make([]any, len(sources))
	for i, s := range sources {
		srcs[i] = []any{s.ID, s.Rev, s.Digest}
	}
	buf := make([]byte, 0, 256)
	buf = canon.Append(buf, []any{
		scope, op, int64(opVersion), int64(version.DataSchema), args,
		context, srcs, depDigests, model, prompt,
	})
	return canon.HexBytes(buf)
}

// SortedCopy returns the digests in a stable order for operations whose
// dependency order carries no meaning.
func SortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// Flight is one computation in progress that other callers may join.
type Flight struct {
	done    chan struct{}
	Entry   *store.Entry
	Err     error
	joiners atomic.Int32
}

// Done is closed when the computation finished.
func (f *Flight) Done() <-chan struct{} { return f.done }

// Flights suppresses duplicate computations of the same key in one process.
type Flights struct {
	mu sync.Mutex
	m  map[string]*Flight
}

// NewFlights returns an empty table.
func NewFlights() *Flights { return &Flights{m: map[string]*Flight{}} }

// Join returns the flight for id and whether the caller leads it. The leader
// must call Finish exactly once.
func (fs *Flights) Join(id string) (*Flight, bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if f := fs.m[id]; f != nil {
		f.joiners.Add(1)
		return f, false
	}
	f := &Flight{done: make(chan struct{})}
	fs.m[id] = f
	return f, true
}

// Finish publishes the leader's outcome to everyone who joined.
func (fs *Flights) Finish(id string, f *Flight, e *store.Entry, err error) {
	fs.mu.Lock()
	delete(fs.m, id)
	fs.mu.Unlock()
	f.Entry, f.Err = e, err
	close(f.done)
}

// Active returns the number of computations in progress.
func (fs *Flights) Active() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return len(fs.m)
}

type tierKey struct{ scope, key string }

type shard struct {
	mu sync.RWMutex
	m  map[tierKey]*store.Entry
}

// Tier is a bounded in-process copy of entries read from a remote store.
// Entries are immutable and their keys embed every revision they depend on,
// so a copy can go stale only by invalidation generation, which the reader
// checks on every use.
type Tier struct {
	shards [64]shard
	bytes  atomic.Int64
	max    int64
}

// NewTier returns a local tier bounded to maxBytes.
func NewTier(maxBytes int64) *Tier {
	t := &Tier{max: maxBytes}
	for i := range t.shards {
		t.shards[i].m = map[tierKey]*store.Entry{}
	}
	return t
}

func (t *Tier) shard(key string) *shard {
	var h uint32 = 2166136261
	for i := len(key) - 1; i >= 0 && i >= len(key)-8; i-- {
		h = (h ^ uint32(key[i])) * 16777619
	}
	return &t.shards[h%uint32(len(t.shards))]
}

// Get returns a cached entry that has not expired.
func (t *Tier) Get(scope, key string, nowMs int64) *store.Entry {
	s := t.shard(key)
	s.mu.RLock()
	e := s.m[tierKey{scope, key}]
	s.mu.RUnlock()
	if e == nil || e.ExpiresMs <= nowMs {
		return nil
	}
	return e
}

// Put caches an entry, evicting the least valuable ones of the shard first
// when the tier is over budget.
func (t *Tier) Put(scope string, e *store.Entry, nowMs int64) {
	if t.max <= 0 || int64(e.Size) > t.max/int64(len(t.shards)) {
		return
	}
	s := t.shard(e.Key)
	s.mu.Lock()
	k := tierKey{scope, e.Key}
	if old := s.m[k]; old != nil {
		t.bytes.Add(-int64(old.Size))
	}
	s.m[k] = e
	total := t.bytes.Add(int64(e.Size))
	if total > t.max {
		// Sample the shard: drop expired entries and the lower-valued half.
		type scored struct {
			k tierKey
			v float64
		}
		var list []scored
		for kk, ee := range s.m {
			if kk != k {
				list = append(list, scored{kk, store.Value(ee, nowMs)})
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].v < list[j].v })
		for i := 0; i < (len(list)+1)/2; i++ {
			t.bytes.Add(-int64(s.m[list[i].k].Size))
			delete(s.m, list[i].k)
		}
	}
	s.mu.Unlock()
}

// Drop removes one entry.
func (t *Tier) Drop(scope, key string) {
	s := t.shard(key)
	s.mu.Lock()
	if e := s.m[tierKey{scope, key}]; e != nil {
		t.bytes.Add(-int64(e.Size))
		delete(s.m, tierKey{scope, key})
	}
	s.mu.Unlock()
}

// DropScope removes every entry of a scope.
func (t *Tier) DropScope(scope string) {
	for i := range t.shards {
		s := &t.shards[i]
		s.mu.Lock()
		for k, e := range s.m {
			if k.scope == scope {
				t.bytes.Add(-int64(e.Size))
				delete(s.m, k)
			}
		}
		s.mu.Unlock()
	}
}

// Bytes returns the bytes currently held.
func (t *Tier) Bytes() int64 { return t.bytes.Load() }
