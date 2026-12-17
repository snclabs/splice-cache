package planner

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/version"
)

// ErrNotApplicable means the built-in rules do not cover the question and
// another planner (or the single-step path) should take it.
var ErrNotApplicable = errors.New("planner: no rule applies")

// Clarification is returned instead of a plan when a condition the answer
// depends on is missing or can be read two ways. It always carries exactly one
// question to put back to the caller.
type Clarification struct {
	Code     string   `json:"code"`
	Missing  []string `json:"missing_fields"`
	Question string   `json:"question"`
}

// Leaf is one confirmed pricing condition, kept so a follow-up question can
// refer back to it.
type Leaf struct {
	Service string `json:"service"`
	Region  string `json:"region"`
	Count   int64  `json:"count"`
	Minutes int64  `json:"minutes"`
}

// Conversation is the confirmed state a follow-up may inherit.
type Conversation struct {
	Leaves    []Leaf `json:"leaves"`
	Intent    string `json:"intent"`
	Threshold int64  `json:"threshold,omitempty"`
	RatePct   int64  `json:"rate_pct,omitempty"`
	RankOrder string `json:"rank_order,omitempty"`
}

// Result is the outcome of planning.
type Result struct {
	Plan     *graph.Plan
	Clarify  *Clarification
	State    *Conversation // what a later follow-up may inherit; nil if none
	FollowUp bool          // the plan depended on conversation state
}

// Parser applies the built-in rules.
type Parser struct {
	Lex    *Lexicon
	Limits graph.Limits
}

type ent struct {
	service                     string
	region                      string
	count, minutes              int64
	hasRegion, hasCount, hasMin bool
	excluded, from              bool
	spans                       []graph.Span
	assumed                     []string
}

type msg struct{ ko, en string }

func (m msg) pick(lang string) string {
	if lang == "ko" {
		return m.ko
	}
	return m.en
}

func clarify(lang, code string, missing []string, m msg) *Result {
	return &Result{Clarify: &Clarification{Code: code, Missing: missing, Question: m.pick(lang)}}
}

// Parse plans a question with the built-in rules. conv is the confirmed state
// of the caller's conversation, or nil.
func (p *Parser) Parse(text string, conv *Conversation) (*Result, error) {
	s := canon.Fold(text)
	lang := "en"
	if canon.IsHangul(s) {
		lang = "ko"
	}
	toks := p.Lex.scan(s)

	var nService, nDoc, nBackref, nModifier, nQuantity int
	for _, t := range toks {
		switch t.kind {
		case kService:
			nService++
		case kDoc:
			nDoc++
		case kBackref:
			nBackref++
		case kCount, kDuration:
			nQuantity++
			nModifier++
		case kRegion, kExcludePrev, kExcludeNext:
			nModifier++
		}
	}
	// A question that names a document is about the document, even when it
	// mentions a catalog service, unless it also states what to price.
	if nDoc > 0 && (nService == 0 || nQuantity == 0) {
		return p.parseDocs(s, lang, toks)
	}
	if nService == 0 && nBackref == 0 && (conv == nil || nModifier == 0) {
		return nil, ErrNotApplicable
	}

	span := func(t token) graph.Span { return graph.Span{Start: t.start, End: t.end, Text: s[t.start:t.end]} }

	var ents []*ent
	var prefix [2]*token // a quantity stated before the entities it applies to
	applied := map[*token]int{}
	curRegion, regionSeen, postfixRegions := "", false, false
	var regionTok token
	var looseRegion *token
	var vague *token
	var minus *token
	var money, percent *token
	flags := map[kind]bool{}
	eachAsk := false
	var nextCount *token
	howMuchAt, sumAt := -1, -1

	slot := func(k kind) int {
		if k == kCount {
			return 0
		}
		return 1
	}
	give := func(e *ent, q *token) {
		if q.kind == kCount {
			e.count, e.hasCount = q.val, true
		} else {
			e.minutes, e.hasMin = q.val, true
		}
		e.spans = append(e.spans, span(*q))
		applied[q]++
	}
	lacks := func(e *ent, k kind) bool {
		if k == kCount {
			return !e.hasCount
		}
		return !e.hasMin
	}

	for i := 0; i < len(toks); i++ {
		t := &toks[i]
		switch t.kind {
		case kRegion:
			if !regionSeen && len(ents) > 0 {
				postfixRegions = true
			}
			assigned := false
			if postfixRegions || !regionSeen {
				for _, e := range ents {
					if !e.hasRegion {
						e.region, e.hasRegion = t.id, true
						e.spans = append(e.spans, span(*t))
						assigned = true
					}
				}
			}
			if !assigned && len(ents) == 0 {
				looseRegion = t
			}
			curRegion, regionSeen, regionTok = t.id, true, *t
		case kService:
			e := &ent{service: t.id, from: t.from, spans: []graph.Span{span(*t)}}
			if regionSeen && !postfixRegions {
				e.region, e.hasRegion = curRegion, true
				e.spans = append(e.spans, span(regionTok))
			}
			if nextCount != nil {
				give(e, nextCount)
				nextCount = nil
			}
			for _, q := range prefix {
				if q != nil && lacks(e, q.kind) {
					give(e, q)
				}
			}
			ents = append(ents, e)
		case kCount, kDuration:
			if t.next {
				nextCount = t
				continue
			}
			var targets []*ent
			for _, e := range ents {
				if lacks(e, t.kind) && !e.excluded {
					targets = append(targets, e)
				}
			}
			if len(targets) == 0 {
				prefix[slot(t.kind)] = t
				continue
			}
			// "A와 B를 각각 한 대, 두 대": a list as long as the targets pairs up.
			list := []*token{t}
			for j := i + 1; j < len(toks) && toks[j].kind == t.kind && onlyJoiners(s[toks[j-1].end:toks[j].start]); j++ {
				list = append(list, &toks[j])
			}
			if len(list) > 1 {
				if len(list) != len(targets) {
					return clarify(lang, "QUANTITY_COUNT_MISMATCH", []string{quantityField(t.kind)}, msg{
						"수량이 " + fmt.Sprint(len(list)) + "개인데 대상은 " + fmt.Sprint(len(targets)) + "개입니다. 대상별 수량을 각각 알려주세요.",
						fmt.Sprintf("There are %d quantities for %d items. Which quantity belongs to which item?", len(list), len(targets)),
					}), nil
				}
				for k, e := range targets {
					give(e, list[k])
				}
				i += len(list) - 1
				continue
			}
			if t.collective && len(targets) > 1 {
				return clarify(lang, "SHARED_QUANTITY", []string{quantityField(t.kind)}, msg{
					"\"" + s[t.start:t.end] + "\"이 대상 전체를 합친 값으로 읽힙니다. 대상별로 얼마씩인지 알려주세요.",
					"\"" + s[t.start:t.end] + "\" reads as a total shared by all items. How is it split between them?",
				}), nil
			}
			for _, e := range targets {
				give(e, t)
			}
			prefix[slot(t.kind)] = nil
		case kVague:
			vague = t
		case kMoney:
			money = t
		case kPercent:
			percent = t
		case kMinus:
			minus = t
		case kExcludePrev:
			if len(ents) > 0 {
				ents[len(ents)-1].excluded = true
			}
		case kExcludeNext:
			for j := i + 1; j < len(toks); j++ {
				if toks[j].kind == kService {
					e := &ent{service: toks[j].id, excluded: true}
					ents = append(ents, e)
					i = j
					break
				}
			}
		case kEach:
			if i+1 < len(toks) && toks[i+1].kind == kHowMuch && strings.TrimSpace(s[t.end:toks[i+1].start]) == "" {
				eachAsk = true
			}
		default:
			flags[t.kind] = true
			if t.kind == kHowMuch && howMuchAt < 0 {
				howMuchAt = t.start
			}
			if t.kind == kSum {
				sumAt = t.start
			}
		}
	}
	// "얼마고 합계는", "how much ... and the total": two separate asks.
	if howMuchAt >= 0 && sumAt > howMuchAt {
		eachAsk = true
	}

	if vague != nil {
		return clarify(lang, "UNFIXED_DURATION", []string{"minutes"}, msg{
			"\"" + s[vague.start:vague.end] + "\"은 길이가 정해지지 않은 기간입니다. 시간 또는 일 단위로 알려주세요.",
			"\"" + s[vague.start:vague.end] + "\" has no fixed length. Give the duration in hours or days.",
		}), nil
	}
	for q, n := range applied {
		if q.collective && n > 1 {
			return clarify(lang, "SHARED_QUANTITY", []string{quantityField(q.kind)}, msg{
				"\"" + s[q.start:q.end] + "\"이 대상 전체를 합친 값으로 읽힙니다. 대상별로 얼마씩인지 알려주세요.",
				"\"" + s[q.start:q.end] + "\" reads as a total shared by all items. How is it split between them?",
			}), nil
		}
	}

	// Subtraction keeps its roles; "뺀/빼면" without a marked minuend excludes.
	subtract := false
	if minus != nil {
		var live []*ent
		for _, e := range ents {
			if !e.excluded {
				live = append(live, e)
			}
		}
		marked := -1
		for k, e := range live {
			if e.from {
				marked = k
			}
		}
		isWord := s[minus.start:minus.end] == "minus"
		switch {
		case len(live) == 2 && (marked >= 0 || isWord) && nBackref == 0:
			subtract = true
			if marked == 1 {
				ents = []*ent{live[1], live[0]}
			} else {
				ents = live
			}
		default:
			for k := len(ents) - 1; k >= 0; k-- {
				if len(ents[k].spans) > 0 && ents[k].spans[0].End <= minus.start {
					ents[k].excluded = true
					break
				}
			}
		}
	}

	excluded := map[string]bool{}
	for _, e := range ents {
		if e.excluded {
			excluded[e.service] = true
		}
	}
	var live []*ent
	for _, e := range ents {
		if !excluded[e.service] {
			live = append(live, e)
		}
	}

	followUp := nBackref > 0 || (conv != nil && len(live) == 0 && (nModifier > 0 || len(excluded) > 0))
	if followUp {
		if conv == nil || len(conv.Leaves) == 0 {
			return clarify(lang, "NO_PRIOR_CONTEXT", []string{"service", "region", "count", "minutes"}, msg{
				"이어받을 이전 질문이 없습니다. 지역, 서비스, 대수, 사용 시간을 모두 넣어 다시 질문해 주세요.",
				"There is no earlier question to continue from. Ask again with the region, service, count and duration.",
			}), nil
		}
		var err *Result
		live, err = mergeFollowUp(lang, conv, live, excluded, prefix, looseRegion, curRegion, s)
		if err != nil {
			return err, nil
		}
	} else {
		for _, e := range live {
			for _, q := range prefix {
				if q != nil && lacks(e, q.kind) {
					give(e, q)
				}
			}
		}
	}

	if len(live) == 0 {
		return clarify(lang, "NOTHING_LEFT", []string{"service"}, msg{
			"계산할 서비스가 남지 않았습니다. 어떤 서비스를 계산할지 알려주세요.",
			"No service is left to price. Which service should be included?",
		}), nil
	}
	for _, e := range live {
		name := e.service
		if n, ok := p.Lex.Service(e.service); ok {
			name = n.Name
		}
		if !e.hasRegion {
			return clarify(lang, "MISSING_REGION", []string{"region"}, msg{
				name + "의 지역이 없습니다. 어느 지역 기준인지 알려주세요.",
				"No region is given for " + name + ". Which region applies?",
			}), nil
		}
		if !e.hasMin {
			return clarify(lang, "MISSING_DURATION", []string{"minutes"}, msg{
				name + "의 사용 시간이 없습니다. 몇 시간 사용하는지 알려주세요.",
				"No duration is given for " + name + ". For how long is it used?",
			}), nil
		}
		if !e.hasCount {
			e.count, e.hasCount = 1, true
			e.assumed = append(e.assumed, "count=1")
		}
	}

	// What is being asked for.
	discount := flags[kDiscount]
	if discount && (money == nil || percent == nil) {
		return clarify(lang, "INCOMPLETE_DISCOUNT", []string{"threshold", "rate_pct"}, msg{
			"할인 조건이 불완전합니다. 기준 금액과 할인율을 함께 알려주세요.",
			"The discount rule is incomplete. Give both the threshold amount and the rate.",
		}), nil
	}
	n := len(live)
	intent := ""
	rankOrder := "desc"
	if flags[kRankAsc] {
		rankOrder = "asc"
	}
	switch {
	case subtract:
		intent = "subtract"
	case flags[kCompare] && n == 2:
		intent = "higher_and_delta"
	case (flags[kCompare] || flags[kRank] || flags[kRankAsc]) && n > 2:
		intent = "rank"
	case (flags[kRank] || flags[kRankAsc]) && n == 2:
		intent = "rank"
	case eachAsk && flags[kSum]:
		intent = "each_and_total"
	case flags[kSum] || discount:
		intent = "sum"
	case eachAsk:
		intent = "each"
	case followUp && conv.Intent != "":
		intent = conv.Intent
		if conv.RankOrder != "" {
			rankOrder = conv.RankOrder
		}
	case n == 1:
		intent = "leaf"
	default:
		intent = "each_and_total"
	}
	var threshold, rate int64
	if discount {
		threshold, rate = money.val, percent.val
		if rate >= 100 {
			return clarify(lang, "INCOMPLETE_DISCOUNT", []string{"rate_pct"}, msg{
				"할인율은 100% 미만이어야 합니다. 할인율을 다시 알려주세요.",
				"The discount rate must be below 100%. What is the rate?",
			}), nil
		}
	} else if followUp && conv.Threshold > 0 && intent == conv.Intent {
		threshold, rate = conv.Threshold, conv.RatePct
	}
	if threshold > 0 && intent != "sum" && intent != "each_and_total" && intent != "leaf" {
		return clarify(lang, "DISCOUNT_TARGET", []string{"intent"}, msg{
			"할인은 합계에만 적용할 수 있습니다. 합계를 구할지 비교할지 알려주세요.",
			"A discount applies to a total only. Do you want the total or the comparison?",
		}), nil
	}
	// Roles that need exactly two operands collapse when a follow-up removed one.
	if (intent == "subtract" || intent == "higher_and_delta") && n != 2 {
		intent = map[bool]string{true: "leaf", false: "each_and_total"}[n == 1]
	}
	if intent == "rank" && n < 2 {
		intent = "leaf"
	}
	if n == 1 && (intent == "sum" || intent == "each" || intent == "each_and_total") && threshold == 0 {
		intent = "leaf"
	}

	plan := &graph.Plan{Version: version.Plan, Lang: lang, Planner: "rules"}
	if flags[kTable] {
		plan.Format = "table"
	}
	state := &Conversation{Intent: intent, Threshold: threshold, RatePct: rate}
	if intent == "rank" {
		state.RankOrder = rankOrder
	}
	var ids []string
	for i, e := range live {
		id := fmt.Sprintf("n%d", i+1)
		label := e.service
		if nm, ok := p.Lex.Service(e.service); ok {
			label = nm.Name
		}
		plan.Nodes = append(plan.Nodes, graph.Node{
			ID: id, Op: "service_cost", Label: label, Spans: e.spans, Assumed: e.assumed,
			Args: map[string]any{"service": e.service, "region": e.region, "count": e.count, "minutes": e.minutes},
		})
		ids = append(ids, id)
		state.Leaves = append(state.Leaves, Leaf{e.service, e.region, e.count, e.minutes})
	}
	switch intent {
	case "leaf":
		plan.Output = ids[0]
	case "rank":
		plan.Nodes = append(plan.Nodes, graph.Node{ID: "out", Op: "rank", Deps: ids, Label: "rank", Args: map[string]any{"order": rankOrder}})
		plan.Output = "out"
	default:
		plan.Nodes = append(plan.Nodes, graph.Node{ID: "out", Op: intent, Deps: ids, Label: labelOf(intent), Args: map[string]any{}})
		plan.Output = "out"
	}
	if threshold > 0 {
		base := plan.Output
		if intent != "sum" {
			plan.Nodes = append(plan.Nodes, graph.Node{ID: "total", Op: "sum", Deps: ids, Label: "total", Args: map[string]any{}})
			base = "total"
		}
		plan.Nodes = append(plan.Nodes, graph.Node{ID: "discounted", Op: "threshold_discount", Deps: []string{base}, Label: "discount",
			Args: map[string]any{"threshold": threshold, "rate_pct": rate}})
		plan.Output = "discounted"
	}
	if err := plan.Normalize(p.Limits); err != nil {
		return nil, err
	}
	return &Result{Plan: plan, State: state, FollowUp: followUp}, nil
}

func labelOf(op string) string {
	switch op {
	case "sum":
		return "total"
	case "higher_and_delta":
		return "difference"
	case "each_and_total":
		return "each and total"
	}
	return op
}

func quantityField(k kind) string {
	if k == kCount {
		return "count"
	}
	return "minutes"
}

// mergeFollowUp applies the changes a follow-up names to the confirmed state
// of the conversation. Only conditions that were confirmed before carry over.
func mergeFollowUp(lang string, conv *Conversation, changes []*ent, excluded map[string]bool, prefix [2]*token, looseRegion *token, curRegion, s string) ([]*ent, *Result) {
	var out []*ent
	index := map[string]*ent{}
	for _, l := range conv.Leaves {
		if excluded[l.Service] {
			continue
		}
		e := &ent{service: l.Service, region: l.Region, count: l.Count, minutes: l.Minutes, hasRegion: true, hasCount: true, hasMin: true}
		out = append(out, e)
		index[l.Service] = e
	}
	uniform := func(get func(Leaf) any) (any, bool) {
		var first any
		for i, l := range conv.Leaves {
			if i == 0 {
				first = get(l)
			} else if get(l) != first {
				return nil, false
			}
		}
		return first, len(conv.Leaves) > 0
	}
	for _, c := range changes {
		if base, ok := index[c.service]; ok {
			if c.hasRegion {
				base.region = c.region
			}
			if c.hasCount {
				base.count = c.count
			}
			if c.hasMin {
				base.minutes = c.minutes
			}
			base.spans = append(base.spans, c.spans...)
			continue
		}
		e := *c
		if !e.hasRegion {
			if v, ok := uniform(func(l Leaf) any { return l.Region }); ok {
				e.region, e.hasRegion = v.(string), true
			}
		}
		if !e.hasMin {
			if v, ok := uniform(func(l Leaf) any { return l.Minutes }); ok {
				e.minutes, e.hasMin = v.(int64), true
			}
		}
		if !e.hasCount {
			if v, ok := uniform(func(l Leaf) any { return l.Count }); ok {
				e.count, e.hasCount = v.(int64), true
			}
		}
		if !e.hasRegion || !e.hasMin {
			return nil, clarify(lang, "AMBIGUOUS_INHERITANCE", []string{"region", "minutes"}, msg{
				"이전 질문의 조건이 대상마다 달라서 새 대상에 무엇을 적용할지 알 수 없습니다. 지역과 사용 시간을 알려주세요.",
				"The earlier conditions differ per item, so it is unclear which apply to the new one. Give its region and duration.",
			})
		}
		out = append(out, &e)
		index[e.service] = &e
	}
	if len(changes) == 0 {
		// A bare change ("150시간으로", "도쿄 기준으로") applies to everything kept.
		for _, q := range prefix {
			if q == nil {
				continue
			}
			for _, e := range out {
				if q.kind == kCount {
					e.count = q.val
				} else {
					e.minutes = q.val
				}
				e.spans = append(e.spans, graph.Span{Start: q.start, End: q.end, Text: s[q.start:q.end]})
			}
		}
		if looseRegion != nil {
			for _, e := range out {
				e.region = curRegion
			}
		}
	}
	return out, nil
}

var docStop = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields("에서 에 와 과 랑 이랑 및 그리고 두 세 문서 문서들 를 을 의 은 는 이 가 도 에서의 대해 대해서 대한 관해 관한 " +
		"비교해줘 비교해 비교 요약해줘 요약해 요약 알려줘 찾아줘 찾아 찾아서 정리해줘 정리해 정리 근거 근거를 인용 함께 같이 보여줘 설명해줘 설명해 해줘 주세요 각각 " +
		"compare summarize summarise what does do say about in and the from please show find tell me of on for to across between both evidence") {
		m[w] = true
	}
	return m
}()

// parseDocs plans a question about registered documents: one evidence
// extraction per document, then a comparison or summary over them.
func (p *Parser) parseDocs(s, lang string, toks []token) (*Result, error) {
	var docs []string
	seen := map[string]bool{}
	compare := false
	rest := []byte(s)
	for _, t := range toks {
		switch t.kind {
		case kDoc:
			if !seen[t.id] {
				seen[t.id] = true
				docs = append(docs, t.id)
			}
			for i := t.start; i < t.end; i++ {
				rest[i] = ' '
			}
		case kCompare:
			compare = true
		}
	}
	var words []string
	for _, w := range strings.Fields(string(rest)) {
		w = strings.Trim(w, "?!.,;:\"'()[]")
		if w != "" && !docStop[w] {
			words = append(words, w)
		}
	}
	topic := strings.Join(words, " ")
	if topic == "" {
		return clarify(lang, "MISSING_TOPIC", []string{"topic"}, msg{
			"문서에서 무엇을 찾을지 알려주세요.",
			"What should be looked up in the documents?",
		}), nil
	}
	mode := "summary"
	if compare || len(docs) > 1 {
		mode = "compare"
	}
	plan := &graph.Plan{Version: version.Plan, Lang: lang, Planner: "rules"}
	sort.Strings(docs)
	var ids []string
	for i, d := range docs {
		id := fmt.Sprintf("n%d", i+1)
		label := d
		if nm, ok := p.Lex.Doc(d); ok {
			label = nm.Name
		}
		plan.Nodes = append(plan.Nodes, graph.Node{ID: id, Op: "doc_evidence", Label: label, Args: map[string]any{"doc": d, "topic": topic}})
		ids = append(ids, id)
	}
	plan.Nodes = append(plan.Nodes, graph.Node{ID: "out", Op: "evidence_compare", Deps: ids, Label: mode, Args: map[string]any{"topic": topic, "mode": mode}})
	plan.Output = "out"
	if err := plan.Normalize(p.Limits); err != nil {
		return nil, err
	}
	return &Result{Plan: plan}, nil
}
