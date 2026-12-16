package core

// Large-scale scenario tests. Questions are generated from structured cases,
// written out in many phrasings, and every answer is checked against an
// oracle that prices the structured case directly, without the planner. The
// generators are seeded, so a failure reproduces with the same seed.
//
// Counts can be scaled with SPLICECACHE_SCENARIO_SCALE (default 1).

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/store"
)

func scenarioCount(base int) int {
	if s, err := strconv.Atoi(os.Getenv("SPLICECACHE_SCENARIO_SCALE")); err == nil && s > 0 {
		return base * s
	}
	return base
}

// ---------------------------------------------------------------- oracle ---

type sItem struct {
	svc, region    string
	count, minutes int64
}

type oracle map[string]int64 // "region/service" -> unit price per hour

func demoOracle() oracle {
	return oracle{"seoul/alpha": 100, "seoul/beta": 200, "seoul/gamma": 300, "tokyo/alpha": 130, "tokyo/beta": 240, "tokyo/gamma": 350}
}

func (o oracle) copy() oracle {
	c := oracle{}
	for k, v := range o {
		c[k] = v
	}
	return c
}

func (o oracle) cost(it sItem) int64 {
	return (o[it.region+"/"+it.svc]*it.count*it.minutes + 30) / 60
}

var (
	sServices = []string{"alpha", "beta", "gamma"}
	sRegions  = []string{"seoul", "tokyo"}
	sLabel    = map[string]string{"alpha": "Alpha", "beta": "Beta", "gamma": "Gamma"}
	sSvcText  = map[string][]string{
		"alpha": {"Alpha", "alpha", "ALPHA", "알파"},
		"beta":  {"Beta", "beta", "BETA", "베타"},
		"gamma": {"Gamma", "gamma", "GAMMA", "감마"},
	}
	sRegionKo = map[string][]string{"seoul": {"서울", "서울 리전"}, "tokyo": {"도쿄", "동경", "도쿄 리전"}}
	sRegionEn = map[string]string{"seoul": "Seoul", "tokyo": "Tokyo"}
)

func pick[T any](rng *rand.Rand, list []T) T { return list[rng.Intn(len(list))] }

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// distinctServices picks n different services in random order.
func distinctServices(rng *rand.Rand, n int) []string {
	p := rng.Perm(len(sServices))
	out := make([]string, n)
	for i := range out {
		out[i] = sServices[p[i]]
	}
	return out
}

func koDuration(rng *rand.Rand) (string, int64) {
	switch rng.Intn(8) {
	case 0, 1:
		h := 1 + rng.Int63n(500)
		return fmt.Sprintf("%d시간", h), h * 60
	case 2:
		h := 1000 + rng.Int63n(4000)
		return commas(h) + "시간", h * 60
	case 3:
		m := 1 + rng.Int63n(20000)
		if m >= 1000 && rng.Intn(2) == 0 {
			return commas(m) + "분", m
		}
		return fmt.Sprintf("%d분", m), m
	case 4:
		d := 1 + rng.Int63n(30)
		return fmt.Sprintf("%d일", d), d * 1440
	case 5:
		if rng.Intn(2) == 0 {
			return "하루", 1440
		}
		return "이틀", 2880
	case 6:
		w := 1 + rng.Int63n(4)
		return fmt.Sprintf("%d주", w), w * 10080
	default:
		h := rng.Int63n(99)
		return fmt.Sprintf("%d.5시간", h), h*60 + 30
	}
}

func enDuration(rng *rand.Rand) (string, int64) {
	switch rng.Intn(4) {
	case 0:
		h := 2 + rng.Int63n(300)
		return fmt.Sprintf("%d hours", h), h * 60
	case 1:
		return "1 hour", 60
	case 2:
		m := 1 + rng.Int63n(5000)
		return fmt.Sprintf("%d minutes", m), m
	default:
		d := 1 + rng.Int63n(20)
		return fmt.Sprintf("%d days", d), d * 1440
	}
}

func koCount(rng *rand.Rand, c int64, suffix string) string {
	words := []string{"", "한", "두", "세", "네"}
	switch {
	case c <= 4 && rng.Intn(2) == 0:
		return words[c] + " 대" + suffix
	case rng.Intn(4) == 0:
		return fmt.Sprintf("%d 대%s", c, suffix)
	}
	return fmt.Sprintf("%d대%s", c, suffix)
}

func enCount(rng *rand.Rand, c int64) string {
	words := []string{"", "one", "two", "three", "four"}
	if c <= 4 && rng.Intn(2) == 0 {
		return words[c]
	}
	return strconv.FormatInt(c, 10)
}

func koRegion(rng *rand.Rand, region string) string { return pick(rng, sRegionKo[region]) }

// --------------------------------------------------------------- cases ----

type sCase struct {
	q          string
	intent     string // leaf, sum, each_and_total, compare, rank, subtract, discount
	items      []sItem
	asc        bool
	threshold  int64
	rate       int64
	clarify    string // expected clarification code or error code, for invalid cases
	assumedOne bool
}

func joinKo(names []string) string {
	if len(names) == 2 {
		return names[0] + "와 " + names[1]
	}
	if rand.Intn(2) == 0 {
		return strings.Join(names, ", ")
	}
	return strings.Join(names, "와 ")
}

// validCase writes one answerable question.
func validCase(rng *rand.Rand) sCase {
	switch rng.Intn(11) {
	case 0, 1: // one item
		it := sItem{svc: pick(rng, sServices), region: pick(rng, sRegions), count: 1 + rng.Int63n(9)}
		dur, m := koDuration(rng)
		it.minutes = m
		svc, reg, cnt := pick(rng, sSvcText[it.svc]), koRegion(rng, it.region), koCount(rng, it.count, "")
		var q string
		switch rng.Intn(3) {
		case 0:
			q = fmt.Sprintf("%s에서 %s %s를 %s 쓰면 얼마야?", reg, svc, cnt, dur)
		case 1:
			q = fmt.Sprintf("%s 기준 %s %s를 %s 동안 쓰면 비용이 얼마야?", reg, svc, cnt, dur)
		default:
			q = fmt.Sprintf("%s %s를 %s에서 %s 쓰면 얼마야?", svc, cnt, reg, dur)
		}
		return sCase{q: q, intent: "leaf", items: []sItem{it}}
	case 2: // one item, English
		it := sItem{svc: pick(rng, sServices), region: pick(rng, sRegions), count: 1 + rng.Int63n(9)}
		dur, m := enDuration(rng)
		it.minutes = m
		q := fmt.Sprintf("How much is %s %s in %s for %s?", enCount(rng, it.count), sLabel[it.svc], sRegionEn[it.region], dur)
		return sCase{q: q, intent: "leaf", items: []sItem{it}}
	case 3, 4: // several items, each with its own count and duration
		n := 2 + rng.Intn(2)
		region := pick(rng, sRegions)
		var parts []string
		var items []sItem
		for _, svc := range distinctServices(rng, n) {
			it := sItem{svc: svc, region: region, count: 1 + rng.Int63n(9)}
			dur, m := koDuration(rng)
			it.minutes = m
			items = append(items, it)
			parts = append(parts, fmt.Sprintf("%s %s는 %s", pick(rng, sSvcText[svc]), koCount(rng, it.count, ""), dur))
		}
		head := koRegion(rng, region) + "에서 " + strings.Join(parts, ", ")
		switch rng.Intn(4) {
		case 0:
			return sCase{q: head + " 쓴 " + pick(rng, []string{"합계는?", "총액은?", "총 비용은?"}), intent: "sum", items: items}
		case 1:
			return sCase{q: head + " 쓰면 각각 얼마고 합계는?", intent: "each_and_total", items: items}
		case 2:
			if n == 2 {
				return sCase{q: head + " 쓰면 어느 쪽이 얼마나 비싸?", intent: "compare", items: items}
			}
			fallthrough
		default:
			asc := rng.Intn(2) == 0
			tail := " 쓰면 비싼 순으로 순위 알려줘"
			if asc {
				tail = " 쓰면 싼 순으로 순위 알려줘"
			}
			return sCase{q: head + tail, intent: "rank", items: items, asc: asc}
		}
	case 5, 6, 7: // several items sharing count and duration
		n := 2 + rng.Intn(2)
		region := pick(rng, sRegions)
		count := 1 + rng.Int63n(9)
		dur, m := koDuration(rng)
		var names []string
		var items []sItem
		for _, svc := range distinctServices(rng, n) {
			items = append(items, sItem{svc: svc, region: region, count: count, minutes: m})
			names = append(names, pick(rng, sSvcText[svc]))
		}
		c := sCase{items: items}
		countText := koCount(rng, count, "씩") + " "
		if count == 1 && rng.Intn(4) == 0 {
			countText, c.assumedOne = "", true // the count is left out: one is assumed and reported
		}
		head := fmt.Sprintf("%s에서 %s를 %s%s%s 쓰면 ", koRegion(rng, region), joinKo(names), countText, pick(rng, []string{"각각 ", ""}), dur)
		if c.assumedOne {
			head = fmt.Sprintf("%s에서 %s를 각각 %s 쓰면 ", koRegion(rng, region), joinKo(names), dur)
		}
		switch rng.Intn(6) {
		case 0:
			c.q, c.intent = head+"합계는?", "sum"
		case 1:
			c.q, c.intent = head+"각각 얼마고 합계는?", "each_and_total"
		case 2:
			if n == 2 {
				c.q, c.intent = head+"어느 쪽이 얼마나 비싸?", "compare"
				break
			}
			fallthrough
		case 3:
			c.asc = rng.Intn(2) == 0
			c.intent = "rank"
			if c.asc {
				c.q = head + pick(rng, []string{"싼 순으로 순위 알려줘", "저렴한 순으로 순위 알려줘"})
			} else {
				c.q = head + "비싼 순으로 순위 알려줘"
			}
		default:
			sum := int64(0)
			for _, it := range items {
				sum += demoOracle().cost(it)
			}
			c.threshold = 1 + rng.Int63n(2*sum+2)
			c.rate = 1 + rng.Int63n(99)
			c.q, c.intent = fmt.Sprintf("%s합계는? 합계 %s원 이상이면 %d%% 할인 적용해줘", head, commas(c.threshold), c.rate), "discount"
		}
		return c
	case 8: // each item in its own region
		svcs := distinctServices(rng, 2)
		r1, r2 := pick(rng, sRegions), pick(rng, sRegions)
		count := 1 + rng.Int63n(9)
		dur, m := koDuration(rng)
		items := []sItem{{svcs[0], r1, count, m}, {svcs[1], r2, count, m}}
		q := fmt.Sprintf("%s는 %s, %s는 %s에서 %s %s 쓰면 합계는?", pick(rng, sSvcText[svcs[0]]), koRegion(rng, r1),
			pick(rng, sSvcText[svcs[1]]), koRegion(rng, r2), koCount(rng, count, "씩"), dur)
		return sCase{q: q, intent: "sum", items: items}
	case 9: // subtraction keeps its direction
		svcs := distinctServices(rng, 2)
		region := pick(rng, sRegions)
		count := 1 + rng.Int63n(9)
		dur, m := koDuration(rng)
		items := []sItem{{svcs[0], region, count, m}, {svcs[1], region, count, m}}
		q := fmt.Sprintf("%s에서 %s에서 %s를 빼면 얼마야? 각각 %s %s", koRegion(rng, region), pick(rng, sSvcText[svcs[0]]),
			pick(rng, sSvcText[svcs[1]]), koCount(rng, count, ""), dur)
		return sCase{q: q, intent: "subtract", items: items}
	default: // English, two items
		svcs := distinctServices(rng, 2)
		region := pick(rng, sRegions)
		dur, m := enDuration(rng)
		items := []sItem{{svcs[0], region, 1 + rng.Int63n(9), m}, {svcs[1], region, 1 + rng.Int63n(9), m}}
		if rng.Intn(2) == 0 {
			q := fmt.Sprintf("In %s, which is more expensive: %s %s or %s %s for %s?", sRegionEn[region],
				enCount(rng, items[0].count), sLabel[svcs[0]], enCount(rng, items[1].count), sLabel[svcs[1]], dur)
			return sCase{q: q, intent: "compare", items: items}
		}
		q := fmt.Sprintf("In %s, what is the total for %s %s and %s %s for %s each?", sRegionEn[region],
			enCount(rng, items[0].count), sLabel[svcs[0]], enCount(rng, items[1].count), sLabel[svcs[1]], dur)
		return sCase{q: q, intent: "sum", items: items}
	}
}

// invalidCase writes a question that must be answered with one clarifying
// question (or an explicit refusal), and must store nothing.
func invalidCase(rng *rand.Rand) sCase {
	svc := pick(rng, sSvcText[pick(rng, sServices)])
	svcs := distinctServices(rng, 3)
	reg := koRegion(rng, pick(rng, sRegions))
	dur, _ := koDuration(rng)
	cnt := koCount(rng, 1+rng.Int63n(9), "")
	switch rng.Intn(10) {
	case 0:
		return sCase{q: fmt.Sprintf("%s %s를 %s 쓰면 얼마야?", svc, cnt, dur), clarify: "MISSING_REGION"}
	case 1:
		return sCase{q: fmt.Sprintf("부산에서 %s %s를 %s 쓰면 얼마야?", svc, cnt, dur), clarify: "MISSING_REGION"}
	case 2:
		return sCase{q: fmt.Sprintf("%s에서 %s %s 쓰면 얼마야?", reg, svc, cnt), clarify: "MISSING_DURATION"}
	case 3:
		return sCase{q: fmt.Sprintf("%s에서 %s와 %s를 합쳐서 %s 쓰면 합계는?", reg, pick(rng, sSvcText[svcs[0]]), pick(rng, sSvcText[svcs[1]]), dur), clarify: "SHARED_QUANTITY"}
	case 4:
		return sCase{q: fmt.Sprintf("%s에서 %s와 %s를 총 %s 쓰면 얼마야?", reg, pick(rng, sSvcText[svcs[0]]), pick(rng, sSvcText[svcs[1]]), dur), clarify: "SHARED_QUANTITY"}
	case 5:
		unit := pick(rng, []string{"달", "개월", "년"})
		return sCase{q: fmt.Sprintf("%s에서 %s %s를 %d%s 쓰면 얼마야?", reg, svc, cnt, 1+rng.Intn(12), unit), clarify: "UNFIXED_DURATION"}
	case 6:
		return sCase{q: fmt.Sprintf("%s에서 %s와 %s와 %s를 %s, %s씩 %s", reg, pick(rng, sSvcText[svcs[0]]), pick(rng, sSvcText[svcs[1]]),
			pick(rng, sSvcText[svcs[2]]), koCount(rng, 1+rng.Int63n(4), ""), koCount(rng, 1+rng.Int63n(4), ""), dur), clarify: "QUANTITY_COUNT_MISMATCH"}
	case 7:
		return sCase{q: pick(rng, []string{"방금 것에서 %s만 빼고", "아까 거에서 %s만 두 대로", "같은 조건으로 %s도 추가해줘"}), clarify: "NO_PRIOR_CONTEXT"}
	case 8:
		return sCase{q: fmt.Sprintf("%s에서 %s %s를 %s 쓰면 합계에 할인 적용해줘", reg, svc, cnt, dur), clarify: "INCOMPLETE_DISCOUNT"}
	default:
		return sCase{q: pick(rng, []string{"오늘 날씨 어때?", "점심 메뉴 추천해줘", "What is the capital of France?", "이 문장은 아무 조건도 없습니다", "1234 더하기 5678은?"}) + strings.Repeat(" ", rng.Intn(3)), clarify: "UNSUPPORTED_QUERY"}
	}
}

// ---------------------------------------------------------------- checks ---

func asNum(v any) (int64, bool) {
	f, ok := v.(float64)
	return int64(f), ok
}

// normalized returns the response data as decoded JSON, so in-process and
// wire responses are checked the same way.
func normalized(data map[string]any) map[string]any {
	raw, _ := json.Marshal(data)
	var d map[string]any
	json.Unmarshal(raw, &d)
	return d
}

func (c *sCase) check(r *Response, o oracle) error {
	d := normalized(r.Data)
	amts := make([]int64, len(c.items))
	var sum int64
	for i, it := range c.items {
		amts[i] = o.cost(it)
		sum += amts[i]
	}
	want := func(field string, v int64) error {
		got, ok := asNum(d[field])
		if !ok || got != v {
			return fmt.Errorf("%s = %v, want %d (answer %q)", field, d[field], v, r.Answer)
		}
		return nil
	}
	switch c.intent {
	case "leaf":
		return want("amount", amts[0])
	case "sum":
		return want("total", sum)
	case "each_and_total":
		if err := want("total", sum); err != nil {
			return err
		}
		items, _ := d["items"].([]any)
		if len(items) != len(c.items) {
			return fmt.Errorf("%d items, want %d", len(items), len(c.items))
		}
		byLabel := map[string]int64{}
		for _, x := range items {
			m := x.(map[string]any)
			byLabel[m["label"].(string)], _ = asNum(m["amount"])
		}
		for i, it := range c.items {
			if byLabel[sLabel[it.svc]] != amts[i] {
				return fmt.Errorf("item %s = %d, want %d", sLabel[it.svc], byLabel[sLabel[it.svc]], amts[i])
			}
		}
	case "compare":
		if amts[0] == amts[1] {
			if d["equal"] != true {
				return fmt.Errorf("equal amounts not reported as equal: %v", d)
			}
			return nil
		}
		hi, diff := 0, amts[0]-amts[1]
		if amts[1] > amts[0] {
			hi, diff = 1, amts[1]-amts[0]
		}
		if d["higher"] != sLabel[c.items[hi].svc] {
			return fmt.Errorf("higher = %v, want %s", d["higher"], sLabel[c.items[hi].svc])
		}
		return want("difference", diff)
	case "rank":
		ranking, _ := d["ranking"].([]any)
		if len(ranking) != len(c.items) {
			return fmt.Errorf("%d ranked, want %d", len(ranking), len(c.items))
		}
		var got []int64
		for _, x := range ranking {
			n, _ := asNum(x.(map[string]any)["amount"])
			got = append(got, n)
		}
		for i := 1; i < len(got); i++ {
			if (c.asc && got[i] < got[i-1]) || (!c.asc && got[i] > got[i-1]) {
				return fmt.Errorf("ranking out of order (asc=%v): %v", c.asc, got)
			}
		}
		exp := append([]int64(nil), amts...)
		sort.Slice(exp, func(i, j int) bool { return exp[i] < exp[j] })
		sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
		for i := range exp {
			if exp[i] != got[i] {
				return fmt.Errorf("ranked amounts %v, want %v", got, exp)
			}
		}
	case "subtract":
		return want("difference", amts[0]-amts[1])
	case "discount":
		if err := want("total_before", sum); err != nil {
			return err
		}
		after := sum
		if sum >= c.threshold {
			after = sum - (sum*c.rate+50)/100
		}
		return want("total", after)
	}
	if c.assumedOne {
		for _, n := range r.Nodes {
			if n.Op == "service_cost" && (len(n.Assumed) != 1 || n.Assumed[0] != "count=1") {
				return fmt.Errorf("assumed count not reported: %+v", n)
			}
		}
	}
	return nil
}

// failures caps the error output of one category while still counting.
type failures struct {
	t     *testing.T
	name  string
	cases int
	n     int
}

func (f *failures) add(format string, a ...any) {
	f.t.Helper()
	f.n++
	if f.n <= 15 {
		f.t.Errorf(f.name+": "+format, a...)
	}
}

func (f *failures) done() {
	f.t.Logf("EVIDENCE scenario %s: %d cases, %d failures", f.name, f.cases, f.n)
}

// --------------------------------------------------------------- tests ----

// A: answers to generated questions equal the oracle's prices.
func TestScenarioAnswersMatchTheOracle(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	rng := rand.New(rand.NewSource(101))
	f := &failures{t: t, name: "A answers"}
	o := demoOracle()
	for i := 0; i < scenarioCount(3000); i++ {
		c := validCase(rng)
		f.cases++
		r, err := e.askWith(e.user, AskRequest{Query: c.q})
		if err != nil {
			f.add("%q: %v (%s)", c.q, err, err.Question)
			continue
		}
		if err := c.check(r, o); err != nil {
			f.add("%q: %v", c.q, err)
		}
	}
	f.done()
}

// B: questions that cannot be answered without guessing get one clarifying
// question, and nothing is stored for them.
func TestScenarioClarificationsStoreNothing(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	rng := rand.New(rand.NewSource(202))
	f := &failures{t: t, name: "B clarifications"}
	for i := 0; i < scenarioCount(1000); i++ {
		c := invalidCase(rng)
		if strings.Contains(c.q, "%s") {
			c.q = fmt.Sprintf(c.q, pick(rng, sSvcText[pick(rng, sServices)]))
		}
		f.cases++
		before := e.stored(e.user, "demo")
		_, err := e.askWith(e.user, AskRequest{Query: c.q})
		switch {
		case err == nil:
			f.add("%q: answered, want %s", c.q, c.clarify)
		case err.Status != 422 || (err.Hint != c.clarify && err.Code != c.clarify):
			f.add("%q: got %d %s/%s, want %s", c.q, err.Status, err.Code, err.Hint, c.clarify)
		case err.Code == "NEEDS_CLARIFICATION" && err.Question == "":
			f.add("%q: a clarification without a question", c.q)
		}
		if after := e.stored(e.user, "demo"); after != before {
			f.add("%q: stored %d entries", c.q, after-before)
		}
	}
	f.done()
}

// runSequence interleaves questions with everything that can make a stored
// result wrong: price changes, invalidations, namespace-wide invalidation,
// time passing beyond deadlines, sweeps, forced recomputation. Every answer
// must equal the oracle at that moment.
func runSequence(t *testing.T, e *testEnv, f *failures, rng *rand.Rand, steps int, useLocal bool) {
	o := demoOracle()
	clock := time.Now().UnixMilli()
	store.NowMs = func() int64 { return clock }
	defer func() { store.NowMs = func() int64 { return time.Now().UnixMilli() } }()
	ctx := context.Background()
	l := e.NewLocal("resp")
	var last *sCase
	changed := true
	fast, repeats, priceChanges, expiries := 0, 0, 0, 0
	defer func() {
		t.Logf("sequence: %d fast-path answers checked, %d unchanged repeats checked for zero computation, %d price changes, %d clock jumps",
			fast, repeats, priceChanges, expiries)
	}()
	for i := 0; i < steps; i++ {
		f.cases++
		op := rng.Intn(100)
		switch {
		case op < 62: // ask
			var c sCase
			repeat := last != nil && rng.Intn(10) < 3
			if repeat {
				c = *last
			} else {
				c = validCase(rng)
			}
			r, err := e.askWith(e.user, AskRequest{Query: c.q})
			if err != nil {
				f.add("step %d %q: %v", i, c.q, err)
				continue
			}
			if err := c.check(r, o); err != nil {
				f.add("step %d %q: %v", i, c.q, err)
			}
			if repeat && !changed {
				repeats++
			}
			if repeat && !changed && r.Work.LeafExecutions != 0 {
				f.add("step %d %q: repeated with nothing changed, yet %d results were computed", i, c.q, r.Work.LeafExecutions)
			}
			last, changed = &c, false
			// Whenever the fast path is willing to answer, it must agree.
			if useLocal {
				if raw, ok := l.AppendAnswer(nil, e.user, []byte(c.q)); ok {
					var fr Response
					fast++
					if err := json.Unmarshal(raw, &fr); err != nil {
						f.add("step %d: fast path returned invalid JSON: %s", i, raw)
					} else if err := c.check(&fr, o); err != nil {
						f.add("step %d fast path %q: %v", i, c.q, err)
					}
				}
			}
		case op < 72 && useLocal && last != nil: // the per-thread fast path
			raw, ok := l.AppendAnswer(nil, e.user, []byte(last.q))
			if !ok {
				continue
			}
			var r Response
			if err := json.Unmarshal(raw, &r); err != nil {
				f.add("step %d: fast path returned invalid JSON: %s", i, raw)
				continue
			}
			fast++
			if err := last.check(&r, o); err != nil {
				f.add("step %d fast path %q: %v", i, last.q, err)
			}
		case op < 82: // a price changes
			region, svc := pick(rng, sRegions), pick(rng, sServices)
			unit := 1 + rng.Int63n(1000)
			raw, _ := json.Marshal(map[string]any{"unit_price": unit, "currency": "KRW", "billing_minutes": 1})
			if _, err := e.SetSource(ctx, e.admin, "demo", "price/"+region+"/"+svc, raw); err != nil {
				f.add("step %d: set price: %v", i, err)
				continue
			}
			o[region+"/"+svc] = unit
			priceChanges++
			changed = true
		case op < 86: // previewed invalidation of one source
			src := "price/" + pick(rng, sRegions) + "/" + pick(rng, sServices)
			plan, err := e.PreviewInvalidation(ctx, e.admin, "demo", src)
			if err != nil {
				f.add("step %d: preview: %v", i, err)
				continue
			}
			if _, err := e.ApplyInvalidation(ctx, e.admin, "demo", plan.ID); err != nil {
				f.add("step %d: apply: %v", i, err)
			}
			changed = true
		case op < 88: // the whole namespace
			plan, err := e.PreviewInvalidation(ctx, e.admin, "demo", "*")
			if err == nil {
				_, err = e.ApplyInvalidation(ctx, e.admin, "demo", plan.ID)
			}
			if err != nil {
				f.add("step %d: namespace invalidation: %v", i, err)
			}
			changed = true
		case op < 93: // time passes; some entries reach their deadline
			clock += rng.Int63n(2 * 3600 * 1000)
			expiries++
			changed = true
		case op < 95:
			e.SweepOnce(ctx)
			changed = true
		default: // forced recomputation and cache-free computation
			c := validCase(rng)
			mode := pick(rng, []string{"refresh", "bypass"})
			r, err := e.askWith(e.admin, AskRequest{Query: c.q, Cache: mode})
			if err != nil {
				f.add("step %d %s %q: %v", i, mode, c.q, err)
				continue
			}
			if err := c.check(r, o); err != nil {
				f.add("step %d %s %q: %v", i, mode, c.q, err)
			}
			changed = true
		}
	}
}

// C: sequences of questions and changes on the in-process store.
func TestScenarioSequencesStayCorrect(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	f := &failures{t: t, name: "C sequences"}
	runSequence(t, e, f, rand.New(rand.NewSource(303)), scenarioCount(2000), true)
	f.done()
}

// D: concurrent requests compute each distinct result exactly once.
func TestScenarioConcurrencyComputesEachResultOnce(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	rng := rand.New(rand.NewSource(404))
	f := &failures{t: t, name: "D concurrency"}
	o := demoOracle()
	const perBatch = 50
	for b := 0; b < scenarioCount(1000)/perBatch; b++ {
		ns := fmt.Sprintf("batch-%d", b)
		pool := make([]sCase, 8)
		for i := range pool {
			pool[i] = validCase(rng)
		}
		picks := make([]int, perBatch)
		for i := range picks {
			picks[i] = rng.Intn(len(pool))
		}
		distinct := map[sItem]bool{}
		for _, p := range picks {
			for _, it := range pool[p].items {
				distinct[it] = true
			}
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		computed := 0
		start := make(chan struct{})
		for _, p := range picks {
			wg.Add(1)
			go func(c sCase) {
				defer wg.Done()
				<-start
				r, err := e.askWith(e.admin, AskRequest{Query: c.q, Namespace: ns})
				mu.Lock()
				defer mu.Unlock()
				f.cases++
				if err != nil {
					f.add("batch %d %q: %v", b, c.q, err)
					return
				}
				if err := c.check(r, o); err != nil {
					f.add("batch %d %q: %v", b, c.q, err)
				}
				computed += r.Work.LeafExecutions
			}(pool[p])
		}
		close(start)
		wg.Wait()
		if computed != len(distinct) {
			f.add("batch %d: %d computations for %d distinct results", b, computed, len(distinct))
		}
	}
	f.done()
}

// E: several tenants change their own prices; each sees only its own.
func TestScenarioTenantsStayIsolated(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	rng := rand.New(rand.NewSource(505))
	f := &failures{t: t, name: "E isolation"}
	ctx := context.Background()
	type tenant struct {
		p *Principal
		o oracle
	}
	var tenants []tenant
	for i := 0; i < 4; i++ {
		tenants = append(tenants, tenant{&Principal{ID: fmt.Sprintf("t%d", i), Role: RoleAdmin, Tenant: fmt.Sprintf("tenant-%d", i%2), Group: fmt.Sprintf("group-%d", i/2), Namespaces: []string{"*"}}, demoOracle()})
	}
	for i := 0; i < scenarioCount(500); i++ {
		f.cases++
		tn := &tenants[rng.Intn(len(tenants))]
		if rng.Intn(5) == 0 {
			region, svc := pick(rng, sRegions), pick(rng, sServices)
			unit := 1 + rng.Int63n(1000)
			raw, _ := json.Marshal(map[string]any{"unit_price": unit, "currency": "KRW", "billing_minutes": 1})
			if _, err := e.SetSource(ctx, tn.p, "demo", "price/"+region+"/"+svc, raw); err != nil {
				f.add("set price: %v", err)
				continue
			}
			tn.o[region+"/"+svc] = unit
			continue
		}
		c := validCase(rng)
		r, err := e.askWith(tn.p, AskRequest{Query: c.q})
		if err != nil {
			f.add("%s %q: %v", tn.p.ID, c.q, err)
			continue
		}
		if err := c.check(r, tn.o); err != nil {
			f.add("%s %q: %v (another tenant's result or price leaked?)", tn.p.ID, c.q, err)
		}
	}
	f.done()
}

// The harness itself: every phrasing family is generated, and a wrong price
// table is caught. Without this, a lax check would pass everything.
func TestScenarioHarnessCatchesWrongAnswers(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	rng := rand.New(rand.NewSource(101))
	// Shift each price by a different amount, so differences change too.
	wrong := demoOracle()
	for i, k := range []string{"seoul/alpha", "seoul/beta", "seoul/gamma", "tokyo/alpha", "tokyo/beta", "tokyo/gamma"} {
		wrong[k] += int64(7 * (i + 1))
	}
	intents := map[string]int{}
	caught, total := 0, 0
	for i := 0; i < 1000; i++ {
		c := validCase(rng)
		intents[c.intent]++
		r, err := e.askWith(e.user, AskRequest{Query: c.q})
		if err != nil {
			t.Fatalf("%q: %v", c.q, err)
		}
		if c.intent == "rank" || (c.intent == "discount" && c.threshold > 0) {
			continue // ordering-only and threshold checks can coincide with a shifted table
		}
		total++
		if c.check(r, wrong) != nil {
			caught++
		}
	}
	for _, intent := range []string{"leaf", "sum", "each_and_total", "compare", "rank", "subtract", "discount"} {
		if intents[intent] < 20 {
			t.Errorf("intent %s generated only %d times", intent, intents[intent])
		}
	}
	if caught < total*95/100 {
		t.Errorf("a wrong price table was caught in only %d of %d cases", caught, total)
	}
	t.Logf("intents generated: %v; wrong table caught in %d of %d checks", intents, caught, total)
}
