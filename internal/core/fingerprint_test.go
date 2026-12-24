package core

import (
	"strings"
	"testing"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
)

func withEngine(c *config.Config) { c.Inference.Engine = "vllm" }

func engineEnv(t *testing.T, st store.Store, eng *scriptedEngine, mutate func(*config.Config)) *testEnv {
	t.Helper()
	cfg := config.Defaults(config.ModeDemo)
	cfg.Observability.SlowlogMs = 0
	withEngine(&cfg)
	if mutate != nil {
		mutate(&cfg)
	}
	return &testEnv{Service: New(Options{Config: &cfg, Store: st, Catalog: source.Demo(), Secret: []byte("test-secret-0123456789abcdef"),
		Embedder: semantic.Lexical{}, Engine: eng, TierSize: 1 << 20}), t: t,
		admin: &Principal{ID: "admin", Role: RoleAdmin, Tenant: "acme", Group: "ops", Namespaces: []string{"*"}},
		user:  &Principal{ID: "user", Role: RoleReader, Tenant: "acme", Group: "ops", Namespaces: []string{"demo"}},
	}
}

// The fingerprint is stable for one configuration, keeps the operator's label
// readable, and moves when a generation setting moves even though the label
// did not.
func TestGenerationFingerprint(t *testing.T) {
	eng := newScripted(func(r engine.Request) string { return "ok" })
	e := engineEnv(t, store.NewMemory(), eng, nil)
	cfg := e.Config()
	a := e.promptIdentity(cfg)
	if !strings.HasPrefix(a, cfg.Inference.PromptRevision+"+") || len(a) != len(cfg.Inference.PromptRevision)+13 {
		t.Fatalf("fingerprint %q does not start with the label", a)
	}
	same := *cfg
	if e.promptIdentity(&same) != a {
		t.Fatal("an identical configuration gave another fingerprint")
	}
	more := *cfg
	more.Inference.MaxTokens++
	if e.promptIdentity(&more) == a {
		t.Fatal("max_tokens is not part of the fingerprint")
	}
	relabel := *cfg
	relabel.Inference.PromptRevision = "p2"
	if b := e.promptIdentity(&relabel); b == a || !strings.HasPrefix(b, "p2+") {
		t.Fatalf("the label is not part of the fingerprint: %q", b)
	}
	info := e.fingerprintInfo(cfg)
	parts := info["components"].(map[string]any)
	for _, k := range []string{"prompt/doc_evidence", "prompt/llm_answer", "prompt/synthesize", "max_tokens", "engine"} {
		if parts[k] == nil {
			t.Errorf("component %s missing from %v", k, parts)
		}
	}
	other := engineEnv(t, store.NewMemory(), newScripted(func(engine.Request) string { return "ok" }), nil)
	if other.promptIdentity(other.Config()) != a {
		t.Fatal("two servers with the same configuration disagree on the fingerprint")
	}
}

// Changing a generation setting without touching prompt_revision used to
// reuse answers generated under the old setting. Now the server restarted
// with the new setting computes again; one restarted with the same settings
// still reuses.
func TestChangedGenerationSettingIsNotReused(t *testing.T) {
	st := store.NewMemory()
	eng := newScripted(func(r engine.Request) string { return "answer to: " + r.Question })
	first := engineEnv(t, st, eng, nil)
	q := "What is a lease?"
	if r := first.ask(q); r.Work.LLMCalls != 1 {
		t.Fatalf("first: %+v", r.Work)
	}
	same := engineEnv(t, st, eng, nil)
	if r := same.ask(q); r.Work.LLMCalls != 0 || r.Cache.Status != "full" {
		t.Fatalf("a restart with identical settings did not reuse: %+v %+v", r.Work, r.Cache)
	}
	longer := engineEnv(t, st, eng, func(c *config.Config) { c.Inference.MaxTokens = 2048 })
	r := longer.ask(q)
	if r.Work.LLMCalls != 1 {
		t.Fatalf("an answer generated with another max_tokens was reused: %+v %+v", r.Work, r.Cache)
	}
	// The setting also changes in place, by configuration reload.
	cfg := *same.Config()
	cfg.Inference.MaxTokens = 4096
	same.SetConfig(&cfg)
	if r := same.ask(q); r.Work.LLMCalls != 1 {
		t.Fatalf("a reloaded max_tokens reused the old answer: %+v", r.Work)
	}
	if got := same.Info(same.admin)["inference"].(map[string]any)["generation_fingerprint"]; got != same.promptIdentity(&cfg) {
		t.Fatalf("info reports fingerprint %v", got)
	}
}
