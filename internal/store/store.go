// Package store persists validated results and the metadata needed to decide
// whether they may still be used: source revisions, dependency links,
// invalidation generations and short-lived ownership of in-flight work.
package store

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/source"
)

// SourceRef records the revision of a source a result was computed from.
type SourceRef struct {
	ID  string `json:"id"`
	Rev int64  `json:"rev"`
	// Digest is the content fingerprint of the row that was read. A row
	// edited without a new revision (a changed catalog file) has another
	// digest, so results computed from the old content are not found.
	Digest string `json:"digest,omitempty"`
}

// DepRef records a result another result was built from.
type DepRef struct {
	Key    string `json:"key"`
	Digest string `json:"digest"`
}

// Entry is one stored, validated result.
type Entry struct {
	Key           string         `json:"key"`
	Namespace     string         `json:"ns"`
	Op            string         `json:"op"`
	OpVersion     int            `json:"op_version"`
	SchemaVersion int            `json:"schema"`
	PolicyVersion int            `json:"policy"`
	Label         string         `json:"label,omitempty"`
	Args          map[string]any `json:"args,omitempty"`
	Text          string         `json:"text,omitempty"`
	Context       string         `json:"context,omitempty"`
	Value         graph.Value    `json:"value"`
	ValueDigest   string         `json:"digest"`
	Sources       []SourceRef    `json:"sources,omitempty"`
	Deps          []DepRef       `json:"deps,omitempty"`
	CreatedMs     int64          `json:"created_ms"`
	ExpiresMs     int64          `json:"expires_ms"`
	Epoch         int64          `json:"epoch"`
	CostNs        int64          `json:"cost_ns"`
	Size          int            `json:"size"`
	State         string         `json:"state"`
	Model         string         `json:"model,omitempty"`
	Prompt        string         `json:"prompt,omitempty"`
	Embedding     []float32      `json:"emb,omitempty"`
	EmbModel      string         `json:"emb_model,omitempty"`
	IndexVersion  int            `json:"index_version,omitempty"`

	hits atomic.Int64
	dead atomic.Bool
}

// Retire marks an entry as removed from its store. Holders of a pointer to
// it must stop using it.
func (e *Entry) Retire() { e.dead.Store(true) }

// Retired reports whether the entry was removed from its store.
func (e *Entry) Retired() bool { return e.dead.Load() }

// AddHits counts several reuses at once.
func (e *Entry) AddHits(n int64) { e.hits.Add(n) }

// Hit counts a reuse of the entry and returns the new total.
func (e *Entry) Hit() int64 { return e.hits.Add(1) }

// Hits returns how often the entry was reused by this process.
func (e *Entry) Hits() int64 { return e.hits.Load() }

// StateReady marks an entry that passed validation and may be read.
const StateReady = "ready"

// SourceCheck is the revision a publisher read. Base is the catalog revision
// that applies when the store has no newer one.
type SourceCheck struct {
	ID   string
	Want int64
	Base int64
}

// Cond is everything that must still hold for a result to be published.
type Cond struct {
	Epoch      int64
	Sources    []SourceCheck
	Owner      string
	Token      int64
	Deps       []DepRef
	MaxBytes   int64 // namespace byte budget; 0 disables the check
	MaxEntries int64 // namespace entry budget; 0 disables the check
}

// Reasons a publish is refused.
const (
	RefusedEpoch    = "epoch_changed"
	RefusedSource   = "source_changed"
	RefusedLease    = "lease_lost"
	RefusedDep      = "dependency_gone"
	RefusedCapacity = "capacity"
)

// ErrUnavailable wraps failures of the backing service.
var ErrUnavailable = errors.New("store unavailable")

// Store is the persistence contract. Every method is scoped: nothing can be
// read or listed across scopes.
type Store interface {
	Kind() string
	Ping(ctx context.Context) error
	// View returns the scope's invalidation generation and the stored
	// revision of each listed source (nil where the store has none).
	View(ctx context.Context, scope string, sourceIDs []string) (epoch int64, rows []*source.Row, err error)
	// Get returns ready, unexpired entries; missing ones are nil.
	Get(ctx context.Context, scope string, keys []string) ([]*Entry, error)
	// Publish stores the entry atomically if every condition still holds.
	Publish(ctx context.Context, scope string, e *Entry, c Cond) (refused string, err error)
	Delete(ctx context.Context, scope string, keys []string) (int, error)
	// SetSource stores a new revision: max(stored, base)+1.
	SetSource(ctx context.Context, scope, id string, data []byte, base int64) (int64, error)
	// Dependents lists entries computed from a source, any revision.
	Dependents(ctx context.Context, scope, sourceID string, limit int) ([]string, error)
	// Parents lists entries built from the given entry.
	Parents(ctx context.Context, scope, key string) ([]string, error)
	BumpEpoch(ctx context.Context, scope string) (int64, error)
	// Acquire takes short-lived ownership of a computation. The token grows
	// with every grant, so a late owner can be told apart from the current one.
	Acquire(ctx context.Context, scope, key, owner string, ttl time.Duration) (token int64, held bool, err error)
	// Renew extends ownership without changing its token. It reports false
	// when the caller no longer owns the computation.
	Renew(ctx context.Context, scope, key, owner string, token int64, ttl time.Duration) (bool, error)
	Release(ctx context.Context, scope, key, owner string, token int64) error
	// Admit takes one of limit slots of a shared allowance named key for the
	// holder id until untilMs (wall clock); holders past their time are
	// dropped first. Leave gives the slot back. Several servers sharing a
	// store share the allowance.
	Admit(ctx context.Context, key, id string, limit int, untilMs int64) (bool, error)
	Leave(ctx context.Context, key, id string) error
	// Take removes one token from the shared bucket named key, refilled at
	// rate tokens per second up to burst. It reports false when empty.
	Take(ctx context.Context, key string, rate, burst float64) (bool, error)
	PutBlob(ctx context.Context, scope, kind, id string, data []byte, ttl time.Duration) error
	GetBlob(ctx context.Context, scope, kind, id string) ([]byte, error)
	DelBlob(ctx context.Context, scope, kind, id string) error
	Usage(ctx context.Context, scope string) (bytes, entries int64, err error)
	// Sweep drops references to expired entries, then evicts the least
	// valuable entries until the scope fits maxBytes.
	Sweep(ctx context.Context, scope string, maxBytes int64) (expired, evicted int, err error)
	// Scan pages through the entries of a scope for index rebuilds.
	Scan(ctx context.Context, scope, cursor string, n int) (entries []*Entry, next string, err error)
	Scopes(ctx context.Context) ([]string, error)
	Close() error
}

// WriteEvictions is implemented by stores that remove entries to make room
// for a new one. It returns how many they removed that way since start.
type WriteEvictions interface {
	EvictedOnWrite() uint64
}

// Value estimates what keeping an entry is worth per stored byte: the cost a
// reuse avoids, times how often reuse is expected before it expires.
func Value(e *Entry, nowMs int64) float64 {
	remaining := float64(e.ExpiresMs - nowMs)
	if remaining <= 0 {
		return -1
	}
	life := float64(e.ExpiresMs - e.CreatedMs)
	if life <= 0 {
		life = 1
	}
	age := float64(nowMs-e.CreatedMs) + 1000
	rate := float64(e.Hits()+1) / age // observed reuses per ms, with one prior
	expected := rate * remaining
	cost := float64(e.CostNs)
	if cost <= 0 {
		cost = 1000
	}
	size := float64(e.Size)
	if size <= 0 {
		size = 1
	}
	return expected * cost / size
}

// NowMs is the wall clock in milliseconds; tests replace it to cross expiry.
var NowMs = func() int64 { return time.Now().UnixMilli() }
