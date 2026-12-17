package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

// ProbeStep is one request of the prefix-reuse probe.
type ProbeStep struct {
	Name         string   `json:"name"`
	Salt         string   `json:"salt"`
	CachedTokens *int     `json:"cached_tokens"`
	PromptTokens int      `json:"prompt_tokens"`
	CounterDelta *float64 `json:"engine_counter_delta"`
	AnswerOK     bool     `json:"answer_ok"`
	LatencyMs    int64    `json:"latency_ms"`
}

// ProbeReport is the evidence gathered by Probe.
type ProbeReport struct {
	Verdict string      `json:"verdict"` // PASS, FAIL or UNKNOWN
	Reason  string      `json:"reason"`
	Steps   []ProbeStep `json:"steps"`
}

// probeDocument builds a long text whose every line holds a distinct fact, so
// two questions about different lines share the whole document as a prefix
// and still have different correct answers.
func probeDocument(tag string, lines int) (string, func(n int) string) {
	code := func(n int) string { return fmt.Sprintf("%s-%04d-%03d", strings.ToUpper(tag[:4]), n*37%9973, n) }
	var b strings.Builder
	b.WriteString("Inventory ledger " + tag + ". Each line assigns one access code to one shelf.\n")
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "Shelf %d holds the access code %s and was audited in cycle %d.\n", i, code(i), i%12+1)
	}
	return b.String(), code
}

// Probe checks, against the live engine, that computed prompt prefixes are
// reused inside one isolation boundary and not across two.
//
// It sends question P then question Q under one fresh salt, then Q again under
// a second fresh salt. The reused-token counts must read zero, positive, zero.
// Flags and configuration prove nothing; only what the engine reports counts.
func Probe(ctx context.Context, e Engine) ProbeReport {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tag := hex.EncodeToString(rnd[:])
	doc, code := probeDocument(tag, 160)
	system := "Answer with the access code only."
	ask := func(n int) string { return fmt.Sprintf("Which access code does shelf %d hold?", n) }
	s1, s2 := "probe-"+tag+"-a", "probe-"+tag+"-b"
	plan := []struct {
		name, salt string
		shelf      int
	}{{"first use", s1, 41}, {"same boundary", s1, 97}, {"other boundary", s2, 97}}

	rep := ProbeReport{}
	for _, p := range plan {
		before, _, counters, _ := e.PrefixCounters(ctx)
		res, err := e.Generate(ctx, Request{System: system, Prefix: doc, Question: ask(p.shelf), Salt: p.salt, MaxTokens: 32})
		if err != nil {
			rep.Verdict, rep.Reason = "FAIL", p.name+": "+err.Error()
			return rep
		}
		step := ProbeStep{Name: p.name, Salt: p.salt, PromptTokens: res.PromptTokens, LatencyMs: res.Duration.Milliseconds(),
			AnswerOK: strings.Contains(res.Text, code(p.shelf))}
		if res.CachedKnown {
			n := res.CachedTokens
			step.CachedTokens = &n
		}
		if counters {
			if after, _, ok, _ := e.PrefixCounters(ctx); ok {
				d := after - before
				step.CounterDelta = &d
			}
		}
		rep.Steps = append(rep.Steps, step)
	}
	reused := func(s ProbeStep) (float64, bool) {
		if s.CachedTokens != nil {
			return float64(*s.CachedTokens), true
		}
		if s.CounterDelta != nil {
			return *s.CounterDelta, true
		}
		return 0, false
	}
	a, okA := reused(rep.Steps[0])
	b, okB := reused(rep.Steps[1])
	c, okC := reused(rep.Steps[2])
	switch {
	case !okA || !okB || !okC:
		rep.Verdict, rep.Reason = "UNKNOWN", "the engine reported neither per-request reused tokens nor prefix counters"
	case !e.Isolates():
		rep.Verdict, rep.Reason = "FAIL", "this engine kind does not accept an isolation boundary"
	case a != 0:
		rep.Verdict, rep.Reason = "FAIL", "the first request under a fresh boundary reported reuse"
	case b <= 0:
		rep.Verdict, rep.Reason = "FAIL", "no reuse inside one boundary: prefix reuse is off or not effective"
	case c != 0:
		rep.Verdict, rep.Reason = "FAIL", "reuse crossed boundaries: the engine ignores the isolation salt"
	case !rep.Steps[0].AnswerOK || !rep.Steps[1].AnswerOK || !rep.Steps[2].AnswerOK:
		rep.Verdict, rep.Reason = "FAIL", "prefix reuse was observed but an answer was wrong"
	default:
		rep.Verdict, rep.Reason = "PASS", "reuse inside the boundary, none across it, answers correct"
	}
	return rep
}
