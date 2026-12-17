package core

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/verify"
)

// runLeaf executes one leaf operation and validates what it produced. A
// result that fails validation is an error; it is never returned or stored.
func (r *run) runLeaf(ctx context.Context, i int) (*graph.Value, *Error) {
	s := r.s
	cn := &r.c.nodes[i]
	if s.Hooks.BeforeLeaf != nil {
		s.Hooks.BeforeLeaf(cn.n)
	}
	var row *source.Row
	if len(cn.src) > 0 {
		row = r.rows[cn.src[0]]
	}
	var v *graph.Value
	var e *Error
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, ctxError(err)
		}
		r.sc.countExec(cn.op.Name + "/" + cn.n.Label)
		switch cn.op.Name {
		case "service_cost":
			v, e = serviceCost(cn.n, row, s.Catalog)
		case "doc_evidence":
			v, e = r.docEvidence(ctx, cn.n, row)
		case "llm_answer":
			v, e = r.llmAnswer(ctx, cn.n, row)
		default:
			e = errf(500, "NO_EXECUTOR", false, "no executor for %s", cn.op.Name)
		}
		if e == nil || !e.Retryable || attempt >= r.cfg.Limits.LeafRetries {
			break
		}
		select {
		case <-time.After(time.Duration(50*(attempt+1)) * time.Millisecond):
		case <-ctx.Done():
			return nil, ctxError(ctx.Err())
		}
	}
	if e != nil {
		return nil, e
	}
	if e := checkValue(cn.op, v, row); e != nil {
		return nil, e
	}
	return v, nil
}

// checkValue rejects results whose shape or unit is not what the operation is
// registered to produce.
func checkValue(op *graph.Op, v *graph.Value, row *source.Row) *Error {
	bad := func(why string) *Error {
		return errf(500, "VERIFICATION_FAILED", false, "the result of %s was discarded: %s", op.Name, why)
	}
	if v.Kind != op.Result {
		return bad("unexpected result type " + v.Kind)
	}
	switch v.Kind {
	case graph.KindMoney:
		if v.Amount < 0 {
			return bad("negative amount")
		}
		if len(v.Currency) != 3 || strings.ToUpper(v.Currency) != v.Currency {
			return bad("missing or malformed currency unit")
		}
		if row != nil && row.Price() != nil && row.Price().Currency != v.Currency {
			return bad("currency differs from the price row")
		}
	case graph.KindEvidence:
		if row == nil || row.Doc() == nil {
			return bad("no document to check the evidence against")
		}
		for _, q := range v.Quotes {
			if !strings.Contains(row.Doc().Text, q.Text) || q.Rev != row.Rev {
				return bad("a quoted passage is not in the document revision that was read")
			}
		}
	case graph.KindText:
		if strings.TrimSpace(v.Text) == "" {
			return bad("empty text")
		}
	}
	return nil
}

func serviceCost(n *graph.Node, row *source.Row, cat *source.Catalog) (*graph.Value, *Error) {
	service, region := n.Str("service"), n.Str("region")
	label := n.Label
	if row == nil || row.Price() == nil {
		e := errf(422, "NO_PRICE", false, "there is no price for %s in region %s", label, region)
		e.Missing = []string{"region", "service"}
		return nil, e
	}
	p := row.Price()
	count, minutes := n.Int("count"), n.Int("minutes")
	if count <= 0 || minutes <= 0 {
		return nil, errf(422, "BAD_QUANTITY", false, "count and duration must be positive")
	}
	billed := (minutes + p.BillingMinutes - 1) / p.BillingMinutes * p.BillingMinutes
	if p.UnitPrice > 0 && (count > (1<<62)/p.UnitPrice || billed > (1<<62)/(p.UnitPrice*count)) {
		return nil, errf(422, "AMOUNT_OVERFLOW", false, "the amount is too large to represent")
	}
	amount := (p.UnitPrice*count*billed + 30) / 60
	return &graph.Value{Kind: graph.KindMoney, Label: label, Amount: amount, Currency: p.Currency,
		Fields: map[string]any{"service": service, "region": region, "count": count, "minutes": minutes,
			"unit_price": p.UnitPrice, "source_rev": row.Rev}}, nil
}

// sentences splits a document into passages that can be quoted verbatim.
func sentences(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		for line != "" {
			cut := -1
			for _, end := range []string{". ", "? ", "! ", "다. "} {
				if i := strings.Index(line, end); i >= 0 && (cut < 0 || i+len(end)-1 < cut) {
					cut = i + len(end) - 1
				}
			}
			if cut < 0 {
				out = append(out, line)
				break
			}
			out = append(out, strings.TrimSpace(line[:cut]))
			line = strings.TrimSpace(line[cut:])
		}
	}
	return out
}

var particles = []string{"에서의", "에서", "으로", "에게", "까지", "부터", "을", "를", "이", "가", "은", "는", "의", "에", "로", "와", "과", "도", "만"}

func stem(word string) string {
	for _, p := range particles {
		if strings.HasSuffix(word, p) && len(word) > len(p)+3 {
			return strings.TrimSuffix(word, p)
		}
	}
	return word
}

var aspectWords = map[string][]string{
	"cause":  {"원인", "때문", "탓", "까닭", "이유", "cause", "because", "due to"},
	"effect": {"영향", "결과", "피해", "impact", "effect", "result"},
	"action": {"조치", "대응", "해결", "개선", "복구", "fix", "mitigat", "action"},
}

// extractEvidence is the built-in extractor: it selects the passages of a
// document that share the topic's terms and its aspect (cause, effect,
// action). It quotes; it never paraphrases.
func extractEvidence(docID string, row *source.Row, topic string) *graph.Value {
	doc := row.Doc()
	sig := verify.Extract(topic)
	var terms []string
	for _, w := range strings.Fields(canon.Fold(topic)) {
		if t := stem(strings.Trim(w, "?!.,")); len(t) >= 2 {
			terms = append(terms, t)
		}
	}
	type scored struct {
		idx   int
		text  string
		score float64
	}
	var picks []scored
	for idx, sent := range sentences(doc.Text) {
		folded := canon.Fold(sent)
		matched := 0
		for _, t := range terms {
			if strings.Contains(folded, t) {
				matched++
			}
		}
		score := 0.0
		if len(terms) > 0 {
			score = float64(matched) / float64(len(terms))
		}
		onAspect := len(sig.Aspects) == 0
		for _, a := range sig.Aspects {
			for _, w := range aspectWords[a] {
				if strings.Contains(folded, w) {
					score += 0.5
					onAspect = true
					break
				}
			}
		}
		// A passage that shares a word with the topic but speaks to another
		// aspect of it (the effect, when the cause was asked) is not evidence.
		if !onAspect && matched < len(terms) {
			continue
		}
		if score >= 0.5 {
			picks = append(picks, scored{idx, sent, score})
		}
	}
	sort.SliceStable(picks, func(i, j int) bool { return picks[i].score > picks[j].score })
	if len(picks) > 3 {
		picks = picks[:3]
	}
	sort.Slice(picks, func(i, j int) bool { return picks[i].idx < picks[j].idx })
	v := &graph.Value{Kind: graph.KindEvidence, Label: doc.Title, Fields: map[string]any{"doc": docID, "rev": row.Rev, "topic": topic}}
	if v.Label == "" {
		v.Label = docID
	}
	for _, p := range picks {
		v.Quotes = append(v.Quotes, graph.Quote{Doc: docID, Rev: row.Rev, Index: p.idx, Text: p.text})
	}
	return v
}

const evidencePrompt = "You locate evidence in a document. Reply with a JSON object of the form " +
	"{\"quotes\": [\"...\"]} holding at most three sentences copied character for character from the document " +
	"that bear on the topic. Do not paraphrase, merge or shorten sentences. Reply {\"quotes\": []} when nothing applies."

func (r *run) docEvidence(ctx context.Context, n *graph.Node, row *source.Row) (*graph.Value, *Error) {
	docID, topic := n.Str("doc"), n.Str("topic")
	if row == nil || row.Doc() == nil {
		e := errf(422, "NO_DOCUMENT", false, "document %q is not registered in this namespace", docID)
		e.Missing = []string{"doc"}
		return nil, e
	}
	if r.s.Engine == nil {
		return extractEvidence(docID, row, topic), nil
	}
	res, e := r.generate(ctx, engine.Request{System: evidencePrompt, Prefix: "Document:\n" + row.Doc().Text,
		Question: "Topic: " + topic, MaxTokens: r.cfg.Inference.MaxTokens, JSON: true})
	if e != nil {
		return nil, e
	}
	var parsed struct {
		Quotes []string `json:"quotes"`
	}
	text := res.Text
	if i := strings.IndexByte(text, '{'); i >= 0 {
		text = text[i:]
	}
	if j := strings.LastIndexByte(text, '}'); j >= 0 {
		text = text[:j+1]
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, errf(500, "VERIFICATION_FAILED", false, "the engine did not return the evidence format")
	}
	sents := sentences(row.Doc().Text)
	v := &graph.Value{Kind: graph.KindEvidence, Label: row.Doc().Title, Fields: map[string]any{"doc": docID, "rev": row.Rev, "topic": topic}}
	for _, q := range parsed.Quotes {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		idx := -1
		for k, sent := range sents {
			if strings.Contains(sent, q) || strings.Contains(q, sent) {
				idx = k
				break
			}
		}
		v.Quotes = append(v.Quotes, graph.Quote{Doc: docID, Rev: row.Rev, Index: idx, Text: q})
	}
	return v, nil
}

const answerPrompt = "Answer the question concisely and factually. When context is provided, rely on it; " +
	"if it does not contain the answer, say that it does not."

func (r *run) llmAnswer(ctx context.Context, n *graph.Node, row *source.Row) (*graph.Value, *Error) {
	if r.s.Engine == nil {
		return nil, errf(422, "UNSUPPORTED_QUERY", false, "this question needs a model engine and none is configured")
	}
	req := engine.Request{System: answerPrompt, Question: n.Str("question"), MaxTokens: r.cfg.Inference.MaxTokens}
	if r.req.ContextRef != "" {
		if row == nil || row.Doc() == nil {
			e := errf(422, "NO_DOCUMENT", false, "context document %q is not registered in this namespace", r.req.ContextRef)
			e.Missing = []string{"context_ref"}
			return nil, e
		}
		req.Prefix = "Context:\n" + row.Doc().Text
	}
	res, e := r.generate(ctx, req)
	if e != nil {
		return nil, e
	}
	return &graph.Value{Kind: graph.KindText, Label: "answer", Text: res.Text}, nil
}

// generate calls the engine with the scope's isolation salt and accounts for
// what the engine reports. Tokens the engine does not report stay unknown.
func (r *run) generate(ctx context.Context, req engine.Request) (*engine.Result, *Error) {
	s := r.s
	if r.cfg.Inference.IsolateByScope {
		rev, ok := s.modelRevision(ctx)
		if !ok {
			rev = "unidentified"
		}
		req.Salt = engine.Salt(s.secret, r.sc.id, rev, r.cfg.Inference.PromptRevision)
	}
	tctx, cancel := context.WithTimeout(ctx, time.Duration(r.cfg.Inference.TimeoutMs)*time.Millisecond)
	res, err := s.Engine.Generate(tctx, req)
	cancel()
	if err != nil {
		s.Metrics.Engine.With(`kind="generate",outcome="error"`).Add(1)
		s.markDegraded("engine", err)
		if ctx.Err() != nil {
			return nil, ctxError(ctx.Err())
		}
		return nil, errf(503, "ENGINE_UNAVAILABLE", true, "the model engine did not answer")
	}
	s.clearDegraded("engine")
	s.Metrics.Engine.With(`kind="generate",outcome="ok"`).Add(1)
	s.Metrics.PromptTokens.Add(uint64(res.PromptTokens))
	r.mu.Lock()
	r.modelCalls++
	r.work.LLMCalls++
	r.promptSum += res.PromptTokens
	if res.CachedKnown {
		r.cachedKnown = true
		r.cachedSum += res.CachedTokens
		s.Metrics.CachedTokens.Add(uint64(res.CachedTokens))
	} else {
		r.cachedMiss = true
	}
	r.mu.Unlock()
	return res, nil
}

func (s *Service) modelCacheIdle() ModelCache {
	switch {
	case s.Engine == nil:
		return ModelCache{Status: "unsupported"}
	case s.Config().Inference.PrefixCache == "off":
		return ModelCache{Status: "disabled"}
	}
	return ModelCache{Status: "not_invoked"}
}

func (r *run) modelCache() ModelCache {
	mc := r.s.modelCacheIdle()
	if mc.Status != "not_invoked" || r.modelCalls == 0 {
		return mc
	}
	prompt := r.promptSum
	mc.PromptTokens = &prompt
	if r.cachedMiss || !r.cachedKnown {
		mc.Status = "unknown"
		return mc
	}
	cached := r.cachedSum
	mc.CachedTokens = &cached
	mc.Status = "miss"
	if cached > 0 {
		mc.Status = "hit"
	}
	return mc
}

// modelRevision returns the identity of the served model build. Results that
// depend on the model are keyed by it, so a changed model never reuses them.
//
// ok is false when the build cannot be identified (the engine's model listing
// could not be read and no earlier answer is known). Results that depend on
// the model are then neither reused nor stored: keying them by the model's
// name alone could mix the results of two builds served under one name.
func (s *Service) modelRevision(ctx context.Context) (rev string, ok bool) {
	if s.Engine == nil {
		return "", true
	}
	if p := s.modelRev.Load(); p != nil && time.Now().Unix()-s.revAt.Load() < 60 {
		return *p, true
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	rev, err := s.Engine.Revision(tctx)
	cancel()
	if err != nil {
		if p := s.modelRev.Load(); p != nil {
			return *p, true // the last confirmed build; re-checked at the next call
		}
		return "", false
	}
	s.modelRev.Store(&rev)
	s.revAt.Store(time.Now().Unix())
	return rev, true
}
