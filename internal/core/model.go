package core

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/planner"
	"github.com/snclabs/splice-cache/internal/version"
)

// worthDecomposing is the cheap test applied before a model is asked to plan:
// a short question with nothing joining two asks is answered in one step,
// because planning it would cost more than it could save.
func worthDecomposing(q string) bool {
	f := " " + canon.Fold(q) + " "
	if utf8.RuneCountInString(f) < 24 {
		return false
	}
	for _, j := range []string{" and ", " or ", " vs ", " versus ", ", ", "; ", "그리고", "각각", "비교", " 및 ", "와 ", "과 ", "랑 ", "하고 ", "또 ", "also", "both", "each", "compare", "respectively"} {
		if strings.Contains(f, j) {
			return true
		}
	}
	return strings.Count(f, "?") > 1
}

func singleStep(question string) *planner.Result {
	lang := "en"
	if canon.IsHangul(question) {
		lang = "ko"
	}
	return &planner.Result{Plan: &graph.Plan{Version: version.Plan, Lang: lang, Planner: "single", Output: "n1",
		Nodes: []graph.Node{{ID: "n1", Op: "llm_answer", Label: "answer", Args: map[string]any{"question": canon.Fold(question)}}}}}
}

func planningPrompt(services, regions []string) string {
	return "You split a question into independent computations. Reply with one JSON object and nothing else:\n" +
		"{\"plan_version\": 1, \"nodes\": [{\"id\": \"a\", \"op\": \"...\", \"args\": {...}, \"deps\": []}], \"output\": \"<id>\"}\n" +
		"Allowed operations:\n" +
		"- service_cost: args {service, region, count, hours}. A leaf. service is one of [" + strings.Join(services, ", ") + "], region one of [" + strings.Join(regions, ", ") + "].\n" +
		"- llm_answer: args {question}. A leaf holding one self-contained sub-question.\n" +
		"- sum, each_and_total, rank: combine amounts; deps list the leaves.\n" +
		"- higher_and_delta: exactly two deps; which is larger and by how much.\n" +
		"- subtract: exactly two deps; the first minus the second.\n" +
		"- synthesize: args {question}; combines llm_answer leaves into the final answer.\n" +
		"Rules: use only numbers, subjects and regions that appear in the question. Keep every negation and exclusion. " +
		"Give each leaf exactly the conditions that apply to it. Do not add steps the question does not ask for. " +
		"If the question cannot be split, return a single llm_answer node."
}

// modelPlan asks the engine to decompose a question the rules do not cover
// and validates what comes back. An invalid plan is discarded; after the
// allowed number of attempts the question takes the single-step path.
func (s *Service) modelPlan(ctx context.Context, r *run, lim graph.Limits) (*planner.Result, int, *Error) {
	if s.Engine == nil {
		e := errf(422, "UNSUPPORTED_QUERY", false, "no built-in rule covers this question and no model engine is configured")
		e.Hint = "ask about catalog services (region, count, duration) or registered documents, or configure inference.engine"
		return nil, 0, e
	}
	if !worthDecomposing(r.req.Query) {
		return singleStep(r.req.Query), 0, nil
	}
	lex := s.Lexicon()
	services, regions := lex.Vocabulary()
	calls := 0
	for attempt := 0; attempt <= r.cfg.Planner.MaxReplans; attempt++ {
		res, e := r.generate(ctx, engine.Request{System: planningPrompt(services, regions), Question: r.req.Query, MaxTokens: 1024, JSON: true})
		calls++
		r.mu.Lock()
		r.work.LLMCalls-- // planning calls are reported on their own line
		r.mu.Unlock()
		if e != nil {
			return nil, calls, e
		}
		plan, err := planner.ValidateModelPlan([]byte(res.Text), r.req.Query, lex, lim)
		if err == nil {
			return &planner.Result{Plan: plan}, calls, nil
		}
		s.Metrics.ReuseRejected.With(`reason="plan_discarded"`).Add(1)
		r.notes = append(r.notes, "a model-written plan was discarded: "+strings.TrimPrefix(err.Error(), graph.ErrInvalid.Error()+": "))
	}
	return singleStep(r.req.Query), calls, nil
}

const synthesisPrompt = "Combine the findings into one answer to the question. Use only what the findings state; " +
	"if they conflict or leave something open, say so plainly."

func (s *Service) runSynthesis(ctx context.Context, r *run, cn *cnode, deps []*graph.Value) (*graph.Value, *Error) {
	if s.Engine == nil {
		return nil, errf(422, "UNSUPPORTED_QUERY", false, "combining these answers needs a model engine and none is configured")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Question: %s\nFindings:\n", cn.n.Str("question"))
	for k, d := range deps {
		text := d.Text
		if d.Kind == graph.KindMoney {
			text = fmt.Sprintf("%s: %d %s", d.Label, d.Amount, d.Currency)
		}
		sub := ""
		if dn := r.c.nodes[cn.deps[k]].n; dn.Op == "llm_answer" {
			sub = dn.Str("question") + " -> "
		}
		fmt.Fprintf(&b, "%d. %s%s\n", k+1, sub, text)
	}
	res, e := r.generate(ctx, engine.Request{System: synthesisPrompt, Question: b.String(), MaxTokens: r.cfg.Inference.MaxTokens})
	if e != nil {
		return nil, e
	}
	if strings.TrimSpace(res.Text) == "" {
		return nil, errf(500, "VERIFICATION_FAILED", false, "the engine returned an empty answer")
	}
	return &graph.Value{Kind: graph.KindText, Label: "answer", Text: res.Text}, nil
}
