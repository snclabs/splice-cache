package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/graph"
)

func backends(t *testing.T) map[string]Store {
	out := map[string]Store{"memory": NewMemory()}
	if url := os.Getenv("SPLICECACHE_TEST_STORE_URL"); url != "" {
		r, err := NewRemote(RemoteOptions{URL: url, Prefix: "sc:test", Timeout: 2 * time.Second, MaxEntry: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Ping(context.Background()); err != nil {
			t.Fatalf("SPLICECACHE_TEST_STORE_URL is set but the store server is unreachable: %v", err)
		}
		t.Cleanup(func() { r.Close() })
		out["remote"] = r
	} else {
		t.Log("SPLICECACHE_TEST_STORE_URL not set: remote backend NOT RUN in this pass")
	}
	return out
}

var price = []byte(`{"unit_price":100,"currency":"KRW","billing_minutes":1}`)

func entry(key string, ttl time.Duration, epoch int64) *Entry {
	now := NowMs()
	return &Entry{Key: key, Namespace: "t", Op: "service_cost", OpVersion: 1, SchemaVersion: 1,
		Value: graph.Value{Kind: graph.KindMoney, Amount: 10000, Currency: "KRW", Label: "Alpha"}, ValueDigest: "d-" + key,
		Sources: []SourceRef{{ID: "price/seoul/alpha", Rev: 1}}, CreatedMs: now, ExpiresMs: now + ttl.Milliseconds(),
		Epoch: epoch, CostNs: 5000, Size: 300, State: StateReady}
}

func key(n int) string { return fmt.Sprintf("%064x", n) }

// The same contract must hold for every backend.
func TestStoreContract(t *testing.T) {
	for name, s := range backends(t) {
		t.Run(name, func(t *testing.T) { runContract(t, s) })
	}
}

func runContract(t *testing.T, s Store) {
	ctx := context.Background()
	scope := fmt.Sprintf("contract-%d", time.Now().UnixNano())
	src := []SourceCheck{{ID: "price/seoul/alpha", Want: 1, Base: 1}}

	epoch, rows, err := s.View(ctx, scope, []string{"price/seoul/alpha"})
	if err != nil || epoch != 1 || rows[0] != nil {
		t.Fatalf("fresh scope: epoch=%d rows=%v err=%v", epoch, rows, err)
	}
	if refused, err := s.Publish(ctx, scope, entry(key(1), time.Minute, 1), Cond{Epoch: 1, Sources: src}); err != nil || refused != "" {
		t.Fatalf("publish: %q %v", refused, err)
	}
	got, err := s.Get(ctx, scope, []string{key(1), key(2)})
	if err != nil || got[0] == nil || got[1] != nil || got[0].Value.Amount != 10000 || got[0].ValueDigest != "d-"+key(1) {
		t.Fatalf("get: %+v %v", got, err)
	}
	if other, _ := s.Get(ctx, scope+"-other", []string{key(1)}); other[0] != nil {
		t.Fatal("an entry was readable from another scope")
	}

	// Conditions.
	if refused, _ := s.Publish(ctx, scope, entry(key(3), time.Minute, 7), Cond{Epoch: 7, Sources: src}); refused != RefusedEpoch {
		t.Errorf("stale generation: %q", refused)
	}
	if refused, _ := s.Publish(ctx, scope, entry(key(3), time.Minute, 1), Cond{Epoch: 1, Sources: []SourceCheck{{ID: "price/seoul/alpha", Want: 2, Base: 1}}}); refused != RefusedSource {
		t.Errorf("stale source: %q", refused)
	}
	if refused, _ := s.Publish(ctx, scope, entry(key(3), time.Minute, 1), Cond{Epoch: 1, Owner: "me", Token: 99}); refused != RefusedLease {
		t.Errorf("no lease: %q", refused)
	}
	if refused, _ := s.Publish(ctx, scope, entry(key(3), time.Minute, 1), Cond{Epoch: 1, Deps: []DepRef{{Key: key(9), Digest: "x"}}}); refused != RefusedDep {
		t.Errorf("missing dependency: %q", refused)
	}
	if refused, _ := s.Publish(ctx, scope, entry(key(3), time.Minute, 1), Cond{Epoch: 1, Deps: []DepRef{{Key: key(1), Digest: "wrong"}}}); refused != RefusedDep {
		t.Errorf("changed dependency: %q", refused)
	}

	// A result built on another cannot outlive it, and is tracked as its consumer.
	parent := entry(key(4), time.Hour, 1)
	parent.Sources, parent.Deps = nil, []DepRef{{Key: key(1), Digest: "d-" + key(1)}}
	if refused, _ := s.Publish(ctx, scope, parent, Cond{Epoch: 1, Deps: parent.Deps}); refused != "" {
		t.Fatalf("publish parent: %q", refused)
	}
	if parents, _ := s.Parents(ctx, scope, key(1)); len(parents) != 1 || parents[0] != key(4) {
		t.Errorf("parents: %v", parents)
	}
	if deps, _ := s.Dependents(ctx, scope, "price/seoul/alpha", 10); len(deps) != 1 || deps[0] != key(1) {
		t.Errorf("dependents: %v", deps)
	}

	// Sources: revisions only move forward, starting above the catalog's.
	rev, err := s.SetSource(ctx, scope, "price/seoul/alpha", price, 1)
	if err != nil || rev != 2 {
		t.Fatalf("first stored revision: %d %v", rev, err)
	}
	if rev, _ = s.SetSource(ctx, scope, "price/seoul/alpha", price, 1); rev != 3 {
		t.Errorf("second stored revision: %d", rev)
	}
	if _, rows, _ = s.View(ctx, scope, []string{"price/seoul/alpha"}); rows[0] == nil || rows[0].Rev != 3 || rows[0].Price().UnitPrice != 100 {
		t.Errorf("view after update: %+v", rows[0])
	}
	if refused, _ := s.Publish(ctx, scope, entry(key(5), time.Minute, 1), Cond{Epoch: 1, Sources: src}); refused != RefusedSource {
		t.Errorf("publish against the old revision: %q", refused)
	}
	if _, err := s.SetSource(ctx, scope, "price/seoul/alpha", []byte(`{"unit_price":1}`), 1); err == nil {
		t.Error("a price row without a currency unit was accepted")
	}

	// Ownership of a computation, with a growing fencing token.
	t1, held, _ := s.Acquire(ctx, scope, key(6), "a", 150*time.Millisecond)
	if !held {
		t.Fatal("first acquire")
	}
	if _, held, _ = s.Acquire(ctx, scope, key(6), "b", time.Second); held {
		t.Fatal("two owners at once")
	}
	time.Sleep(200 * time.Millisecond)
	t2, held, _ := s.Acquire(ctx, scope, key(6), "b", 5*time.Second)
	if !held || t2 <= t1 {
		t.Fatalf("takeover after expiry: held=%v %d -> %d", held, t1, t2)
	}
	late := entry(key(6), time.Minute, 1)
	late.Sources = nil
	if refused, _ := s.Publish(ctx, scope, late, Cond{Epoch: 1, Owner: "a", Token: t1}); refused != RefusedLease {
		t.Errorf("an expired owner published: %q", refused)
	}
	if refused, _ := s.Publish(ctx, scope, late, Cond{Epoch: 1, Owner: "b", Token: t2}); refused != "" {
		t.Errorf("the current owner was refused: %q", refused)
	}
	if ok, _ := s.Renew(ctx, scope, key(6), "a", t1, time.Second); ok {
		t.Error("an expired owner renewed its lease")
	}
	if ok, _ := s.Renew(ctx, scope, key(6), "b", t2, 5*time.Second); !ok {
		t.Error("the current owner could not renew")
	}
	if refused, _ := s.Publish(ctx, scope, late, Cond{Epoch: 1, Owner: "b", Token: t2}); refused != "" {
		t.Errorf("renewing changed the token: %q", refused)
	}
	s.Release(ctx, scope, key(6), "a", t1) // a stale release must not free b's lease
	if _, held, _ = s.Acquire(ctx, scope, key(6), "c", time.Second); held {
		t.Error("a stale release freed the current owner's lease")
	}

	// Blobs expire.
	s.PutBlob(ctx, scope, "trace", "r1", []byte("x"), 100*time.Millisecond)
	if b, _ := s.GetBlob(ctx, scope, "trace", "r1"); string(b) != "x" {
		t.Error("blob lost")
	}
	time.Sleep(160 * time.Millisecond)
	if b, _ := s.GetBlob(ctx, scope, "trace", "r1"); b != nil {
		t.Error("blob outlived its time limit")
	}

	// Deleting removes the entry and every reference to it.
	if n, _ := s.Delete(ctx, scope, []string{key(1), key(404)}); n != 1 {
		t.Errorf("deleted %d", n)
	}
	if deps, _ := s.Dependents(ctx, scope, "price/seoul/alpha", 10); len(deps) != 0 {
		t.Errorf("dangling reference after delete: %v", deps)
	}

	// Budgets.
	_, n0, _ := s.Usage(ctx, scope)
	if refused, _ := s.Publish(ctx, scope, func() *Entry { e := entry(key(7), time.Minute, 1); e.Sources = nil; return e }(), Cond{Epoch: 1, MaxEntries: n0}); refused != "" {
		t.Errorf("a full namespace should make room for a new entry, got %q", refused)
	}
	if got, _ := s.Get(ctx, scope, []string{key(7)}); got[0] == nil {
		t.Error("the new entry was not stored")
	}
	if _, n, _ := s.Usage(ctx, scope); n > n0 {
		t.Errorf("entry budget exceeded: %d > %d", n, n0)
	}

	// Generation and expiry sweep.
	short := entry(key(8), 120*time.Millisecond, 1)
	short.Sources = nil
	s.Publish(ctx, scope, short, Cond{Epoch: 1})
	time.Sleep(180 * time.Millisecond)
	if got, _ := s.Get(ctx, scope, []string{key(8)}); got[0] != nil {
		t.Error("an expired entry was returned")
	}
	expired, _, err := s.Sweep(ctx, scope, 0)
	if err != nil || expired < 1 {
		t.Errorf("sweep: expired=%d err=%v", expired, err)
	}
	_, before, _ := s.Usage(ctx, scope)
	if _, evicted, _ := s.Sweep(ctx, scope, 1); evicted != int(before) {
		t.Errorf("a one-byte budget should evict all %d entries, evicted %d", before, evicted)
	}
	if b, n, _ := s.Usage(ctx, scope); b != 0 || n != 0 {
		t.Errorf("usage after eviction: %d bytes, %d entries", b, n)
	}
	if e2, _ := s.BumpEpoch(ctx, scope); e2 != 2 {
		t.Errorf("generation: %d", e2)
	}
	for i := 20; i < 25; i++ {
		e := entry(key(i), time.Minute, 2)
		e.Sources = nil
		s.Publish(ctx, scope, e, Cond{Epoch: 2})
	}
	seen, cursor := 0, ""
	for {
		page, next, err := s.Scan(ctx, scope, cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		seen += len(page)
		if next == "" {
			break
		}
		cursor = next
	}
	if seen != 5 {
		t.Errorf("scan saw %d of 5 entries", seen)
	}
	s.Sweep(ctx, scope, 1)

	// Shared allowances: slots and tokens.
	lim := "limits-" + scope
	if ok, _ := s.Admit(ctx, lim, "r1", 2, NowMs()+60000); !ok {
		t.Error("first slot refused")
	}
	if ok, _ := s.Admit(ctx, lim, "r2", 2, NowMs()+300); !ok {
		t.Error("second slot refused")
	}
	if ok, _ := s.Admit(ctx, lim, "r3", 2, NowMs()+60000); ok {
		t.Error("a third holder got one of two slots")
	}
	if ok, _ := s.Admit(ctx, lim, "r1", 2, NowMs()+60000); !ok {
		t.Error("a holder asking again was refused")
	}
	time.Sleep(350 * time.Millisecond) // r2's time runs out
	if ok, _ := s.Admit(ctx, lim, "r3", 2, NowMs()+60000); !ok {
		t.Error("an expired holder kept its slot")
	}
	s.Leave(ctx, lim, "r1")
	if ok, _ := s.Admit(ctx, lim, "r4", 2, NowMs()+60000); !ok {
		t.Error("a slot given back was not reusable")
	}
	taken := 0
	for i := 0; i < 5; i++ {
		if ok, err := s.Take(ctx, "rate-"+scope, 1, 3); err == nil && ok {
			taken++
		}
	}
	if taken != 3 {
		t.Errorf("a burst of 3 allowed %d", taken)
	}
	time.Sleep(1100 * time.Millisecond)
	if ok, _ := s.Take(ctx, "rate-"+scope, 1, 3); !ok {
		t.Error("the bucket did not refill")
	}
}
