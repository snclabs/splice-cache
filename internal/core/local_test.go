package core

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/ops"
	"github.com/snclabs/splice-cache/internal/store"
)

// The per-thread fast path must give exactly the answer the full path gives,
// and must step aside whenever anything it relies on has moved.
func TestLocalFastPathMatchesFullPath(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	l := e.NewLocal("resp")
	q := []byte(qC)
	if _, ok := l.AppendAnswer(nil, e.user, q); ok {
		t.Fatal("answered a question nobody asked before")
	}
	e.ask(qC)
	if _, ok := l.AppendAnswer(nil, e.user, q); ok {
		t.Fatal("answered before any assembled answer existed")
	}
	full := e.ask(qC) // leaves the assembled answer
	raw, ok := l.AppendAnswer(nil, e.user, q)
	if !ok {
		t.Fatal("the fast path declined a verified repeat")
	}
	var got Response
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("not JSON: %s", raw)
	}
	if got.Answer != full.Answer || !got.Cache.ResponseReused || got.Cache.Status != "full" || got.RequestID == "" || got.RequestID == full.RequestID {
		t.Fatalf("fast answer differs: %+v", got)
	}
	l.Flush()
	st, _ := e.Stats(context.Background(), e.user, "demo", 0)
	if n := st["namespace"].(map[string]any)["since_start"].(ops.Summary).Requests; n != 3 {
		t.Errorf("requests counted = %d, want 3 (the fast one included)", n)
	}
	if tr, err := e.Explain(context.Background(), e.user, "demo", got.RequestID); err != nil || len(tr.Nodes) != 3 || tr.Interface != "resp" {
		t.Errorf("explain of a fast answer: %+v %v", tr, err)
	}
	other := &Principal{ID: "o", Role: RoleReader, Tenant: "other", Group: "ops", Namespaces: []string{"demo"}}
	if _, err := e.Explain(context.Background(), other, "demo", got.RequestID); err == nil {
		t.Error("another scope explained a fast answer")
	}
	if _, ok := l.AppendAnswer(nil, other, q); ok {
		t.Error("another scope got a fast answer")
	}
	// Every way the answer can become wrong must make the fast path decline.
	e.setPrice("seoul", "beta", 250)
	if _, ok := l.AppendAnswer(nil, e.user, q); ok {
		t.Fatal("fast path ignored a source change")
	}
	e.ask(qC)
	e.ask(qC)
	if raw, ok = l.AppendAnswer(nil, e.user, q); !ok || !strings.Contains(string(raw), "55,000") {
		t.Fatalf("fast path should resume on the new revision: %s", raw)
	}
	sc, _ := e.scopeOf(e.user, "demo")
	e.Store.Sweep(context.Background(), sc.id, 1) // evict everything
	if _, ok := l.AppendAnswer(nil, e.user, q); ok {
		t.Fatal("fast path served an evicted entry")
	}
	e.ask(qC)
	e.ask(qC)
	plan, _ := e.PreviewInvalidation(context.Background(), e.admin, "demo", "*")
	e.ApplyInvalidation(context.Background(), e.admin, "demo", plan.ID)
	if _, ok := l.AppendAnswer(nil, e.user, q); ok {
		t.Fatal("fast path ignored a namespace invalidation")
	}
	e.ask(qC)
	e.ask(qC)
	if _, ok := l.AppendAnswer(nil, e.user, q); !ok {
		t.Fatal("fast path should work again after recomputation")
	}
	now := time.Now().UnixMilli() + 2*3600*1000
	store.NowMs = func() int64 { return now }
	defer func() { store.NowMs = func() int64 { return time.Now().UnixMilli() } }()
	if _, ok := l.AppendAnswer(nil, e.user, q); ok {
		t.Fatal("fast path served an expired entry")
	}
}

func BenchmarkLocalLookup(b *testing.B) {
	e := newEnv(&testing.T{}, nil, nil, nil)
	e.ask(qC)
	e.ask(qC)
	l := e.NewLocal("bench")
	q := []byte(qC)
	var buf []byte
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var ok bool
		if buf, ok = l.AppendAnswer(buf[:0], e.user, q); !ok {
			b.Fatal("declined")
		}
		if i&63 == 63 {
			l.Flush()
		}
	}
}

func BenchmarkLocalLookupParallel(b *testing.B) {
	e := newEnv(&testing.T{}, nil, nil, nil)
	e.ask(qC)
	e.ask(qC)
	q := []byte(qC)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		l := e.NewLocal("bench")
		var buf []byte
		n := 0
		for pb.Next() {
			var ok bool
			if buf, ok = l.AppendAnswer(buf[:0], e.user, q); !ok {
				b.Fatal("declined")
			}
			if n++; n&63 == 0 {
				l.Flush()
			}
		}
	})
}

// observability.verify_sample_rate: a stored result that no longer matches its
// recomputation is detected, removed, and never returned.
func TestSampledVerificationCatchesAWrongStoredResult(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.Observability.VerifySampleRate = 1 }, nil, nil)
	first := e.ask(qC)
	if amount(t, first, "total") != 50000 {
		t.Fatal("setup")
	}
	ok := e.ask(qC)
	if ok.Cache.Reused != 2 || e.Metrics.Verified.Values()[`kind="exact",outcome="match"`] != 2 {
		t.Fatalf("matching entries should verify and stay: %+v %v", ok.Cache, e.Metrics.Verified.Values())
	}
	// Corrupt one stored value behind the cache's back.
	sc, _ := e.scopeOf(e.user, "demo")
	got, _ := e.Store.Get(context.Background(), sc.id, []string{ok.Nodes[0].Entry})
	got[0].Value.Amount = 1
	r := e.ask(qC)
	if amount(t, r, "total") != 50000 {
		t.Fatalf("a corrupted entry reached the answer: %v", r.Data)
	}
	if r.Nodes[0].Reason != "verification_mismatch" || r.Cache.Reused != 1 || r.Cache.Computed != 1 {
		t.Errorf("mismatch not reported: %+v %+v", r.Nodes[0], r.Cache)
	}
	if e.Metrics.Verified.Values()[`kind="exact",outcome="mismatch"`] != 1 || e.stored(e.user, "demo") != 1 {
		t.Errorf("the wrong entry was not removed: %v stored=%d", e.Metrics.Verified.Values(), e.stored(e.user, "demo"))
	}
	// With sampling on, the per-thread fast path leaves sampled requests to the full path.
	l := e.NewLocal("resp")
	if _, fast := l.AppendAnswer(nil, e.user, []byte(qC)); fast {
		t.Error("the fast path answered a request that was due for verification")
	}
}

// Two questions that differ only in a Korean subject word are different
// requests, however similar they look to the embedder.
func TestSimilarWordingWithAnotherSubjectIsNotReused(t *testing.T) {
	e := newEnv(t, nil, nil, nil) // default similarity threshold
	e.ask("doc:ops-note-1 에서 주문 서비스 응답이 느려진 원인을 알려줘")
	r := e.ask("doc:ops-note-1 에서 결제 서비스 응답이 느려진 원인을 알려줘")
	n := r.Nodes[0]
	if n.Action != "compute" {
		t.Fatalf("a question about another subject reused a stored result: %+v", n)
	}
	for _, rej := range n.Rejected {
		if rej.Reason != "wording_differs" {
			t.Errorf("unexpected rejection reason %q", rej.Reason)
		}
	}
}

// A request that joined a computation must not fail because the request that
// led it was cancelled, and must never share the leader's error object.
func TestJoinerSurvivesACancelledLeader(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.Hooks.BeforeLeaf = func(*graph.Node) { once.Do(func() { close(entered); <-release }) }
	leaderCtx, cancel := context.WithCancel(context.Background())
	leaderDone := make(chan *Error, 1)
	go func() {
		_, err := e.Ask(leaderCtx, e.user, &AskRequest{Query: qC, Namespace: "demo"}, "test", nil)
		leaderDone <- err
	}()
	<-entered
	joinerDone := make(chan struct{})
	var joined *Response
	var joinErr *Error
	go func() {
		joined, joinErr = e.askWith(e.user, AskRequest{Query: qC})
		close(joinerDone)
	}()
	for e.flights.Active() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	cancel() // the leader's client goes away
	close(release)
	lerr := <-leaderDone
	<-joinerDone
	if lerr == nil || lerr.Code != "CANCELLED" {
		t.Fatalf("leader: %v", lerr)
	}
	if joinErr != nil || amount(t, joined, "total") != 50000 {
		t.Fatalf("the joiner failed with the leader: %v", joinErr)
	}
}

// With a rate of 1 in N, the share of sampled requests is 1 in N whether the
// requests are answered by the fast path or by the full path.
func TestSamplingRateHoldsAcrossBothPaths(t *testing.T) {
	const n = 4
	e := newEnv(t, func(c *config.Config) { c.Observability.VerifySampleRate = n }, nil, nil)
	e.ask(qC)
	e.ask(qC)
	l := e.NewLocal("resp")
	matchesBefore := e.Metrics.Verified.Values()[`kind="exact",outcome="match"`]
	const total = 400
	for i := 0; i < total; i++ {
		if _, ok := l.AppendAnswer(nil, e.user, []byte(qC)); !ok {
			e.ask(qC) // the request the fast path stepped aside for
		}
	}
	// Each sampled request verifies the two results behind the answer.
	sampled := (e.Metrics.Verified.Values()[`kind="exact",outcome="match"`] - matchesBefore) / 2
	if sampled < total/n-2 || sampled > total/n+2 {
		t.Errorf("sampled %d of %d requests, want about %d", sampled, total, total/n)
	}
}
