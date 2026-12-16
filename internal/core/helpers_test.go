package core

import (
	"context"
	"encoding/json"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
)

type testEnv struct {
	*Service
	t     *testing.T
	admin *Principal
	user  *Principal
}

func newEnv(t *testing.T, mutate func(*config.Config), st store.Store, eng engine.Engine) *testEnv {
	t.Helper()
	cfg := config.Defaults(config.ModeDemo)
	cfg.Observability.SlowlogMs = 0
	if mutate != nil {
		mutate(&cfg)
	}
	if st == nil {
		st = store.NewMemory()
	}
	s := New(Options{Config: &cfg, Store: st, Catalog: source.Demo(), Secret: []byte("test-secret-0123456789abcdef"),
		Embedder: semantic.Lexical{}, Engine: eng, TierSize: 1 << 20})
	return &testEnv{Service: s, t: t,
		admin: &Principal{ID: "admin", Role: RoleAdmin, Tenant: "acme", Group: "ops", Namespaces: []string{"*"}},
		user:  &Principal{ID: "user", Role: RoleReader, Tenant: "acme", Group: "ops", Namespaces: []string{"demo"}},
	}
}

func (e *testEnv) ask(q string) *Response {
	e.t.Helper()
	resp, err := e.Ask(context.Background(), e.user, &AskRequest{Query: q, Namespace: "demo", Explain: true}, "test", nil)
	if err != nil {
		e.t.Fatalf("%s\n  -> %v (%s)", q, err, err.Question)
	}
	return resp
}

func (e *testEnv) askWith(p *Principal, req AskRequest) (*Response, *Error) {
	if req.Namespace == "" {
		req.Namespace = "demo"
	}
	req.Explain = true
	return e.Ask(context.Background(), p, &req, "test", nil)
}

// executions returns how often the real cost function ran for a service.
func (e *testEnv) executions(p *Principal, ns, label string) uint64 {
	sc, err := e.scopeOf(p, ns)
	if err != nil {
		e.t.Fatal(err)
	}
	if c, ok := sc.execs.Load("service_cost/" + label); ok {
		return c.(*atomic.Uint64).Load()
	}
	return 0
}

func amount(t *testing.T, r *Response, field string) int64 {
	t.Helper()
	switch v := r.Data[field].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	}
	t.Fatalf("data[%q] missing in %v", field, r.Data)
	return 0
}

// jsonEqualIgnoringIDs checks that the fast encoding decodes to the same
// document as the regular one.
func jsonEqualIgnoringIDs(t *testing.T, fast []byte, r *Response) bool {
	t.Helper()
	slow, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var a, b map[string]any
	if json.Unmarshal(fast, &a) != nil || json.Unmarshal(slow, &b) != nil {
		return false
	}
	// The regular encoding of a reused answer reports the work of this request.
	delete(a, "work")
	delete(b, "work")
	return reflect.DeepEqual(a, b)
}
