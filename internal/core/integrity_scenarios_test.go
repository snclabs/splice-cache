package core

// Scenario tests for detected source changes, generation fingerprints and
// staged reuse checks (decision 0015). Like scenarios_test.go they are seeded
// and every answer is checked against an oracle; counts scale with
// SPLICECACHE_SCENARIO_SCALE.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
)

// ------------------------------------------------------- catalog model ---

// catModel is what the catalog file says: prices, a cosmetic comment and an
// optional extra alias. Its YAML is the demo catalog with those applied.
type catModel struct {
	prices  oracle
	comment int
	orion   bool // "orion" is an extra alias of alpha
}

var priceLine = regexp.MustCompile(`\{region: (\w+), service: (\w+), unit_price: (\d+)`)

func (m catModel) yaml() []byte {
	raw := priceLine.ReplaceAllStringFunc(string(source.DemoYAML()), func(s string) string {
		g := priceLine.FindStringSubmatch(s)
		return fmt.Sprintf("{region: %s, service: %s, unit_price: %d", g[1], g[2], m.prices[g[1]+"/"+g[2]])
	})
	if m.orion {
		raw = strings.Replace(raw, "aliases: [alpha, 알파]", "aliases: [alpha, 알파, orion]", 1)
	}
	if m.comment > 0 {
		raw = fmt.Sprintf("# edited %d times\n", m.comment) + raw
	}
	return []byte(raw)
}

func (m catModel) copy() catModel { m.prices = m.prices.copy(); return m }

// envOn builds a service over st with the given catalog, as a process
// (re)started in front of a store that outlived the previous one.
func envOn(t *testing.T, st store.Store, cat *source.Catalog, mutate func(*config.Config), eng engine.Engine) *testEnv {
	t.Helper()
	cfg := config.Defaults(config.ModeDemo)
	cfg.Observability.SlowlogMs = 0
	if mutate != nil {
		mutate(&cfg)
	}
	return &testEnv{Service: New(Options{Config: &cfg, Store: st, Catalog: cat, Secret: []byte("test-secret-0123456789abcdef"),
		Embedder: semantic.Lexical{}, Engine: eng, TierSize: 1 << 20}), t: t,
		admin: &Principal{ID: "admin", Role: RoleAdmin, Tenant: "acme", Group: "ops", Namespaces: []string{"*"}},
		user:  &Principal{ID: "user", Role: RoleReader, Tenant: "acme", Group: "ops", Namespaces: []string{"demo"}},
	}
}

// ------------------------------------------- E: catalog edit sequences ---

// runCatalogSequence mixes questions with every kind of change this version
// detects, and a few it must ignore, and checks each answer against an
// oracle of the prices in force: the namespace's own revision of a row if it
// stored one, the catalog file's otherwise. A repeated question after a
// change that must not affect it may compute nothing.
func runCatalogSequence(t *testing.T, f *failures, rng *rand.Rand, steps int, newStore func() store.Store) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	model := catModel{prices: demoOracle()}
	write := func(raw []byte) {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		// Make every write visible to the size-and-time check.
		bump := time.Now().Add(time.Duration(rng.Int63n(1e9)))
		_ = os.Chtimes(path, bump, bump)
	}
	write(model.yaml())
	st := newStore()
	cat, _ := source.Parse(model.yaml())
	e := envOn(t, st, cat, nil, nil)
	if _, err := e.CheckCatalogFile(ctx, path); err != nil {
		t.Fatal(err)
	}
	l := e.NewLocal("resp")
	stored := oracle{} // rows the namespace stored its own revision of
	effective := func() oracle {
		o := model.prices.copy()
		for k, v := range stored {
			o[k] = v
		}
		return o
	}
	var last *sCase
	changed := true
	counts := map[string]int{}
	defer func() {
		keys := make([]string, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&b, " %s=%d", k, counts[k])
		}
		t.Logf("catalog sequence:%s", b.String())
	}()
	check := func(i int, q string, c *sCase, r *Response, err *Error) {
		if err != nil {
			f.add("step %d %q: %v", i, q, err)
			return
		}
		if e := c.check(r, effective()); e != nil {
			f.add("step %d %q: %v", i, q, e)
		}
	}
	for i := 0; i < steps; i++ {
		f.cases++
		op := rng.Intn(100)
		switch {
		case op < 50: // ask
			var c sCase
			repeat := last != nil && rng.Intn(10) < 4
			if repeat {
				c = *last
			} else {
				c = validCase(rng)
			}
			r, err := e.askWith(e.user, AskRequest{Query: c.q})
			check(i, c.q, &c, r, err)
			if err == nil && repeat && !changed {
				counts["repeats_checked"]++
				if r.Work.LeafExecutions != 0 {
					f.add("step %d %q: repeated after a change that does not affect it, yet %d results were computed", i, c.q, r.Work.LeafExecutions)
				}
			}
			if err == nil {
				if raw, ok := l.AppendAnswer(nil, e.user, []byte(c.q)); ok {
					var fr Response
					counts["fast_path_checked"]++
					if json.Unmarshal(raw, &fr) != nil {
						f.add("step %d: fast path returned invalid JSON", i)
					} else if e := c.check(&fr, effective()); e != nil {
						f.add("step %d fast path %q: %v", i, c.q, e)
					}
				}
			}
			last, changed = &c, false
		case op < 62: // the catalog file changes a price
			row := pick(rng, sRegions) + "/" + pick(rng, sServices)
			unit := 1 + rng.Int63n(1000)
			if unit == model.prices[row] {
				unit++
			}
			model = model.copy()
			model.prices[row] = unit
			write(model.yaml())
			ch, err := e.CheckCatalogFile(ctx, path)
			if err != nil || ch == nil || len(ch.Rows) != 1 || ch.Rows[0] != "price/"+row || ch.Vocabulary {
				f.add("step %d: price edit of %s reported %+v %v", i, row, ch, err)
			}
			counts["catalog_price_edits"]++
			if _, own := stored[row]; own {
				counts["edits_under_own_revision"]++ // the namespace's revision stays in force
			} else {
				changed = true
			}
		case op < 67: // a cosmetic edit: nothing a computation reads
			model.comment++
			write(model.yaml())
			ch, err := e.CheckCatalogFile(ctx, path)
			if err != nil || ch == nil || len(ch.Rows) != 0 || ch.Vocabulary || ch.Removed != 0 {
				f.add("step %d: cosmetic edit reported %+v %v", i, ch, err)
			}
			counts["cosmetic_edits"]++
		case op < 71: // names change: plans are dropped, results stay reusable
			model.orion = !model.orion
			write(model.yaml())
			ch, err := e.CheckCatalogFile(ctx, path)
			if err != nil || ch == nil || !ch.Vocabulary || len(ch.Rows) != 0 {
				f.add("step %d: alias change reported %+v %v", i, ch, err)
			}
			counts["vocabulary_edits"]++
			if model.orion {
				hours := 1 + rng.Int63n(300)
				q := fmt.Sprintf("서울에서 Orion 한 대를 %d시간 쓰면 얼마야?", hours)
				c := sCase{q: q, intent: "leaf", items: []sItem{{svc: "alpha", region: "seoul", count: 1, minutes: hours * 60}}}
				r, err := e.askWith(e.user, AskRequest{Query: q})
				check(i, q, &c, r, err)
				counts["new_alias_answers"]++
			}
		case op < 74: // a broken file, then the good one again
			write([]byte("prices: [ {region: nowhere"))
			if _, err := e.CheckCatalogFile(ctx, path); err == nil {
				f.add("step %d: a broken catalog was accepted", i)
			}
			if _, bad := e.Degraded()["catalog"]; !bad {
				f.add("step %d: broken catalog not reported", i)
			}
			if last != nil {
				r, err := e.askWith(e.user, AskRequest{Query: last.q})
				check(i, last.q, last, r, err)
			}
			write(model.yaml())
			if ch, err := e.CheckCatalogFile(ctx, path); err != nil || ch != nil {
				f.add("step %d: restoring the file in force reported %+v %v", i, ch, err)
			}
			if _, bad := e.Degraded()["catalog"]; bad {
				f.add("step %d: still degraded after restoring the file", i)
			}
			counts["broken_files"]++
		case op < 82: // the namespace stores its own revision
			row := pick(rng, sRegions) + "/" + pick(rng, sServices)
			unit := 1 + rng.Int63n(1000)
			if unit == effective()[row] {
				unit++
			}
			raw, _ := json.Marshal(map[string]any{"unit_price": unit, "currency": "KRW", "billing_minutes": 1})
			out, err := e.SetSource(ctx, e.admin, "demo", "price/"+row, raw)
			if err != nil || out["unchanged"] != false {
				f.add("step %d: set %s: %v %v", i, row, out, err)
			}
			stored[row] = unit
			changed = true
			counts["source_changes"]++
		case op < 88: // the same content again, written differently
			row := pick(rng, sRegions) + "/" + pick(rng, sServices)
			raw := fmt.Sprintf(`{ "billing_minutes": 1,  "currency": "KRW", "unit_price": %d }`, effective()[row])
			out, err := e.SetSource(ctx, e.admin, "demo", "price/"+row, []byte(raw))
			if err != nil || out["unchanged"] != true || out["removed_entries"] != 0 {
				f.add("step %d: unchanged write of %s reported %v %v", i, row, out, err)
			}
			counts["unchanged_writes"]++
		case op < 93: // the process restarts in front of the same store
			cat, err := source.Parse(model.yaml())
			if err != nil {
				t.Fatal(err)
			}
			e = envOn(t, st, cat, nil, nil)
			if _, err := e.CheckCatalogFile(ctx, path); err != nil {
				f.add("step %d: restarted process cannot read the file: %v", i, err)
			}
			l = e.NewLocal("resp")
			counts["restarts"]++
		default: // a restart that missed edits: the process starts with an older catalog
			old := model.copy()
			row := pick(rng, sRegions) + "/" + pick(rng, sServices)
			old.prices[row] = model.prices[row] + 1 + rng.Int63n(1000)
			c := sCase{q: fmt.Sprintf("%s에서 %s 한 대를 100시간 쓰면 얼마야?", koRegion(rng, strings.Split(row, "/")[0]), sLabel[strings.Split(row, "/")[1]]),
				intent: "leaf", items: []sItem{{svc: strings.Split(row, "/")[1], region: strings.Split(row, "/")[0], count: 1, minutes: 6000}}}
			// The current process stores the answer for the file's content
			// first, so the restarted one has a result of other content to find.
			if r, err := e.askWith(e.user, AskRequest{Query: c.q}); err != nil {
				f.add("step %d %q: %v", i, c.q, err)
			} else if e := c.check(r, effective()); e != nil {
				f.add("step %d %q: %v", i, c.q, e)
			}
			cat, _ := source.Parse(old.yaml())
			e = envOn(t, st, cat, nil, nil)
			l = e.NewLocal("resp")
			// Until it reads the file it answers from the catalog it has:
			// whatever it reuses must still match that catalog.
			o := old.prices.copy()
			for k, v := range stored {
				o[k] = v
			}
			if r, err := e.askWith(e.user, AskRequest{Query: c.q}); err != nil {
				f.add("step %d %q: %v", i, c.q, err)
			} else if e := c.check(r, o); e != nil {
				f.add("step %d stale-catalog process %q: %v", i, c.q, e)
			}
			if _, err := e.CheckCatalogFile(ctx, path); err != nil {
				f.add("step %d: %v", i, err)
			}
			changed = true
			counts["restarts_with_old_catalog"]++
		}
	}
}

// E1: in-process store.
func TestScenarioCatalogEditSequences(t *testing.T) {
	for _, seed := range []int64{1501, 1502, 1503} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			f := &failures{t: t, name: "E catalog edits"}
			runCatalogSequence(t, f, rand.New(rand.NewSource(seed)), scenarioCount(1500), func() store.Store { return store.NewMemory() })
			f.done()
		})
	}
}

// E2: a real store server, which outlives every restart.
func TestScenarioCatalogEditSequencesRemote(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	f := &failures{t: t, name: "E catalog edits, remote store"}
	runCatalogSequence(t, f, rand.New(rand.NewSource(1601)), scenarioCount(400), func() store.Store {
		s := p.store()
		t.Cleanup(func() { s.Close() })
		return s
	})
	f.done()
}

// --------------------------------- F: reloads while requests are running ---

// Requests run on several goroutines, through the full path and the
// per-thread fast path, while the catalog file flips between two versions.
// A request that neither started nor ended during a reload must match the
// catalog in force for its whole duration.
func TestScenarioReloadsDuringRequests(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	a := catModel{prices: demoOracle()}
	b := a.copy()
	for k, v := range b.prices {
		b.prices[k] = v*3 + 7
	}
	b.orion = true
	versions := []catModel{a, b}
	if err := os.WriteFile(path, a.yaml(), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, nil, nil, nil)
	if _, err := e.CheckCatalogFile(ctx, path); err != nil {
		t.Fatal(err)
	}
	var gen atomic.Int64
	var reloading atomic.Bool
	var done atomic.Bool
	var checked, skipped, fast atomic.Int64
	var mu sync.Mutex
	f := &failures{t: t, name: "F reloads during requests"}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(1700 + w)))
			l := e.NewLocal("resp")
			for !done.Load() {
				c := validCase(rng)
				g1, busy1 := gen.Load(), reloading.Load()
				r, err := e.Ask(ctx, e.user, &AskRequest{Query: c.q, Namespace: "demo"}, "test", nil)
				var fr *Response
				if raw, ok := l.AppendAnswer(nil, e.user, []byte(c.q)); ok {
					fr = &Response{}
					if json.Unmarshal(raw, fr) != nil {
						fr = nil
					}
				}
				g2, busy2 := gen.Load(), reloading.Load()
				if g1 != g2 || busy1 || busy2 {
					skipped.Add(1)
					continue
				}
				o := versions[g1%2].prices
				mu.Lock()
				f.cases++
				if err != nil {
					f.add("%q: %v", c.q, err)
				} else if e := c.check(r, o); e != nil {
					f.add("generation %d %q: %v", g1, c.q, e)
				}
				if fr != nil {
					fast.Add(1)
					if e := c.check(fr, o); e != nil {
						f.add("generation %d fast path %q: %v", g1, c.q, e)
					}
				}
				mu.Unlock()
				checked.Add(1)
			}
		}(w)
	}
	for k := 1; k <= scenarioCount(60); k++ {
		time.Sleep(2 * time.Millisecond)
		reloading.Store(true)
		if err := os.WriteFile(path, versions[k%2].yaml(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.CheckCatalogFile(ctx, path); err != nil {
			t.Error(err)
		}
		gen.Add(1)
		reloading.Store(false)
	}
	time.Sleep(5 * time.Millisecond)
	done.Store(true)
	wg.Wait()
	t.Logf("reloads %d, answers checked %d (fast path %d), skipped because a reload overlapped %d", gen.Load(), checked.Load(), fast.Load(), skipped.Load())
	if checked.Load() < 100 {
		t.Fatalf("too few answers checked (%d) to mean anything", checked.Load())
	}
	f.done()
}

// --------------------------- G: evidence found by similarity, many cases ---

var (
	gDocs     = []string{"ops-note-1", "ops-note-2"}
	gSubjects = map[string][]string{
		"ops-note-1": {"Alpha 연결 대기가 길어진", "Alpha 연결 대기 시간이 길어진", "주문 서비스 응답이 느려진", "Alpha 연결 풀"},
		"ops-note-2": {"Beta 소비자 그룹 재조정", "검색 색인 작업이 지연된", "검색 색인이 지연된", "Beta 메시지 처리가 멈춘"},
	}
	gAspects = []string{"원인", "이유", "영향", "결과", "조치", "대책"}
	gEndings = []string{"을 알려줘", "을 알려주세요", " 알려줘", "은?", "에 대해 알려줘", "을 설명해줘", "을 보여줘"}
	gPrefix  = []string{"", "", "지난주 ", "이번 달 "}
)

func evidenceQuestion(rng *rand.Rand) (doc, q string) {
	doc = pick(rng, gDocs)
	aspect := pick(rng, gAspects)
	ending := pick(rng, gEndings)
	// 원인을, 영향은 / 이유를, 결과는: the particle follows the last syllable.
	if open := aspect == "이유" || aspect == "결과" || aspect == "조치"; open {
		if strings.HasPrefix(ending, "을") {
			ending = "를" + strings.TrimPrefix(ending, "을")
		} else if strings.HasPrefix(ending, "은") {
			ending = "는" + strings.TrimPrefix(ending, "은")
		}
	}
	return doc, fmt.Sprintf("doc:%s 에서 %s%s %s%s", doc, pick(rng, gPrefix), pick(rng, gSubjects[doc]), aspect, ending)
}

// Every quote of every evidence answer is in the document text in force when
// it was asked, and carries that revision, whether it was computed, reused
// exactly or reused by similarity, while the documents are edited.
func TestScenarioEvidenceReuseStaysTrueToTheDocuments(t *testing.T) {
	ctx := context.Background()
	rng := rand.New(rand.NewSource(1801))
	e := newEnv(t, func(c *config.Config) { c.Semantic.MinSimilarity = 0.5 }, nil, nil)
	plain := newEnv(t, func(c *config.Config) { c.Semantic.Enabled = false }, nil, nil)
	cat := source.Demo()
	texts := map[string]string{}
	for _, d := range gDocs {
		texts[d] = cat.Rows["doc/"+d].Doc().Text
	}
	revs := map[string]int64{"ops-note-1": 1, "ops-note-2": 1}
	variants := map[string][]string{
		"ops-note-1": {texts["ops-note-1"],
			strings.Replace(texts["ops-note-1"], "최대 연결 수가 50으로", "최대 연결 수가 30으로", 1),
			strings.Replace(texts["ops-note-1"], "조치로 최대 연결 수를 200으로 올리고", "조치로 연결 풀을 둘로 나누고", 1)},
		"ops-note-2": {texts["ops-note-2"],
			strings.Replace(texts["ops-note-2"], "10초로", "5초로", 1),
			strings.Replace(texts["ops-note-2"], "최대 40분", "최대 2시간", 1)},
	}
	f := &failures{t: t, name: "G evidence"}
	var semanticReuse, exactReuse, computed, differ, edits, quoted int
	reasons := map[string]int{}
	for i := 0; i < scenarioCount(1200); i++ {
		if rng.Intn(100) < 6 { // a document is edited
			d := pick(rng, gDocs)
			next := pick(rng, variants[d])
			raw, _ := json.Marshal(map[string]any{"title": cat.Rows["doc/"+d].Doc().Title, "text": next})
			for _, env := range []*testEnv{e, plain} {
				out, err := env.SetSource(ctx, env.admin, "demo", "doc/"+d, raw)
				if err != nil {
					t.Fatal(err)
				}
				if env == e && out["unchanged"] != true {
					revs[d] = out["revision"].(int64)
				}
			}
			texts[d] = next
			edits++
			continue
		}
		doc, q := evidenceQuestion(rng)
		f.cases++
		r, err := e.askWith(e.user, AskRequest{Query: q})
		pr, perr := plain.askWith(plain.user, AskRequest{Query: q})
		if (err == nil) != (perr == nil) {
			f.add("%q: with similarity %v, without %v", q, err, perr)
			continue
		}
		if err != nil {
			continue // both ask for clarification or refuse alike
		}
		n := r.Nodes[0]
		switch {
		case n.Reason == "semantic":
			semanticReuse++
			if len(n.Checks) != 4 {
				f.add("%q: reused by similarity with checks %v", q, n.Checks)
			}
		case n.Action == "reuse":
			exactReuse++
		default:
			computed++
		}
		for _, rj := range n.Rejected {
			reasons[rj.Reason]++
		}
		quotes := 0
		docs, _ := normalized(r.Data)["documents"].([]any)
		if len(docs) != 1 {
			f.add("%q: %d documents in the answer", q, len(docs))
		}
		for _, raw := range docs {
			d := raw.(map[string]any)
			qs, _ := d["quotes"].([]any)
			// The revision is taken from the quotes; an answer without one has none.
			if rev, _ := asNum(d["rev"]); len(qs) > 0 && rev != revs[doc] {
				f.add("%q (%s): evidence of revision %d, document is at %d", q, n.Action+"/"+n.Reason, rev, revs[doc])
			}
			for _, rq := range qs {
				text, _ := rq.(map[string]any)["text"].(string)
				quotes++
				if !strings.Contains(texts[doc], text) {
					f.add("%q (%s): quote %q is not in the document in force", q, n.Action+"/"+n.Reason, text)
				}
			}
		}
		quoted += quotes
		a, _ := json.Marshal(r.Data)
		b, _ := json.Marshal(pr.Data)
		if string(a) != string(b) {
			differ++
		}
	}
	t.Logf("evidence: %d questions, %d document edits, %d quotes checked; computed %d, exact %d, by similarity %d; answers differing from the run without similarity: %d; rejections %v",
		f.cases, edits, quoted, computed, exactReuse, semanticReuse, differ, reasons)
	if semanticReuse == 0 {
		t.Fatal("no reuse by similarity happened: the scenario does not exercise the stages")
	}
	f.done()
}

// -------------------------------- H: fingerprints and digests, many cases ---

type namedEngine struct {
	*scriptedEngine
	name, model string
}

func (n namedEngine) Name() string  { return n.name }
func (n namedEngine) Model() string { return n.model }

// For every pair of generation settings: two processes agree on the
// fingerprint, and one reuses the other's model answers, exactly when their
// settings are equal.
func TestScenarioFingerprintPairs(t *testing.T) {
	type setting struct {
		maxTokens   int
		label       string
		kind, model string
	}
	var settings []setting
	for _, mt := range []int{256, 512, 1024} {
		for _, label := range []string{"p1", "p2"} {
			for _, em := range [][2]string{{"vllm", "m-a"}, {"vllm", "m-b"}, {"openai", "m-a"}} {
				settings = append(settings, setting{mt, label, em[0], em[1]})
			}
		}
	}
	env := func(st store.Store, s setting) *testEnv {
		eng := namedEngine{newScripted(func(r engine.Request) string { return "answer to: " + r.Question }), s.kind, s.model}
		return envOn(t, st, source.Demo(), func(c *config.Config) {
			c.Inference.Engine, c.Inference.MaxTokens, c.Inference.PromptRevision = "vllm", s.maxTokens, s.label
		}, eng)
	}
	pairs := 0
	for _, a := range settings {
		for _, b := range settings {
			st := store.NewMemory()
			ea, eb := env(st, a), env(st, b)
			fa, fb := ea.promptIdentity(ea.Config()), eb.promptIdentity(eb.Config())
			if (fa == fb) != (a == b) {
				t.Errorf("%+v vs %+v: fingerprints %s %s", a, b, fa, fb)
			}
			if !strings.HasPrefix(fb, b.label+"+") {
				t.Errorf("fingerprint %s does not carry the label %s", fb, b.label)
			}
			q := "What is a lease?"
			if r := ea.ask(q); r.Work.LLMCalls != 1 {
				t.Fatalf("setup: %+v", r.Work)
			}
			r := eb.ask(q)
			if reused := r.Work.LLMCalls == 0; reused != (a == b) {
				t.Errorf("%+v then %+v: reused=%v", a, b, reused)
			}
			pairs++
		}
	}
	t.Logf("%d setting pairs checked", pairs)
}

// Content digests ignore how a payload is written and see any change to what
// it says.
func TestScenarioSourceDigests(t *testing.T) {
	rng := rand.New(rand.NewSource(1901))
	spell := func(fields map[string]any) []byte {
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		var b strings.Builder
		b.WriteString(pick(rng, []string{"{", "{ ", "{\n  "}))
		for i, k := range keys {
			if i > 0 {
				b.WriteString(pick(rng, []string{",", ", ", ",\n  "}))
			}
			v, _ := json.Marshal(fields[k])
			fmt.Fprintf(&b, "%q%s%s", k, pick(rng, []string{":", ": ", " : "}), v)
		}
		b.WriteString(pick(rng, []string{"}", " }", "\n}"}))
		return []byte(b.String())
	}
	cases := 0
	for i := 0; i < scenarioCount(2000); i++ {
		price := map[string]any{"unit_price": rng.Int63n(100000), "currency": pick(rng, []string{"KRW", "USD", "JPY"}), "billing_minutes": 1 + rng.Int63n(120)}
		a, err := source.NewRow("price/r/s", 1, spell(price))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := source.NewRow("price/r/s", 1+rng.Int63n(9), spell(price))
		if a.Digest() != b.Digest() {
			t.Fatalf("same price written two ways: %s vs %s", a.Data, b.Data)
		}
		changed := map[string]any{}
		for k, v := range price {
			changed[k] = v
		}
		switch rng.Intn(3) {
		case 0:
			changed["unit_price"] = price["unit_price"].(int64) + 1 + rng.Int63n(50)
		case 1:
			changed["currency"] = map[string]string{"KRW": "USD", "USD": "JPY", "JPY": "KRW"}[price["currency"].(string)]
		default:
			changed["billing_minutes"] = price["billing_minutes"].(int64) + 1
		}
		c, _ := source.NewRow("price/r/s", 1, spell(changed))
		if c.Digest() == a.Digest() {
			t.Fatalf("a changed price kept its digest: %s vs %s", a.Data, c.Data)
		}
		doc := map[string]any{"title": fmt.Sprintf("노트 %d", rng.Intn(50)), "text": fmt.Sprintf("원인은 %d번 설정이다.\n영향은 %d분이었다.", rng.Intn(1000), rng.Intn(1000))}
		d1, _ := source.NewRow("doc/x", 1, spell(doc))
		d2, _ := source.NewRow("doc/x", 2, spell(doc))
		doc["text"] = doc["text"].(string) + " "
		d3, _ := source.NewRow("doc/x", 1, spell(doc))
		if d1.Digest() != d2.Digest() || d1.Digest() == d3.Digest() {
			t.Fatalf("document digests: same %v, one character more equal %v", d1.Digest() == d2.Digest(), d1.Digest() == d3.Digest())
		}
		cases += 5
	}
	t.Logf("%d payloads checked", cases)
}
