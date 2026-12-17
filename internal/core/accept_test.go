package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/ops"
	"github.com/snclabs/splice-cache/internal/store"
)

const (
	qA = "서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?"
	qB = "서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?"
	qC = "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?"
)

func (e *testEnv) stored(p *Principal, ns string) int64 {
	sc, err := e.scopeOf(p, ns)
	if err != nil {
		e.t.Fatal(err)
	}
	_, n, _ := e.Store.Usage(context.Background(), sc.id)
	return n
}

func (e *testEnv) setPrice(region, service string, unit int64) {
	e.t.Helper()
	raw, _ := json.Marshal(map[string]any{"unit_price": unit, "currency": "KRW", "billing_minutes": 1})
	if _, err := e.SetSource(context.Background(), e.admin, "demo", "price/"+region+"/"+service, raw); err != nil {
		e.t.Fatal(err)
	}
}

// T05: variations of the same sentence must never leak a condition onto the
// wrong item, and a wrong reading must never be stored.
func TestT05ConditionVariants(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	cases := []struct {
		q     string
		field string
		want  int64
	}{
		{"서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 합계는?", "total", 30000},
		{"서울에서 Alpha, Beta, Gamma를 한 대씩 100시간 쓰는데 Beta는 제외하고 합계는?", "total", 40000},
		{"도쿄에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 합계는?", "total", 37000},
		{"서울에서 Beta 한 대는 100시간, Alpha 한 대는 150시간 쓴 합계는?", "total", 35000},
		{"서울에서 Beta에서 Alpha를 빼면 얼마야? 각각 한 대 100시간", "difference", 10000},
		{"서울에서 Alpha에서 Beta를 빼면 얼마야? 각각 한 대 100시간", "difference", -10000},
		{"서울에서 Alpha 2대를 6,000분 쓰면 얼마야?", "amount", 20000},
		{"Alpha는 서울, Beta는 도쿄에서 한 대씩 100시간 쓰면 합계는?", "total", 34000},
	}
	for _, c := range cases {
		r := e.ask(c.q)
		if got := amount(t, r, c.field); got != c.want {
			t.Errorf("%s\n  %s=%d, want %d", c.q, c.field, got, c.want)
		}
	}
	before := e.stored(e.user, "demo")
	for _, q := range []string{
		"서울에서 Alpha와 Beta를 한 대씩 합쳐서 100시간 쓰면 합계는?",
		"Alpha 한 대를 100시간 쓰면 얼마야?",
		"서울에서 Alpha 한 대를 한 달 쓰면 얼마야?",
		"방금 것에서 Beta만 빼고",
	} {
		_, err := e.askWith(e.user, AskRequest{Query: q})
		if err == nil || err.Status != 422 || err.Question == "" {
			t.Errorf("%s: want one clarifying question, got %v", q, err)
		}
	}
	if after := e.stored(e.user, "demo"); after != before {
		t.Errorf("an unanswerable question stored %d entries", after-before)
	}
	// 6,000 minutes and 100 hours are the same computation.
	r := e.ask("서울에서 알파 한 대를 6000분 쓰면 얼마야?")
	if r.Cache.Status != "full" {
		t.Errorf("6000 minutes should reuse the 100-hour result, got %s", r.Cache.Status)
	}
	// An omitted count is filled in as one and says so.
	r = e.ask("서울에서 Gamma를 100시간 쓰면 얼마야?")
	if len(r.Nodes) != 1 || len(r.Nodes[0].Assumed) != 1 || r.Nodes[0].Assumed[0] != "count=1" {
		t.Errorf("assumption not reported: %+v", r.Nodes)
	}
}

func TestFollowUpInheritsConfirmedConditionsOnly(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	first, err := e.askWith(e.user, AskRequest{Query: qA, ConversationID: "c1"})
	if err != nil || amount(t, first, "total") != 30000 {
		t.Fatal(err)
	}
	r, err := e.askWith(e.user, AskRequest{Query: "방금 것에서 Beta만 빼고", ConversationID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if amount(t, r, "amount") != 10000 || r.Cache.Status != "full" {
		t.Errorf("follow-up: %+v %+v", r.Data, r.Cache)
	}
	// Another conversation has nothing to inherit.
	if _, err := e.askWith(e.user, AskRequest{Query: "방금 것에서 Beta만 빼고", ConversationID: "c2"}); err == nil || err.Hint != "NO_PRIOR_CONTEXT" {
		t.Errorf("foreign conversation inherited state: %v", err)
	}
	// Another tenant using the same conversation id sees nothing either.
	other := &Principal{ID: "x", Role: RoleReader, Tenant: "other", Group: "ops", Namespaces: []string{"demo"}}
	if _, err := e.askWith(other, AskRequest{Query: "방금 것에서 Beta만 빼고", ConversationID: "c1"}); err == nil || err.Hint != "NO_PRIOR_CONTEXT" {
		t.Errorf("conversation state crossed tenants: %v", err)
	}
}

// T07: a coupled condition applies to the combination only, and a changed row
// invalidates only what read it.
func TestT07CoupledDiscountAndRowLevelInvalidation(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	r := e.ask("서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 합계는? 합계 30,000원 이상이면 10% 할인 적용해줘")
	if amount(t, r, "total") != 27000 || amount(t, r, "total_before") != 30000 {
		t.Fatalf("discounted total: %v", r.Data)
	}
	r = e.ask("서울에서 Alpha 한 대를 100시간 쓰면 얼마야?")
	if amount(t, r, "amount") != 10000 || r.Cache.Status != "full" || r.Work.LeafExecutions != 0 {
		t.Fatalf("the independent amount must be the undiscounted 10,000 from cache: %v %+v", r.Data, r.Cache)
	}
	e.ask(qB)
	e.ask(qC)

	e.setPrice("seoul", "alpha", 120)
	a := e.ask(qA)
	if amount(t, a, "total") != 32000 || a.Cache.Reused != 1 || a.Work.LeafExecutions != 1 {
		t.Errorf("A after the change: %v %+v", a.Data, a.Cache)
	}
	b := e.ask(qB)
	if amount(t, b, "difference") != 18000 || b.Cache.Status != "full" {
		t.Errorf("B after the change: %v %+v", b.Data, b.Cache)
	}
	c := e.ask(qC)
	if amount(t, c, "total") != 50000 || c.Cache.Status != "full" || c.Work.LeafExecutions != 0 {
		t.Errorf("C must be untouched: %v %+v", c.Data, c.Cache)
	}
	if n := e.executions(e.user, "demo", "Beta"); n != 1 {
		t.Errorf("Beta was recomputed (%d runs) although only the Alpha row changed", n)
	}
	if !strings.HasSuffix(a.Nodes[0].Source, "/alpha/v2") {
		t.Errorf("source label should name the new revision: %s", a.Nodes[0].Source)
	}
}

// T08: a computation that started before a source changed must not publish
// its result afterwards, and a preview made before the change must not apply.
func TestT08LateResultIsNotPublished(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.ask(qC) // Beta and Gamma are cached and must stay usable

	preview, perr := e.PreviewInvalidation(context.Background(), e.admin, "demo", "price/seoul/alpha")
	if perr != nil {
		t.Fatal(perr)
	}
	hold, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.Hooks.BeforeLeaf = func(n *graph.Node) {
		if n.Str("service") == "alpha" {
			once.Do(func() { close(entered); <-hold })
		}
	}
	type result struct {
		r   *Response
		err *Error
	}
	done := make(chan result, 1)
	go func() {
		r, err := e.askWith(e.user, AskRequest{Query: qA})
		done <- result{r, err}
	}()
	<-entered
	e.setPrice("seoul", "alpha", 120) // the row changes while the old computation is still running
	close(hold)
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	if amount(t, res.r, "total") != 32000 || res.r.Work.Replans != 1 {
		t.Errorf("the answer must be re-evaluated against the new revision: %v replans=%d", res.r.Data, res.r.Work.Replans)
	}
	if got := e.Metrics.PublishRefused.Values()[`reason="source_changed"`]; got != 1 {
		t.Errorf("late publish refusals = %d, want 1", got)
	}
	// The stored Alpha entry is the new revision's, and nothing older is reachable.
	r := e.ask("서울에서 Alpha 한 대를 100시간 쓰면 얼마야?")
	if amount(t, r, "amount") != 12000 || r.Cache.Status != "full" {
		t.Errorf("new revision not preserved: %v %+v", r.Data, r.Cache)
	}
	if c := e.ask(qC); c.Cache.Status != "full" {
		t.Errorf("unrelated nodes lost their entries: %+v", c.Cache)
	}
	if _, err := e.ApplyInvalidation(context.Background(), e.admin, "demo", preview.ID); err == nil || err.Code != "PLAN_STALE" {
		t.Errorf("a preview older than the change was applied: %v", err)
	}
}

func TestInvalidationPreviewThenApply(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.ask(qA)
	e.ask(qC)
	ctx := context.Background()
	if _, err := e.PreviewInvalidation(ctx, e.user, "demo", "price/seoul/alpha"); err == nil || err.Status != 403 {
		t.Fatalf("a reader previewed an invalidation: %v", err)
	}
	plan, err := e.PreviewInvalidation(ctx, e.admin, "demo", "price/seoul/alpha")
	if err != nil || plan.Affected != 1 {
		t.Fatalf("preview: %+v %v", plan, err)
	}
	if e.stored(e.user, "demo") != 3 {
		t.Fatal("a preview changed the store")
	}
	out, err := e.ApplyInvalidation(ctx, e.admin, "demo", plan.ID)
	if err != nil || out["removed_entries"] != 1 {
		t.Fatalf("apply: %v %v", out, err)
	}
	if _, err := e.ApplyInvalidation(ctx, e.admin, "demo", plan.ID); err == nil || err.Code != "PLAN_NOT_FOUND" {
		t.Errorf("a plan was applied twice: %v", err)
	}
	r := e.ask(qA)
	if r.Cache.Reused != 1 || r.Work.LeafExecutions != 1 || amount(t, r, "total") != 30000 {
		t.Errorf("only Alpha should be recomputed: %+v", r.Cache)
	}
	// Whole-namespace invalidation moves the generation.
	all, _ := e.PreviewInvalidation(ctx, e.admin, "demo", "*")
	if _, err := e.ApplyInvalidation(ctx, e.admin, "demo", all.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.ask(qC); r.Cache.Reused != 0 || r.Work.LeafExecutions != 2 {
		t.Errorf("entries survived a namespace invalidation: %+v", r.Cache)
	}
}

// T10 (one process): twenty identical concurrent requests compute once.
func TestT10ConcurrentRequestsComputeOnce(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	var runs atomic.Int32
	release := make(chan struct{})
	e.Hooks.BeforeLeaf = func(*graph.Node) { runs.Add(1); <-release }
	const n = 20
	var wg sync.WaitGroup
	var joined, computed atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := e.askWith(e.user, AskRequest{Query: "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"})
			if err != nil || amount(t, r, "amount") != 10000 {
				t.Errorf("request failed: %v", err)
				return
			}
			joined.Add(int32(r.Cache.Joined))
			computed.Add(int32(r.Cache.Computed))
		}()
	}
	for e.flights.Active() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()
	if runs.Load() != 1 || computed.Load() != 1 || joined.Load() != n-1 {
		t.Errorf("runs=%d computed=%d joined=%d, want 1/1/%d", runs.Load(), computed.Load(), joined.Load(), n-1)
	}
}

// T11: nothing crosses a tenant, an access group or a namespace.
func TestT11Isolation(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	a := e.ask(qA)
	others := []*Principal{
		{ID: "t", Role: RoleReader, Tenant: "other", Group: "ops", Namespaces: []string{"demo"}},
		{ID: "g", Role: RoleReader, Tenant: "acme", Group: "finance", Namespaces: []string{"demo"}},
	}
	for _, p := range others {
		r, err := e.askWith(p, AskRequest{Query: qA})
		if err != nil || r.Cache.Reused != 0 || r.Work.LeafExecutions != 2 {
			t.Errorf("%s reused another scope's results: %+v %v", p.ID, r, err)
		}
		if _, err := e.Explain(context.Background(), p, "demo", a.RequestID); err == nil || err.Status != 404 {
			t.Errorf("%s read another scope's explanation", p.ID)
		}
		if _, err := e.Entry(context.Background(), p, "demo", a.Nodes[0].Entry); err == nil {
			// a.Nodes[0] was computed, so it has no entry id; use a reuse below
		}
	}
	b := e.ask(qA)
	for _, p := range others {
		if _, err := e.Entry(context.Background(), p, "demo", b.Nodes[0].Entry); err == nil || err.Status != 404 {
			t.Errorf("%s read another scope's entry: %v", p.ID, err)
		}
		st, _ := e.Stats(context.Background(), p, "demo", 0)
		ns := st["namespace"].(map[string]any)
		if ns["stored_entries"].(int64) != 2 || st["server"] != nil {
			t.Errorf("%s sees statistics beyond its scope: %v", p.ID, ns)
		}
	}
	if _, err := e.askWith(e.user, AskRequest{Query: qA, Namespace: "prod"}); err == nil || err.Status != 403 {
		t.Errorf("a credential used a namespace it was not granted: %v", err)
	}
	if _, err := e.Entry(context.Background(), e.user, "demo", b.Nodes[0].Entry); err != nil {
		t.Errorf("owner cannot inspect its own entry: %v", err)
	}
	// A credential withdrawn while the request runs gets no answer.
	valid := atomic.Bool{}
	valid.Store(true)
	revoked := &Principal{ID: "r", Role: RoleReader, Tenant: "acme", Group: "ops", Namespaces: []string{"demo"}, Valid: valid.Load}
	e.Hooks.BeforeLeaf = func(*graph.Node) { valid.Store(false) }
	if _, err := e.askWith(revoked, AskRequest{Query: "서울에서 Gamma 한 대를 100시간 쓰면 얼마야?"}); err == nil || err.Code != "CREDENTIAL_REVOKED" {
		t.Errorf("a revoked credential received an answer: %v", err)
	}
}

func TestCacheModes(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	if _, err := e.askWith(e.user, AskRequest{Query: qA, Cache: "only"}); err == nil || err.Status != 409 || err.Code != "CACHE_INCOMPLETE" {
		t.Fatalf("only on an empty cache: %v", err)
	}
	if _, err := e.askWith(e.user, AskRequest{Query: qA, Cache: "bypass"}); err == nil || err.Status != 403 {
		t.Fatalf("a reader used bypass: %v", err)
	}
	r, err := e.askWith(e.admin, AskRequest{Query: qA, Cache: "bypass"})
	if err != nil || r.Cache.Status != "bypass" || r.Work.LeafExecutions != 2 || e.stored(e.admin, "demo") != 0 {
		t.Fatalf("bypass must neither read nor write: %+v stored=%d", r, e.stored(e.admin, "demo"))
	}
	e.ask(qA)
	if r, err := e.askWith(e.user, AskRequest{Query: qA, Cache: "only"}); err != nil || r.Cache.Status != "full" {
		t.Fatalf("only on a warm cache: %v", err)
	}
	r, err = e.askWith(e.admin, AskRequest{Query: qA, Cache: "refresh"})
	if err != nil || r.Work.LeafExecutions != 2 || r.Cache.Reused != 0 {
		t.Fatalf("refresh must recompute: %+v %v", r, err)
	}
	// An unknown cache mode is a client error.
	if _, err := e.askWith(e.user, AskRequest{Query: qA, Cache: "sometimes"}); err == nil || err.Status != 400 {
		t.Fatalf("bad mode accepted: %v", err)
	}
}

// T09 (clock part) and F07: an entry stops being served at its absolute expiry.
func TestExpiryIsAbsolute(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	now := time.Now().UnixMilli()
	store.NowMs = func() int64 { return now }
	defer func() { store.NowMs = func() int64 { return time.Now().UnixMilli() } }()
	if _, err := e.askWith(e.user, AskRequest{Query: "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?", TTLS: 10}); err != nil {
		t.Fatal(err)
	}
	e.ask("서울에서 Beta 한 대를 100시간 쓰면 얼마야?")
	now += 5000
	r := e.ask("서울에서 Alpha 한 대를 100시간 쓰면 얼마야?")
	if r.Cache.Status != "full" {
		t.Fatal("entry gone before its deadline")
	}
	now += 6000 // reading it must not have extended its life
	if r := e.ask("서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"); r.Cache.Status != "miss" {
		t.Errorf("an expired entry was served: %+v", r.Cache)
	}
	if r := e.ask("서울에서 Beta 한 대를 100시간 쓰면 얼마야?"); r.Cache.Status != "full" {
		t.Errorf("an entry with a longer deadline was lost: %+v", r.Cache)
	}
	now += 3600 * 1000
	expired, _ := e.SweepOnce(context.Background())
	if expired != 2 || e.stored(e.user, "demo") != 0 {
		t.Errorf("sweep removed %d, %d left", expired, e.stored(e.user, "demo"))
	}
}

// T14 (capacity part): budgets hold, and the least valuable entry goes first.
func TestT14CapacityLimits(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.Resources.MaxEntriesPerNamespace = 3 }, nil, nil)
	for i := 1; i <= 8; i++ {
		e.ask(fmt.Sprintf("서울에서 Alpha %d대를 100시간 쓰면 얼마야?", i))
		if n := e.stored(e.user, "demo"); n > 3 {
			t.Fatalf("entry limit exceeded: %d", n)
		}
	}
	e2 := newEnv(t, func(c *config.Config) { c.Storage.MaxNamespaceBytes = 1200 }, nil, nil)
	for i := 1; i <= 8; i++ {
		r := e2.ask(fmt.Sprintf("서울에서 Beta %d대를 100시간 쓰면 얼마야?", i))
		if amount(t, r, "amount") != int64(i)*20000 {
			t.Fatal("wrong amount under memory pressure")
		}
		sc, _ := e2.scopeOf(e2.user, "demo")
		if b, _, _ := e2.Store.Usage(context.Background(), sc.id); b > 1200 {
			t.Fatalf("byte budget exceeded: %d", b)
		}
	}
	e3 := newEnv(t, func(c *config.Config) { c.Storage.MaxEntryBytes = 64 }, nil, nil)
	if r := e3.ask(qA); amount(t, r, "total") != 30000 || e3.stored(e3.user, "demo") != 0 {
		t.Errorf("an entry over the per-entry limit was stored")
	}
}

// T15: a cancelled or timed-out request publishes nothing.
func TestT15CancellationStoresNothing(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	e.Hooks.BeforeLeaf = func(*graph.Node) { cancel() }
	_, err := e.Ask(ctx, e.user, &AskRequest{Query: qA, Namespace: "demo"}, "test", nil)
	if err == nil || err.Code != "CANCELLED" {
		t.Fatalf("want CANCELLED, got %v", err)
	}
	if n := e.stored(e.user, "demo"); n != 0 {
		t.Errorf("a cancelled request stored %d entries", n)
	}
	e.Hooks.BeforeLeaf = func(*graph.Node) { time.Sleep(60 * time.Millisecond) }
	_, err = e.askWith(e.user, AskRequest{Query: qA, DeadlineMs: 20})
	if err == nil || err.Status != 504 {
		t.Fatalf("want a timeout, got %v", err)
	}
	if n := e.stored(e.user, "demo"); n != 0 {
		t.Errorf("a timed-out request stored %d entries", n)
	}
	e.Hooks.BeforeLeaf = nil
	e.Drain()
	if _, err := e.askWith(e.user, AskRequest{Query: qA}); err == nil || err.Status != 503 {
		t.Errorf("a draining server accepted work: %v", err)
	}
}

func TestPlanOnlyComputesAndStoresNothing(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	r, err := e.askWith(e.user, AskRequest{Query: qA, PlanOnly: true})
	if err != nil || r.Plan == nil || len(r.Plan.Nodes) != 3 || len(r.Sources) != 2 {
		t.Fatalf("plan: %+v %v", r, err)
	}
	if e.stored(e.user, "demo") != 0 || e.executions(e.user, "demo", "Alpha") != 0 {
		t.Error("planning ran or stored a computation")
	}
}

func TestLimitsAndValidation(t *testing.T) {
	e := newEnv(t, func(c *config.Config) {
		c.Limits.MaxQueryBytes = 64
		c.Limits.TenantRatePerS = 1
		c.Limits.TenantBurst = 2
	}, nil, nil)
	if _, err := e.askWith(e.user, AskRequest{Query: strings.Repeat("가", 40)}); err == nil || err.Status != 413 {
		t.Errorf("oversized question: %v", err)
	}
	if _, err := e.askWith(e.user, AskRequest{Query: " "}); err == nil || err.Status != 400 {
		t.Errorf("empty question: %v", err)
	}
	if _, err := e.askWith(e.user, AskRequest{Query: "오늘 날씨 어때?"}); err == nil || err.Status != 422 || err.Code != "UNSUPPORTED_QUERY" {
		t.Errorf("unsupported question without an engine: %v", err)
	}
	var limited bool
	for i := 0; i < 5; i++ {
		if _, err := e.askWith(e.user, AskRequest{Query: "서울에서 Alpha 한 대 100시간 얼마?"}); err != nil && err.Status == 429 {
			limited = true
		}
	}
	if !limited {
		t.Error("the per-namespace rate limit never applied")
	}
	e2 := newEnv(t, nil, nil, nil)
	if _, err := e2.askWith(e2.user, AskRequest{Query: "부산에서 Alpha 한 대를 100시간 쓰면 얼마야?"}); err == nil || err.Status != 422 {
		t.Errorf("an unknown region was priced: %v", err)
	}
}

// --- model engine tests use a scripted stand-in, clearly not a real engine ---

// scriptedEngine is a TEST DOUBLE. It proves how SpliceCache accounts for and
// isolates engine calls; it proves nothing about any real engine.
type scriptedEngine struct {
	mu           sync.Mutex
	revision     string
	revisionDown bool // the model listing cannot be read
	calls        int
	reportKV     bool
	seen         map[string]int // salt+prefix -> prefix tokens already computed
	salts        []string
	answer       func(r engine.Request) string
	failNext     bool
}

func (s *scriptedEngine) Name() string   { return "vllm" }
func (s *scriptedEngine) Model() string  { return "scripted" }
func (s *scriptedEngine) Isolates() bool { return true }
func (s *scriptedEngine) Revision(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revisionDown {
		return "", fmt.Errorf("model listing unavailable")
	}
	return s.revision, nil
}
func (s *scriptedEngine) PrefixCounters(context.Context) (float64, float64, bool, error) {
	return 0, 0, false, nil
}
func (s *scriptedEngine) Generate(_ context.Context, r engine.Request) (*engine.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext {
		s.failNext = false
		return nil, fmt.Errorf("scripted failure")
	}
	s.calls++
	s.salts = append(s.salts, r.Salt)
	prefixTokens := len(strings.Fields(r.System + " " + r.Prefix))
	res := &engine.Result{Text: s.answer(r), PromptTokens: prefixTokens + len(strings.Fields(r.Question))}
	if s.reportKV {
		key := r.Salt + "\x00" + r.System + r.Prefix
		res.CachedKnown, res.CachedTokens = true, s.seen[key]
		s.seen[key] = prefixTokens
	}
	return res, nil
}

func newScripted(answer func(engine.Request) string) *scriptedEngine {
	return &scriptedEngine{revision: "rev-1", reportKV: true, seen: map[string]int{}, answer: answer}
}

// T04: evidence already extracted from two documents is reused; only the new
// document is read.
func TestT04EvidencePerDocument(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	first := e.ask("운영 노트 1과 운영 노트 2에서 지연의 원인을 비교해줘")
	if first.Work.LeafExecutions != 2 {
		t.Fatalf("first pass: %+v", first.Work)
	}
	doc, _ := json.Marshal(map[string]any{"title": "운영 노트 3", "text": "지난 분기 결제 승인이 지연되었다.\n원인은 인증서 만료로 외부 연동이 실패한 것이다.\n영향으로 결제 성공률이 9분 동안 12% 낮아졌다."})
	if _, err := e.SetSource(context.Background(), e.admin, "demo", "doc/ops-note-3", doc); err != nil {
		t.Fatal(err)
	}
	r := e.ask("doc:ops-note-1, doc:ops-note-2, doc:ops-note-3 에서 지연의 원인을 비교해줘")
	if r.Cache.Reused != 2 || r.Work.LeafExecutions != 1 {
		t.Fatalf("only the new document should be read: %+v %+v", r.Cache, r.Work)
	}
	docs := r.Data["documents"].([]map[string]any)
	if len(docs) != 3 {
		t.Fatalf("documents: %v", docs)
	}
	for _, d := range docs {
		quotes := d["quotes"].([]map[string]any)
		if len(quotes) == 0 {
			t.Errorf("%v has no evidence", d["label"])
		}
		for _, q := range quotes {
			if !strings.Contains(q["text"].(string), "원인") && !strings.Contains(q["text"].(string), "탓") {
				t.Errorf("%v cites a passage that is not about the cause: %v", d["label"], q["text"])
			}
		}
	}
	// Editing one document invalidates only its evidence.
	doc, _ = json.Marshal(map[string]any{"title": "운영 노트 3", "text": "원인은 방화벽 규칙 변경으로 연동이 차단된 것이다."})
	e.SetSource(context.Background(), e.admin, "demo", "doc/ops-note-3", doc)
	r = e.ask("doc:ops-note-1, doc:ops-note-2, doc:ops-note-3 에서 지연의 원인을 비교해줘")
	if r.Cache.Reused != 2 || r.Work.LeafExecutions != 1 || !strings.Contains(r.Answer, "방화벽") {
		t.Errorf("after the edit: %+v %s", r.Cache, r.Answer)
	}
}

// T06: an exact-key miss finds a candidate by resemblance and reuses it only
// when the conditions match. The embedder here is the built-in lexical one,
// so this shows re-wording, not synonymy.
func TestT06SemanticCandidatesAreVerified(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.Semantic.MinSimilarity = 0.55 }, nil, nil)
	base := e.ask("doc:ops-note-1 에서 Alpha 연결 대기가 길어진 원인을 알려줘")
	if base.Work.LeafExecutions != 1 {
		t.Fatal("setup")
	}
	same := e.ask("doc:ops-note-1 에서 Alpha 연결 대기 시간이 길어진 원인 알려줘")
	if same.Cache.Reused != 1 || same.Nodes[0].Reason != "semantic" || same.Work.EmbeddingCalls != 1 || same.Work.LeafExecutions != 0 {
		t.Fatalf("a re-worded question should reuse by meaning: %+v %+v", same.Cache, same.Nodes[0])
	}
	opposite := e.ask("doc:ops-note-1 에서 Alpha 연결 대기가 길어진 영향을 알려줘")
	n := opposite.Nodes[0]
	if n.Action != "compute" || len(n.Rejected) == 0 || n.Rejected[0].Reason != "aspect_differs" {
		t.Fatalf("cause must not answer effect: %+v", n)
	}
	otherSubject := e.ask("doc:ops-note-1 에서 Beta 연결 대기가 길어진 원인을 알려줘")
	if n := otherSubject.Nodes[0]; n.Action != "compute" || len(n.Rejected) == 0 || n.Rejected[0].Reason != "subject_differs" {
		t.Fatalf("another subject was reused: %+v", n)
	}
	// The same wording against another document never matches: the document is part of the partition.
	if r := e.ask("doc:ops-note-2 에서 Alpha 연결 대기가 길어진 원인을 알려줘"); r.Nodes[0].Action != "compute" || len(r.Nodes[0].Rejected) != 0 {
		t.Fatalf("a candidate crossed documents: %+v", r.Nodes[0])
	}
	// The index can be lost and rebuilt without changing answers.
	sc, _ := e.scopeOf(e.user, "demo")
	e.Index.DropScope(sc.id)
	if r := e.ask("doc:ops-note-1 에서 Alpha의 연결 대기가 길어진 원인을 알려줘"); r.Nodes[0].Reason == "semantic" {
		t.Fatal("a dropped index still produced candidates")
	}
	out, err := e.RebuildIndex(context.Background(), e.admin, "demo")
	if err != nil || out["vectors"].(int) < 3 {
		t.Fatalf("rebuild: %v %v", out, err)
	}
	if r := e.ask("doc:ops-note-1 에서 Alpha 연결 대기 시간이 왜 길어진 원인"); r.Answer == "" {
		t.Fatal("no answer after rebuild")
	}
	if r := e.ask("doc:ops-note-1 에서 Alpha 연결 대기 시간이 길어진 원인 알려줘"); r.Cache.Reused != 1 {
		t.Fatalf("exact reuse lost after rebuild: %+v", r.Cache)
	}
}

// T13 and the accounting side of F10, against the scripted stand-in.
func TestT13ModelBoundResultsAndTokenAccounting(t *testing.T) {
	eng := newScripted(func(r engine.Request) string {
		if strings.Contains(r.System, "evidence") {
			return `{"quotes": ["원인은 Alpha 연결 풀의 최대 연결 수가 50으로 설정되어 연결 대기가 길어진 것이다."]}`
		}
		return "scripted answer"
	})
	e := newEnv(t, func(c *config.Config) { c.Inference.Engine, c.Inference.PrefixCache = "vllm", "optional" }, nil, eng)

	q1 := "doc:ops-note-1 에서 응답이 느려진 원인을 알려줘"
	r := e.ask(q1)
	if r.Work.LLMCalls != 1 || r.ModelCache.Status != "miss" || *r.ModelCache.CachedTokens != 0 {
		t.Fatalf("first engine call: %+v %+v", r.Work, r.ModelCache)
	}
	// Same document, different question: the engine reports the shared prefix as reused.
	r = e.ask("doc:ops-note-1 에서 취한 조치를 알려줘")
	if r.ModelCache.Status != "hit" || *r.ModelCache.CachedTokens <= 0 {
		t.Fatalf("shared prefix not reported: %+v", r.ModelCache)
	}
	// A result served from the result cache calls no model at all.
	r = e.ask(q1)
	if r.Work.LLMCalls != 0 || r.ModelCache.Status != "not_invoked" || r.ModelCache.CachedTokens != nil {
		t.Fatalf("cached result: %+v %+v", r.Work, r.ModelCache)
	}
	// Another scope never shares an engine-side prefix: its salt differs.
	other := &Principal{ID: "o", Role: RoleReader, Tenant: "other", Group: "ops", Namespaces: []string{"demo"}}
	ro, err := e.askWith(other, AskRequest{Query: q1})
	if err != nil || ro.ModelCache.Status != "miss" || *ro.ModelCache.CachedTokens != 0 {
		t.Fatalf("prefix reuse crossed scopes: %+v %v", ro, err)
	}
	if eng.salts[0] == "" || eng.salts[0] != eng.salts[1] || eng.salts[0] == eng.salts[len(eng.salts)-1] {
		t.Fatalf("salts: %v", eng.salts)
	}
	// A new model build must not reuse results of the old one.
	eng.mu.Lock()
	eng.revision = "rev-2"
	eng.mu.Unlock()
	e.revAt.Store(0)
	r = e.ask(q1)
	if r.Cache.Reused != 0 || r.Work.LLMCalls != 1 {
		t.Fatalf("a result of another model build was reused: %+v", r.Cache)
	}
	// So must a changed prompt.
	cfg := *e.Config()
	cfg.Inference.PromptRevision = "p2"
	e.SetConfig(&cfg)
	if r = e.ask(q1); r.Cache.Reused != 0 {
		t.Fatalf("a result of another prompt revision was reused: %+v", r.Cache)
	}
	// An engine that reports no reused-token figure yields "unknown", never zero.
	eng.mu.Lock()
	eng.reportKV = false
	eng.mu.Unlock()
	eng.answer = func(engine.Request) string {
		return `{"quotes": ["원인은 Beta 소비자 그룹의 재조정이 반복되어 메시지 처리가 멈춘 것이다."]}`
	}
	r = e.ask("doc:ops-note-2 에서 색인 지연의 원인을 알려줘")
	if r.ModelCache.Status != "unknown" || r.ModelCache.CachedTokens != nil {
		t.Fatalf("missing instrumentation must read unknown: %+v", r.ModelCache)
	}
}

// T11 (verification part): evidence that is not in the document is discarded.
func TestUnverifiableEvidenceIsNeverStored(t *testing.T) {
	eng := newScripted(func(engine.Request) string { return `{"quotes": ["원인은 디스크 장애였다."]}` })
	e := newEnv(t, func(c *config.Config) { c.Inference.Engine = "vllm"; c.Limits.LeafRetries = 0 }, nil, eng)
	_, err := e.askWith(e.user, AskRequest{Query: "doc:ops-note-1 에서 지연의 원인을 알려줘"})
	if err == nil || err.Code != "VERIFICATION_FAILED" {
		t.Fatalf("a fabricated quote was accepted: %v", err)
	}
	if e.stored(e.user, "demo") != 0 {
		t.Error("an unverified result was stored")
	}
}

func TestModelPlanIsValidatedAgainstTheQuestion(t *testing.T) {
	plans := []string{
		// invents a number and a third subject
		`{"plan_version":1,"nodes":[{"id":"a","op":"llm_answer","args":{"question":"What changed in the 2031 policy?"},"deps":[]}],"output":"a"}`,
		// valid
		`{"plan_version":1,"nodes":[{"id":"a","op":"llm_answer","args":{"question":"What is prefix caching?"},"deps":[]},{"id":"b","op":"llm_answer","args":{"question":"What is result caching?"},"deps":[]},{"id":"c","op":"synthesize","args":{"question":"Compare prefix caching and result caching"},"deps":["a","b"]}],"output":"c"}`,
	}
	i := 0
	eng := newScripted(func(r engine.Request) string {
		if strings.Contains(r.System, "split a question") {
			p := plans[i%len(plans)]
			i++
			return p
		}
		return "answer to: " + r.Question
	})
	e := newEnv(t, func(c *config.Config) { c.Inference.Engine = "vllm" }, nil, eng)
	q := "What is prefix caching and what is result caching, and how do they compare?"
	r := e.ask(q)
	if r.Work.PlannerCalls != 2 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "2031") {
		t.Fatalf("the invented plan should be discarded and planning retried: %+v notes=%v", r.Work, r.Notes)
	}
	if r.Work.LLMCalls != 3 || r.Cache.Eligible != 3 || r.Cache.Computed != 3 {
		t.Fatalf("two sub-answers and one synthesis expected: %+v %+v", r.Work, r.Cache)
	}
	// Repeating it costs no planning and no model call.
	r = e.ask(q)
	if r.Work.PlannerCalls != 0 || r.Work.LLMCalls != 0 || r.Cache.Status != "full" {
		t.Fatalf("repeat: %+v %+v", r.Work, r.Cache)
	}
	// A short question is answered in one step without asking for a plan.
	before := eng.calls
	r = e.ask("What is a lease?")
	if r.Work.PlannerCalls != 0 || eng.calls != before+1 {
		t.Fatalf("a short question was sent to the planner: %+v", r.Work)
	}
}

func TestDoctorReportsWhatItObserved(t *testing.T) {
	eng := newScripted(func(r engine.Request) string {
		// answer the probe's shelf questions from the document it sent
		for _, line := range strings.Split(r.Prefix, "\n") {
			var shelf int
			fmt.Sscanf(r.Question, "Which access code does shelf %d hold?", &shelf)
			if strings.HasPrefix(line, fmt.Sprintf("Shelf %d holds", shelf)) {
				return strings.Fields(line)[6]
			}
		}
		return "?"
	})
	e := newEnv(t, func(c *config.Config) { c.Inference.Engine, c.Inference.PrefixCache = "vllm", "required" }, nil, eng)
	rep, err := e.Doctor(context.Background(), e.admin, true)
	if err != nil {
		t.Fatal(err)
	}
	find := func(name string) Check {
		for _, c := range rep["checks"].([]Check) {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("no check %q", name)
		return Check{}
	}
	if c := find("model prefix reuse"); c.Status != "PASS" {
		t.Fatalf("probe against a reusing, isolating engine: %+v", c)
	}
	if e.Info(e.admin)["features"].(map[string]string)["F10_model_prefix_reuse"] != "ready" {
		t.Error("F10 not marked ready after a passing probe")
	}
	eng.mu.Lock()
	eng.reportKV = false
	eng.mu.Unlock()
	rep, _ = e.Doctor(context.Background(), e.admin, true)
	if c := find("model prefix reuse"); c.Status == "PASS" {
		t.Fatal("stale result")
	}
	rep, _ = e.Doctor(context.Background(), e.admin, true)
	for _, c := range rep["checks"].([]Check) {
		if c.Name == "model prefix reuse" && c.Status != "UNKNOWN" {
			t.Fatalf("an engine that reports nothing must read UNKNOWN, got %s", c.Status)
		}
	}
	if rep["ok"] != false {
		t.Error("strict mode passed with prefix reuse unverified")
	}
	if _, err := e.Doctor(context.Background(), e.user, false); err == nil || err.Status != 403 {
		t.Error("a reader ran the doctor")
	}
}

// While the model build cannot be identified, results that depend on the
// model are neither reused nor stored; the answer says so. Caching resumes
// as soon as the build is known again.
func TestUnidentifiedModelBuildIsNeverCached(t *testing.T) {
	eng := newScripted(func(engine.Request) string {
		return `{"quotes": ["원인은 Alpha 연결 풀의 최대 연결 수가 50으로 설정되어 연결 대기가 길어진 것이다."]}`
	})
	eng.revisionDown = true
	e := newEnv(t, func(c *config.Config) { c.Inference.Engine = "vllm" }, nil, eng)
	q := "doc:ops-note-1 에서 응답이 느려진 원인을 알려줘"
	for i := 0; i < 2; i++ {
		r := e.ask(q)
		if r.Work.LLMCalls != 1 || r.Cache.Eligible != 0 || r.Cache.Reused != 0 {
			t.Fatalf("ask %d: %+v %+v", i, r.Work, r.Cache)
		}
		if len(r.Notes) == 0 || !strings.Contains(r.Notes[0], "could not be identified") {
			t.Errorf("ask %d: the answer does not say why nothing was cached: %v", i, r.Notes)
		}
	}
	if n := e.stored(e.user, "demo"); n != 0 {
		t.Fatalf("%d results stored under an unidentified model build", n)
	}
	if _, err := e.askWith(e.user, AskRequest{Query: q, Cache: "only"}); err == nil || err.Code != "CACHE_INCOMPLETE" {
		t.Errorf("cache=only answered from nothing: %v", err)
	}
	eng.mu.Lock()
	eng.revisionDown = false
	eng.mu.Unlock()
	e.ask(q)
	if r := e.ask(q); r.Cache.Status != "full" || r.Work.LLMCalls != 0 {
		t.Errorf("caching did not resume once the build was known: %+v %+v", r.Cache, r.Work)
	}
}

// Statistics count every failed request as an error, and the server-side
// part separately, like the requests metric does.
func TestStatisticsCountClientAndServerErrors(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.ask(qC)
	e.askWith(e.user, AskRequest{Query: "Alpha 한 대를 100시간 쓰면 얼마야?"}) // 422
	e.askWith(e.user, AskRequest{Query: qC, Cache: "nonsense"})      // 400
	st, _ := e.Stats(context.Background(), e.admin, "demo", 0)
	s := st["server"].(map[string]any)["since_start"].(ops.Summary)
	if s.Requests != 3 || s.Errors != 2 || s.ServerErrors != 0 || s.ErrorRate == nil || *s.ErrorRate < 0.66 {
		t.Fatalf("%+v", s)
	}
}

// limits.max_concurrent and limits.queue_limit: work beyond the running and
// waiting allowance is refused, and waiting work runs once a slot frees.
func TestServerQueueLimit(t *testing.T) {
	e := newEnv(t, func(c *config.Config) {
		c.Limits.MaxConcurrent = 1
		c.Limits.QueueLimit = 1
		c.Limits.TenantConcurrent = 0
	}, nil, nil)
	release := make(chan struct{})
	entered := make(chan string, 4)
	e.Hooks.BeforeLeaf = func(n *graph.Node) { entered <- n.Str("service"); <-release }
	results := make(chan *Error, 2)
	go func() {
		_, err := e.askWith(e.user, AskRequest{Query: "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"})
		results <- err
	}()
	<-entered // the one running slot is taken
	go func() {
		_, err := e.askWith(e.user, AskRequest{Query: "서울에서 Beta 한 대를 100시간 쓰면 얼마야?"})
		results <- err
	}()
	for e.waiting.Load() == 0 {
		time.Sleep(time.Millisecond) // the second waits in the queue
	}
	if _, err := e.askWith(e.user, AskRequest{Query: "서울에서 Gamma 한 대를 100시간 쓰면 얼마야?"}); err == nil || err.Code != "SERVER_BUSY" || err.Status != 429 {
		t.Fatalf("a full queue accepted more work: %v", err)
	}
	close(release)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Errorf("queued work failed: %v", err)
		}
	}
}

// limits.tenant_concurrent counted by one server.
func TestTenantConcurrencyOnOneServer(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.Limits.TenantConcurrent = 1 }, nil, nil)
	release, entered := make(chan struct{}), make(chan struct{})
	var first atomic.Bool // only the first computation waits (sync.Once would make the others wait too)
	e.Hooks.BeforeLeaf = func(*graph.Node) {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	done := make(chan struct{})
	go func() {
		e.askWith(e.user, AskRequest{Query: "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"})
		close(done)
	}()
	<-entered
	if _, err := e.askWith(e.user, AskRequest{Query: "서울에서 Beta 한 대를 100시간 쓰면 얼마야?"}); err == nil || err.Code != "TENANT_BUSY" {
		t.Errorf("a tenant ran beyond its allowance: %v", err)
	}
	other := &Principal{ID: "o", Role: RoleReader, Tenant: "other", Group: "ops", Namespaces: []string{"demo"}}
	if _, err := e.askWith(other, AskRequest{Query: "서울에서 Beta 한 대를 100시간 쓰면 얼마야?"}); err != nil {
		t.Errorf("another tenant was held back: %v", err)
	}
	close(release)
	<-done
	if _, err := e.askWith(e.user, AskRequest{Query: "서울에서 Gamma 한 대를 100시간 쓰면 얼마야?"}); err != nil {
		t.Errorf("the allowance was not given back: %v", err)
	}
}

// resources.max_namespaces bounds how many scopes one server tracks.
func TestNamespaceLimit(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.Resources.MaxNamespaces = 2 }, nil, nil)
	for _, ns := range []string{"one", "two"} {
		if _, err := e.askWith(e.admin, AskRequest{Query: qC, Namespace: ns}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.askWith(e.admin, AskRequest{Query: qC, Namespace: "three"}); err == nil || err.Code != "NAMESPACE_LIMIT" || err.Status != 429 {
		t.Errorf("a third namespace was tracked: %v", err)
	}
	if _, err := e.askWith(e.admin, AskRequest{Query: qC, Namespace: "one"}); err != nil {
		t.Errorf("a known namespace was refused: %v", err)
	}
}

// Declared synonyms let an equivalent wording meet a stored result; without
// them the same wording is computed anew.
func TestDeclaredSynonymsAllowEquivalentWording(t *testing.T) {
	base := "doc:ops-note-1 에서 Alpha 연결 대기가 길어진 원인을 알려줘"
	other := "doc:ops-note-1 에서 Alpha 접속 대기가 늘어난 원인을 알려줘"
	plain := newEnv(t, nil, nil, nil)
	plain.ask(base)
	if r := plain.ask(other); r.Nodes[0].Action != "compute" {
		t.Fatalf("reused without a declared synonym: %+v", r.Nodes[0])
	}
	e := newEnv(t, func(c *config.Config) {
		c.Semantic.Synonyms = [][]string{{"연결", "접속"}, {"길어진", "늘어난", "증가한"}}
	}, nil, nil)
	e.ask(base)
	r := e.ask(other)
	if n := r.Nodes[0]; n.Action != "reuse" || n.Reason != "semantic" {
		t.Fatalf("a declared equivalent wording was not reused: %+v", n)
	}
	// A wording that differs in an undeclared word still does not meet it.
	if r := e.ask("doc:ops-note-1 에서 Beta 접속 대기가 늘어난 원인을 알려줘"); r.Nodes[0].Action != "compute" {
		t.Fatalf("another subject was reused: %+v", r.Nodes[0])
	}
}
