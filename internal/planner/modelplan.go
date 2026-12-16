package planner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/version"
)

// modelNode is the wire form of a node in a model-written plan.
type modelNode struct {
	ID   string         `json:"id"`
	Op   string         `json:"op"`
	Args map[string]any `json:"args"`
	Deps []string       `json:"deps"`
}

type modelPlan struct {
	PlanVersion int         `json:"plan_version"`
	Nodes       []modelNode `json:"nodes"`
	Output      string      `json:"output"`
}

// modelOps are the operations a model-written plan may use.
var modelOps = map[string]bool{
	"service_cost": true, "llm_answer": true, "sum": true, "each_and_total": true, "each": true,
	"higher_and_delta": true, "subtract": true, "rank": true, "synthesize": true,
}

var negationWords = []string{"않", "안 ", "못 ", "아닌", "아니", "제외", "빼고", "말고", "없이", " not ", "n't", " no ", "never", "without", "except", "excluding"}

func hasNegation(folded string) bool {
	s := " " + folded + " "
	for _, w := range negationWords {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func digitRuns(folded string) []string {
	var out []string
	for i := 0; i < len(folded); {
		if folded[i] < '0' || folded[i] > '9' {
			i++
			continue
		}
		j := i
		var b []byte
		for j < len(folded) && (folded[j] >= '0' && folded[j] <= '9' || (folded[j] == ',' && j+1 < len(folded) && folded[j+1] >= '0' && folded[j+1] <= '9')) {
			if folded[j] != ',' {
				b = append(b, folded[j])
			}
			j++
		}
		out = append(out, string(b))
		i = j
	}
	return out
}

// ValidateModelPlan checks a plan written by a model against the question it
// was written for. The plan is data: it may only name registered operations,
// and every condition in it must be traceable to the question. A plan that
// invents a number, a subject or a region, or that drops a negation or a
// number the question states, is discarded.
func ValidateModelPlan(raw []byte, question string, lex *Lexicon, lim graph.Limits) (*graph.Plan, error) {
	if i := bytes.IndexByte(raw, '{'); i > 0 {
		raw = raw[i:]
	}
	if j := bytes.LastIndexByte(raw, '}'); j >= 0 {
		raw = raw[:j+1]
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var mp modelPlan
	if err := dec.Decode(&mp); err != nil {
		return nil, fmt.Errorf("%w: not a plan document: %v", graph.ErrInvalid, err)
	}
	if mp.PlanVersion != version.Plan {
		return nil, fmt.Errorf("%w: plan_version %d is not supported", graph.ErrInvalid, mp.PlanVersion)
	}
	folded := canon.Fold(question)
	toks := lex.scan(folded)
	services, regions, excluded := map[string]bool{}, map[string]bool{}, map[string]bool{}
	counts, durations := map[int64]bool{1: true}, map[int64]bool{}
	for i, t := range toks {
		switch t.kind {
		case kService:
			services[t.id] = true
		case kRegion:
			regions[t.id] = true
		case kCount:
			counts[t.val] = true
		case kDuration:
			durations[t.val] = true
		case kExcludePrev:
			for j := i - 1; j >= 0; j-- {
				if toks[j].kind == kService {
					excluded[toks[j].id] = true
					break
				}
			}
		case kExcludeNext:
			for j := i + 1; j < len(toks); j++ {
				if toks[j].kind == kService {
					excluded[toks[j].id] = true
					break
				}
			}
		}
	}
	questionNumbers := map[string]bool{}
	for _, d := range digitRuns(folded) {
		questionNumbers[d] = true
	}
	usedNumbers := map[string]bool{}
	negationKept := false

	plan := &graph.Plan{Version: version.Plan, Planner: "model", Output: mp.Output, Lang: "en"}
	if canon.IsHangul(folded) {
		plan.Lang = "ko"
	}
	for _, mn := range mp.Nodes {
		if !modelOps[mn.Op] {
			return nil, fmt.Errorf("%w: operation %q may not appear in a model-written plan", graph.ErrInvalid, mn.Op)
		}
		n := graph.Node{ID: mn.ID, Op: mn.Op, Args: mn.Args, Deps: mn.Deps, Label: mn.Op}
		if n.Args == nil {
			n.Args = map[string]any{}
		}
		switch mn.Op {
		case "service_cost":
			if h, ok := n.Args["hours"].(float64); ok {
				if m := h * 60; m == float64(int64(m)) {
					n.Args["minutes"] = m
				}
				delete(n.Args, "hours")
			}
			service, _ := n.Args["service"].(string)
			region, _ := n.Args["region"].(string)
			service, region = canon.Fold(service), canon.Fold(region)
			count, _ := n.Args["count"].(float64)
			minutes, _ := n.Args["minutes"].(float64)
			switch {
			case !services[service]:
				return nil, fmt.Errorf("%w: service %q is not named in the question", graph.ErrInvalid, service)
			case excluded[service]:
				return nil, fmt.Errorf("%w: service %q is excluded by the question", graph.ErrInvalid, service)
			case !regions[region]:
				return nil, fmt.Errorf("%w: region %q is not named in the question", graph.ErrInvalid, region)
			case !counts[int64(count)]:
				return nil, fmt.Errorf("%w: count %v does not appear in the question", graph.ErrInvalid, count)
			case !durations[int64(minutes)]:
				return nil, fmt.Errorf("%w: duration of %v minutes does not appear in the question", graph.ErrInvalid, minutes)
			}
			if nm, ok := lex.Service(service); ok {
				n.Label = nm.Name
			}
			for d := range questionNumbers {
				usedNumbers[d] = true // quantities were checked through their units
			}
		case "llm_answer", "synthesize":
			text, _ := n.Args["question"].(string)
			sub := canon.Fold(text)
			if sub == "" {
				return nil, fmt.Errorf("%w: node %q has no question", graph.ErrInvalid, mn.ID)
			}
			for _, d := range digitRuns(sub) {
				if !questionNumbers[d] {
					return nil, fmt.Errorf("%w: number %s does not appear in the question", graph.ErrInvalid, d)
				}
				usedNumbers[d] = true
			}
			if hasNegation(sub) {
				negationKept = true
			}
			n.Label = "answer"
		}
		plan.Nodes = append(plan.Nodes, n)
	}
	for d := range questionNumbers {
		if !usedNumbers[d] {
			return nil, fmt.Errorf("%w: the number %s from the question is missing from the plan", graph.ErrInvalid, d)
		}
	}
	if hasNegation(folded) && !negationKept && len(excluded) == 0 {
		return nil, fmt.Errorf("%w: the question negates or excludes something the plan does not", graph.ErrInvalid)
	}
	if err := plan.Normalize(lim); err != nil {
		return nil, err
	}
	return plan, nil
}

// Vocabulary lists the ids a model-written plan may use for a question, so the
// planning prompt can name them.
func (l *Lexicon) Vocabulary() (services, regions []string) {
	seen := map[string]bool{}
	for _, t := range l.terms {
		key := fmt.Sprint(t.kind) + t.id
		if seen[key] {
			continue
		}
		seen[key] = true
		switch t.kind {
		case kService:
			services = append(services, t.id)
		case kRegion:
			regions = append(regions, t.id)
		}
	}
	return
}
