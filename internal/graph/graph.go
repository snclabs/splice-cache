// Package graph defines the plan a question is turned into: a directed acyclic
// graph of registered operations, and the structured values those operations
// produce.
package graph

import (
	"errors"
	"fmt"
	"sort"

	"github.com/snclabs/splice-cache/internal/canon"
)

// Value is the structured result of one node.
type Value struct {
	Kind     string         `json:"kind"`
	Label    string         `json:"label,omitempty"`
	Amount   int64          `json:"amount,omitempty"`
	Currency string         `json:"currency,omitempty"`
	Text     string         `json:"text,omitempty"`
	Quotes   []Quote        `json:"quotes,omitempty"`
	Fields   map[string]any `json:"fields,omitempty"`
	Items    []Value        `json:"items,omitempty"`
}

// Quote is one piece of evidence tied to the document revision it came from.
type Quote struct {
	Doc   string `json:"doc"`
	Rev   int64  `json:"rev"`
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// Value kinds.
const (
	KindMoney    = "money"
	KindEvidence = "evidence"
	KindText     = "text"
	KindList     = "list"
	KindCompare  = "comparison"
)

// Digest identifies the content of a value for dependency tracking.
func (v *Value) Digest() string {
	items := make([]any, len(v.Items))
	for i := range v.Items {
		items[i] = v.Items[i].Digest()
	}
	quotes := make([]any, len(v.Quotes))
	for i, q := range v.Quotes {
		quotes[i] = []any{q.Doc, q.Rev, int64(q.Index), q.Text}
	}
	return canon.Hex([]any{v.Kind, v.Label, v.Amount, v.Currency, v.Text, quotes, items})
}

// Span ties an extracted condition to the phrase of the question it came from.
type Span struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text"`
}

// Node is one unit of computation.
type Node struct {
	ID      string         `json:"id"`
	Op      string         `json:"op"`
	Args    map[string]any `json:"args"`
	Deps    []string       `json:"deps"`
	Label   string         `json:"label,omitempty"`
	Spans   []Span         `json:"spans,omitempty"`
	Assumed []string       `json:"assumed,omitempty"`
}

// Plan is the validated decomposition of one question.
type Plan struct {
	Version int      `json:"plan_version"`
	Nodes   []Node   `json:"nodes"`
	Output  string   `json:"output"`
	Format  string   `json:"format,omitempty"`
	Lang    string   `json:"lang,omitempty"`
	Planner string   `json:"planner,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

// ArgSpec declares one argument of an operation.
type ArgSpec struct {
	Name     string
	Type     string // "string" or "int"
	Required bool
}

// Op is a registered operation. Plans may only reference registered
// operations; the executor, permissions and source revisions are always
// decided by the server, never by the plan.
type Op struct {
	Name       string
	Version    int
	Leaf       bool
	Cacheable  bool
	Semantic   bool // eligible for candidate search by meaning
	ModelBound bool // result depends on the model and prompt revision
	SideEffect bool // changes external state: never reused, never retried
	Ordered    bool // dependency order is part of the meaning
	MinDeps    int
	MaxDeps    int // -1: unbounded
	TTLSeconds int // 0: storage default
	Result     string
	Args       []ArgSpec
}

// Registry is the closed set of operations a plan may use.
var Registry = map[string]*Op{}

func register(o *Op) { Registry[o.Name] = o }

func init() {
	str := func(n string, req bool) ArgSpec { return ArgSpec{n, "string", req} }
	num := func(n string, req bool) ArgSpec { return ArgSpec{n, "int", req} }

	register(&Op{Name: "service_cost", Version: 1, Leaf: true, Cacheable: true, Result: KindMoney,
		Args: []ArgSpec{str("service", true), str("region", true), num("count", true), num("minutes", true)}})
	register(&Op{Name: "doc_evidence", Version: 1, Leaf: true, Cacheable: true, Semantic: true, Result: KindEvidence,
		Args: []ArgSpec{str("doc", true), str("topic", true)}})
	register(&Op{Name: "llm_answer", Version: 1, Leaf: true, Cacheable: true, Semantic: true, ModelBound: true, Result: KindText,
		Args: []ArgSpec{str("question", true)}})

	register(&Op{Name: "sum", Version: 1, MinDeps: 1, MaxDeps: -1, Result: KindMoney})
	register(&Op{Name: "each", Version: 1, MinDeps: 1, MaxDeps: -1, Ordered: true, Result: KindList})
	register(&Op{Name: "each_and_total", Version: 1, MinDeps: 1, MaxDeps: -1, Ordered: true, Result: KindList})
	register(&Op{Name: "rank", Version: 1, MinDeps: 2, MaxDeps: -1, Result: KindList, Args: []ArgSpec{str("order", false)}})
	register(&Op{Name: "higher_and_delta", Version: 1, MinDeps: 2, MaxDeps: 2, Result: KindCompare, Args: []ArgSpec{str("currency", false)}})
	register(&Op{Name: "subtract", Version: 1, MinDeps: 2, MaxDeps: 2, Ordered: true, Result: KindMoney})
	register(&Op{Name: "threshold_discount", Version: 1, MinDeps: 1, MaxDeps: 1, Result: KindMoney,
		Args: []ArgSpec{num("threshold", true), num("rate_pct", true)}})
	register(&Op{Name: "evidence_compare", Version: 1, MinDeps: 1, MaxDeps: -1, Ordered: true, Result: KindCompare,
		Args: []ArgSpec{str("topic", false), str("mode", false)}})
	register(&Op{Name: "synthesize", Version: 1, Cacheable: true, ModelBound: true, MinDeps: 1, MaxDeps: -1, Ordered: true, Result: KindText,
		Args: []ArgSpec{str("question", true)}})
}

// Limits bounds the shape of a plan.
type Limits struct {
	MaxNodes int
	MaxDepth int
}

// ErrInvalid marks a plan that must be discarded.
var ErrInvalid = errors.New("invalid plan")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Normalize validates the plan against the registry and limits, coerces
// argument types, merges nodes that describe the same computation and
// reorders nodes so every dependency precedes its consumers.
func (p *Plan) Normalize(lim Limits) error {
	if len(p.Nodes) == 0 {
		return invalid("no nodes")
	}
	if lim.MaxNodes > 0 && len(p.Nodes) > lim.MaxNodes {
		return invalid("%d nodes exceed the limit of %d", len(p.Nodes), lim.MaxNodes)
	}
	byID := make(map[string]int, len(p.Nodes))
	for i := range p.Nodes {
		n := &p.Nodes[i]
		if n.ID == "" {
			return invalid("node %d has no id", i)
		}
		if _, dup := byID[n.ID]; dup {
			return invalid("duplicate node id %q", n.ID)
		}
		byID[n.ID] = i
		op := Registry[n.Op]
		if op == nil {
			return invalid("node %q uses unregistered operation %q", n.ID, n.Op)
		}
		if op.SideEffect {
			return invalid("node %q: operation %q changes external state and cannot be planned", n.ID, n.Op)
		}
		if err := coerceArgs(n, op); err != nil {
			return err
		}
		if op.Leaf && len(n.Deps) != 0 {
			return invalid("leaf node %q declares dependencies", n.ID)
		}
		if !op.Leaf && (len(n.Deps) < op.MinDeps || (op.MaxDeps >= 0 && len(n.Deps) > op.MaxDeps)) {
			return invalid("node %q: %s takes %d..%d dependencies, got %d", n.ID, n.Op, op.MinDeps, op.MaxDeps, len(n.Deps))
		}
	}
	for i := range p.Nodes {
		for _, d := range p.Nodes[i].Deps {
			if _, ok := byID[d]; !ok {
				return invalid("node %q depends on undefined node %q", p.Nodes[i].ID, d)
			}
		}
	}
	if _, ok := byID[p.Output]; !ok {
		return invalid("output %q is not a node", p.Output)
	}

	// Depth-first order; a node seen again while still open is a cycle.
	const (
		open = 1
		done = 2
	)
	state := make([]uint8, len(p.Nodes))
	depth := make([]int, len(p.Nodes))
	order := make([]int, 0, len(p.Nodes))
	var visit func(i int) error
	visit = func(i int) error {
		switch state[i] {
		case done:
			return nil
		case open:
			return invalid("dependency cycle through %q", p.Nodes[i].ID)
		}
		state[i] = open
		d := 1
		for _, dep := range p.Nodes[i].Deps {
			j := byID[dep]
			if err := visit(j); err != nil {
				return err
			}
			if depth[j]+1 > d {
				d = depth[j] + 1
			}
		}
		depth[i] = d
		if lim.MaxDepth > 0 && d > lim.MaxDepth {
			return invalid("depth %d exceeds the limit of %d", d, lim.MaxDepth)
		}
		state[i] = done
		order = append(order, i)
		return nil
	}
	if err := visit(byID[p.Output]); err != nil {
		return err
	}
	// Nodes the output never reaches are dropped: nothing may run for them.

	// Merge nodes that are the same computation.
	sig := map[string]string{} // signature -> surviving id
	alias := map[string]string{}
	out := make([]Node, 0, len(order))
	for _, i := range order {
		n := p.Nodes[i]
		deps := make([]string, len(n.Deps))
		for k, d := range n.Deps {
			deps[k] = alias[d]
		}
		n.Deps = dedupeDeps(deps, Registry[n.Op])
		sd := append([]string(nil), n.Deps...)
		if !Registry[n.Op].Ordered {
			sort.Strings(sd)
		}
		s := canon.Hex([]any{n.Op, n.Args, sd})
		if keep, ok := sig[s]; ok {
			alias[n.ID] = keep
			continue
		}
		sig[s] = n.ID
		alias[n.ID] = n.ID
		out = append(out, n)
	}
	p.Nodes = out
	p.Output = alias[p.Output]
	return nil
}

func dedupeDeps(deps []string, op *Op) []string {
	if op.Ordered {
		return deps
	}
	seen := map[string]bool{}
	out := deps[:0]
	for _, d := range deps {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func coerceArgs(n *Node, op *Op) error {
	if n.Args == nil {
		n.Args = map[string]any{}
	}
	known := map[string]ArgSpec{}
	for _, a := range op.Args {
		known[a.Name] = a
	}
	for k, v := range n.Args {
		spec, ok := known[k]
		if !ok {
			return invalid("node %q: %s has no argument %q", n.ID, op.Name, k)
		}
		switch spec.Type {
		case "string":
			s, ok := v.(string)
			if !ok {
				return invalid("node %q: argument %q must be a string", n.ID, k)
			}
			n.Args[k] = canon.Fold(s)
		case "int":
			switch x := v.(type) {
			case int:
				n.Args[k] = int64(x)
			case int64:
			case float64:
				if x != float64(int64(x)) {
					return invalid("node %q: argument %q must be a whole number", n.ID, k)
				}
				n.Args[k] = int64(x)
			default:
				return invalid("node %q: argument %q must be a number", n.ID, k)
			}
		}
	}
	for _, a := range op.Args {
		if _, ok := n.Args[a.Name]; a.Required && !ok {
			return invalid("node %q: %s requires argument %q", n.ID, op.Name, a.Name)
		}
	}
	return nil
}

// Find returns the node with the given id.
func (p *Plan) Find(id string) *Node {
	for i := range p.Nodes {
		if p.Nodes[i].ID == id {
			return &p.Nodes[i]
		}
	}
	return nil
}

// Int reads an integer argument.
func (n *Node) Int(name string) int64 {
	v, _ := n.Args[name].(int64)
	return v
}

// Str reads a string argument.
func (n *Node) Str(name string) string {
	v, _ := n.Args[name].(string)
	return v
}
