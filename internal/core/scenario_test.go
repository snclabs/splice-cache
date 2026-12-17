package core

import (
	"context"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/store"
)

// T03: the four-question scenario from an empty cache. The cost function must
// run 2, 1, 0, 1 times and every amount must be right.
func TestT03PartialReuseAcrossRequests(t *testing.T) {
	// The whole-answer cache is switched off: only per-result reuse is under test.
	e := newEnv(t, func(c *config.Config) { c.Storage.ResponseCache = false }, nil, nil)
	steps := []struct {
		q            string
		leaf, reused int
		status       string
		field        string
		want         int64
		answer       string
	}{
		{"서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?", 2, 0, "miss", "total", 30000, "Alpha 10,000원, Beta 20,000원이며 합계는 30,000원입니다."},
		{"서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?", 1, 1, "partial", "difference", 20000, "Gamma가 Alpha보다 20,000원 더 비쌉니다."},
		{"서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?", 0, 2, "full", "total", 50000, "합계는 50,000원입니다."},
		{"서울에서 Beta 한 대는 100시간, Alpha 한 대는 150시간 쓴 합계는?", 1, 1, "partial", "total", 35000, "합계는 35,000원입니다."},
	}
	for i, st := range steps {
		r := e.ask(st.q)
		if r.Work.LeafExecutions != st.leaf || r.Cache.Reused != st.reused || r.Cache.Status != st.status {
			t.Errorf("step %c: leaf=%d reused=%d status=%s, want %d/%d/%s", 'A'+i, r.Work.LeafExecutions, r.Cache.Reused, r.Cache.Status, st.leaf, st.reused, st.status)
		}
		if got := amount(t, r, st.field); got != st.want {
			t.Errorf("step %c: %s=%d, want %d", 'A'+i, st.field, got, st.want)
		}
		if r.Answer != st.answer {
			t.Errorf("step %c: answer %q, want %q", 'A'+i, r.Answer, st.answer)
		}
		if r.Work.AggregateOps != 1 {
			t.Errorf("step %c: the combination must be produced for this request (aggregate_ops=%d)", 'A'+i, r.Work.AggregateOps)
		}
		if r.ModelCache.Status != "unsupported" || r.ModelCache.CachedTokens != nil {
			t.Errorf("step %c: model_cache=%+v", 'A'+i, r.ModelCache)
		}
	}
	// Four independent cost entries exist: Alpha 100h, Beta 100h, Gamma 100h, Alpha 150h.
	sc, _ := e.scopeOf(e.user, "demo")
	if _, n, _ := e.Store.Usage(t.Context(), sc.id); n != 4 {
		t.Errorf("stored entries = %d, want 4", n)
	}
	for label, want := range map[string]uint64{"Alpha": 2, "Beta": 1, "Gamma": 1} {
		if got := e.executions(e.user, "demo", label); got != want {
			t.Errorf("cost function ran %d times for %s, want %d", got, label, want)
		}
	}
}

// The assembled answer of an identical request is reused only while a fresh
// lookup returns the very entries it was built from.
func TestAssembledAnswerIsReusedOnlyWhileItsEntriesStand(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	now := time.Now().UnixMilli()
	store.NowMs = func() int64 { return now }
	defer func() { store.NowMs = func() int64 { return time.Now().UnixMilli() } }()

	first := e.ask(qC)  // computes both
	second := e.ask(qC) // reuses both, assembles, keeps the assembled answer
	third := e.ask(qC)  // verified reuse of the assembled answer
	if first.Cache.ResponseReused || second.Cache.ResponseReused || second.Work.AggregateOps != 1 {
		t.Fatalf("first=%+v second=%+v", first.Cache, second.Cache)
	}
	if !third.Cache.ResponseReused || third.Cache.Status != "full" || third.Work.AggregateOps != 0 || third.Answer != second.Answer {
		t.Fatalf("third: %+v %+v %q", third.Cache, third.Work, third.Answer)
	}
	raw, err := third.JSON()
	if err != nil || !jsonEqualIgnoringIDs(t, raw, third) {
		t.Fatalf("the pre-encoded form differs from the regular encoding: %s", raw)
	}
	if len(third.Nodes) != 3 || third.Nodes[0].Entry == "" {
		t.Errorf("explain lost its nodes on a reused answer: %+v", third.Nodes)
	}
	if tr, err := e.Explain(context.Background(), e.user, "demo", third.RequestID); err != nil || len(tr.Nodes) != 3 {
		t.Errorf("explain by id: %v", err)
	}

	// A changed source row: the assembled answer must not be used.
	e.setPrice("seoul", "beta", 250)
	r := e.ask(qC)
	if r.Cache.ResponseReused || amount(t, r, "total") != 55000 || r.Work.LeafExecutions != 1 {
		t.Fatalf("after a price change: %+v %v", r.Cache, r.Data)
	}
	e.ask(qC)
	if r = e.ask(qC); !r.Cache.ResponseReused || amount(t, r, "total") != 55000 {
		t.Fatalf("reuse should resume on the new entries: %+v", r.Cache)
	}
	// An expired entry: recompute, never the old answer.
	now += 2 * 3600 * 1000
	if r = e.ask(qC); r.Cache.ResponseReused || r.Work.LeafExecutions != 2 {
		t.Fatalf("after expiry: %+v %+v", r.Cache, r.Work)
	}
	// A namespace-wide invalidation.
	e.ask(qC)
	e.ask(qC)
	plan, _ := e.PreviewInvalidation(context.Background(), e.admin, "demo", "*")
	e.ApplyInvalidation(context.Background(), e.admin, "demo", plan.ID)
	if r = e.ask(qC); r.Cache.ResponseReused || r.Cache.Reused != 0 {
		t.Fatalf("after a namespace invalidation: %+v", r.Cache)
	}
	// Other cache modes and other scopes never take the shortcut.
	e.ask(qC)
	e.ask(qC)
	if r, _ := e.askWith(e.admin, AskRequest{Query: qC, Cache: "refresh"}); r.Cache.ResponseReused || r.Work.LeafExecutions != 2 {
		t.Fatalf("refresh took the shortcut: %+v", r.Cache)
	}
	other := &Principal{ID: "o", Role: RoleReader, Tenant: "other", Group: "ops", Namespaces: []string{"demo"}}
	if r, _ := e.askWith(other, AskRequest{Query: qC}); r.Cache.ResponseReused || r.Cache.Reused != 0 {
		t.Fatalf("another scope reused an assembled answer: %+v", r.Cache)
	}
}
