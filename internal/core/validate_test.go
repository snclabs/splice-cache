package core

import (
	"context"
	"reflect"
	"testing"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/store"
)

const (
	qCause    = "doc:ops-note-1 에서 Alpha 연결 대기가 길어진 원인을 알려줘"
	qReworded = "doc:ops-note-1 에서 Alpha 연결 대기 시간이 길어진 원인 알려줘"
)

// stagedEnv stores the evidence of qCause and returns the stored entry, so a
// test can damage it the way a stale index or a corrupted store would.
func stagedEnv(t *testing.T) (*testEnv, *store.Entry) {
	t.Helper()
	e := newEnv(t, func(c *config.Config) { c.Semantic.MinSimilarity = 0.55 }, nil, nil)
	base := e.ask(qCause)
	if base.Work.LeafExecutions != 1 {
		t.Fatalf("setup: %+v", base.Work)
	}
	again := e.ask(qCause) // an exact hit reports the entry it used
	sc, _ := e.scopeOf(e.user, "demo")
	got, err := e.Store.Get(context.Background(), sc.id, []string{again.Nodes[0].Entry})
	if err != nil || got[0] == nil {
		t.Fatalf("stored entry not found: %v", err)
	}
	return e, got[0]
}

func rejectedFor(r *Response, reason string) bool {
	for _, rj := range r.Nodes[0].Rejected {
		if rj.Reason == reason {
			return true
		}
	}
	return false
}

// A result reused by similarity reports every stage it passed.
func TestSimilarReuseReportsItsStages(t *testing.T) {
	e, _ := stagedEnv(t)
	r := e.ask(qReworded)
	n := r.Nodes[0]
	if n.Reason != "semantic" {
		t.Fatalf("not reused by similarity: %+v", n)
	}
	if want := []string{"similarity", "conditions", "context", "content"}; !reflect.DeepEqual(n.Checks, want) {
		t.Fatalf("checks %v, want %v", n.Checks, want)
	}
	// An exact hit is not a similarity reuse and lists no stages.
	if x := e.ask(qCause).Nodes[0]; x.Reason != "exact" || x.Checks != nil {
		t.Fatalf("exact hit: %+v", x)
	}
}

// Stage 3: the index nominates an entry whose own record names another
// context. It is rejected, dropped from the index, and the result computed.
func TestContextStageRejectsAnEntryOfAnotherContext(t *testing.T) {
	cases := []struct {
		name   string
		damage func(*store.Entry)
		reason string
	}{
		{"arguments", func(en *store.Entry) {
			args := map[string]any{}
			for k, v := range en.Args {
				args[k] = v
			}
			args["doc"] = "ops-note-2"
			en.Args = args
		}, "context_arguments"},
		{"source content", func(en *store.Entry) {
			en.Sources = append([]store.SourceRef(nil), en.Sources...)
			en.Sources[0].Digest = "0000"
		}, "context_sources"},
		{"source revision", func(en *store.Entry) {
			en.Sources = append([]store.SourceRef(nil), en.Sources...)
			en.Sources[0].Rev = 99
		}, "context_sources"},
		{"operation version", func(en *store.Entry) { en.OpVersion = 99 }, "context_operation"},
		{"context document", func(en *store.Entry) { en.Context = "doc/other" }, "context_document"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, en := stagedEnv(t)
			c.damage(en)
			r := e.ask(qReworded)
			if n := r.Nodes[0]; n.Action != "compute" || !rejectedFor(r, c.reason) {
				t.Fatalf("want compute after %s, got %+v", c.reason, n)
			}
			if got := e.Metrics.ReuseRejected.With(`reason="` + c.reason + `"`).Load(); got == 0 {
				t.Fatalf("rejection %s not counted", c.reason)
			}
		})
	}
}

// Stage 4: a stored value that no longer has its published digest, or whose
// quotes are not in the document revision in force, is not served.
func TestContentStageRejectsDamagedValues(t *testing.T) {
	t.Run("digest", func(t *testing.T) {
		e, en := stagedEnv(t)
		en.Value.Quotes = append(en.Value.Quotes[:0:0], en.Value.Quotes...)
		en.Value.Quotes[0].Text = "Alpha 연결 대기는 문제가 없었다."
		r := e.ask(qReworded)
		if r.Nodes[0].Action != "compute" || !rejectedFor(r, "content_digest") {
			t.Fatalf("a value changed after publication was reused: %+v", r.Nodes[0])
		}
	})
	t.Run("evidence not in the document", func(t *testing.T) {
		e, en := stagedEnv(t)
		en.Value.Quotes = append(en.Value.Quotes[:0:0], en.Value.Quotes...)
		en.Value.Quotes[0].Text = "Alpha 연결 대기는 문제가 없었다."
		en.ValueDigest = en.Value.Digest() // consistent with itself, but not with the document
		r := e.ask(qReworded)
		if r.Nodes[0].Action != "compute" || !rejectedFor(r, "content_invalid") {
			t.Fatalf("a quote absent from the document was reused: %+v", r.Nodes[0])
		}
		for _, d := range r.Data["documents"].([]map[string]any) {
			for _, q := range d["quotes"].([]map[string]any) {
				if q["text"] == "Alpha 연결 대기는 문제가 없었다." {
					t.Fatal("the fabricated quote reached the answer")
				}
			}
		}
	})
}
