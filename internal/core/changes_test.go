package core

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
)

const (
	qSeoulAlpha = "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
	qSeoulBeta  = "서울에서 Beta 한 대를 100시간 쓰면 얼마야?"
)

func editedDemo(t *testing.T, old, new string) []byte {
	t.Helper()
	raw := source.DemoYAML()
	if !bytes.Contains(raw, []byte(old)) {
		t.Fatalf("demo catalog does not contain %q", old)
	}
	return bytes.Replace(raw, []byte(old), []byte(new), 1)
}

func writeFile(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A catalog file edited while the server runs is detected and put in force:
// the edited row's results are recomputed, every other result is still
// reused.
func TestCatalogFileEditIsDetected(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	writeFile(t, path, source.DemoYAML())
	if ch, err := e.CheckCatalogFile(context.Background(), path); err != nil || ch == nil || len(ch.Rows) != 0 || ch.Vocabulary {
		t.Fatalf("the same catalog reported a change: %+v %v", ch, err)
	}
	if got := amount(t, e.ask(qSeoulAlpha), "amount"); got != 10000 {
		t.Fatalf("alpha=%d", got)
	}
	e.ask(qSeoulBeta)
	if ch, _ := e.CheckCatalogFile(context.Background(), path); ch != nil {
		t.Fatalf("an untouched file was read again: %+v", ch)
	}

	writeFile(t, path, editedDemo(t, "{region: seoul, service: alpha, unit_price: 100", "{region: seoul, service: alpha, unit_price: 150"))
	ch, err := e.CheckCatalogFile(context.Background(), path)
	if err != nil || ch == nil {
		t.Fatalf("edit not detected: %v", err)
	}
	if len(ch.Rows) != 1 || ch.Rows[0] != "price/seoul/alpha" || ch.Vocabulary {
		t.Fatalf("changed rows %v vocabulary %v, want only price/seoul/alpha", ch.Rows, ch.Vocabulary)
	}
	if ch.Removed < 1 {
		t.Fatalf("the result computed from the old row was not removed: %+v", ch)
	}
	if got := amount(t, e.ask(qSeoulAlpha), "amount"); got != 15000 {
		t.Fatalf("after the edit alpha=%d, want 15000", got)
	}
	if n := e.executions(e.user, "demo", "Alpha"); n != 2 {
		t.Fatalf("alpha computed %d times, want 2", n)
	}
	r := e.ask(qSeoulBeta)
	if n := e.executions(e.user, "demo", "Beta"); n != 1 || r.Nodes[0].Action != "reuse" {
		t.Fatalf("an unedited row was recomputed (%d runs, %s)", n, r.Nodes[0].Action)
	}
	if info := e.catalogInfo(); info["file_sha256"] == nil || info["reloaded_at"] == nil {
		t.Fatalf("info does not report the reload: %v", info)
	}
}

// A namespace that stored its own revision of a row keeps it, and its
// results, when the catalog row underneath changes.
func TestCatalogEditLeavesStoredRevisionsAlone(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	writeFile(t, path, source.DemoYAML())
	_, _ = e.CheckCatalogFile(context.Background(), path)
	e.setPrice("seoul", "alpha", 120) // revision 2, stored in the namespace
	if got := amount(t, e.ask(qSeoulAlpha), "amount"); got != 12000 {
		t.Fatalf("alpha=%d", got)
	}
	writeFile(t, path, editedDemo(t, "{region: seoul, service: alpha, unit_price: 100", "{region: seoul, service: alpha, unit_price: 150"))
	ch, _ := e.CheckCatalogFile(context.Background(), path)
	if ch == nil || ch.Removed != 0 {
		t.Fatalf("a result of the stored revision was removed: %+v", ch)
	}
	r := e.ask(qSeoulAlpha)
	if got := amount(t, r, "amount"); got != 12000 || r.Nodes[0].Action != "reuse" {
		t.Fatalf("alpha=%d (%s), want the stored revision's 12000, reused", got, r.Nodes[0].Action)
	}
}

// New names in the catalog are understood without a restart, and plans
// memoized under the old names are not used any more.
func TestCatalogVocabularyChange(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	writeFile(t, path, source.DemoYAML())
	_, _ = e.CheckCatalogFile(context.Background(), path)
	q := "서울에서 Orion 한 대를 100시간 쓰면 얼마야?"
	if _, err := e.askWith(e.user, AskRequest{Query: q}); err == nil {
		t.Fatal("an unknown service was answered")
	}
	e.ask(qSeoulAlpha)
	writeFile(t, path, editedDemo(t, "aliases: [alpha, 알파]", "aliases: [alpha, 알파, orion]"))
	ch, _ := e.CheckCatalogFile(context.Background(), path)
	if ch == nil || !ch.Vocabulary || len(ch.Rows) != 0 {
		t.Fatalf("vocabulary change not reported: %+v", ch)
	}
	if got := amount(t, e.ask(q), "amount"); got != 10000 {
		t.Fatalf("new alias answered %d, want 10000", got)
	}
	// Planned again under the new catalog, the old question still reuses the
	// stored result: the result depends on the row, not on the vocabulary.
	r := e.ask(qSeoulAlpha)
	if r.Nodes[0].Action != "reuse" || e.executions(e.user, "demo", "Alpha") != 1 {
		t.Fatalf("alpha recomputed after a vocabulary-only change: %s", r.Nodes[0].Action)
	}
}

// A catalog file that cannot be parsed leaves the catalog in force and is
// reported until a good file replaces it.
func TestBrokenCatalogFileKeepsCatalogInForce(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	writeFile(t, path, source.DemoYAML())
	_, _ = e.CheckCatalogFile(context.Background(), path)
	writeFile(t, path, []byte("prices:\n  - {region: nowhere, service: alpha, unit_price: 1}\n"))
	if _, err := e.CheckCatalogFile(context.Background(), path); err == nil {
		t.Fatal("a broken catalog was accepted")
	}
	if _, degraded := e.Degraded()["catalog"]; !degraded {
		t.Fatal("a broken catalog file is not reported")
	}
	if got := amount(t, e.ask(qSeoulAlpha), "amount"); got != 10000 {
		t.Fatalf("alpha=%d with the previous catalog in force", got)
	}
	writeFile(t, path, editedDemo(t, "{region: seoul, service: alpha, unit_price: 100", "{region: seoul, service: alpha, unit_price: 110"))
	if ch, err := e.CheckCatalogFile(context.Background(), path); err != nil || ch == nil {
		t.Fatalf("repaired catalog not loaded: %v", err)
	}
	if _, degraded := e.Degraded()["catalog"]; degraded {
		t.Fatal("still degraded after a good file")
	}
	if got := amount(t, e.ask(qSeoulAlpha), "amount"); got != 11000 {
		t.Fatalf("alpha=%d, want 11000", got)
	}
}

// Reverting a broken edit to the file in force clears the report, and one
// broken file is reported once, not at every check.
func TestRevertedCatalogFileClearsDegraded(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	path := filepath.Join(t.TempDir(), "catalog.yaml")
	good := source.DemoYAML()
	writeFile(t, path, good)
	_, _ = e.CheckCatalogFile(context.Background(), path)
	writeFile(t, path, []byte("prices: [ {region: nowhere"))
	for i := 0; i < 3; i++ {
		_, _ = e.CheckCatalogFile(context.Background(), path)
	}
	if n := e.Metrics.CatalogReloads.With(`outcome="error"`).Load(); n != 1 {
		t.Fatalf("one broken file counted %d times", n)
	}
	writeFile(t, path, good)
	if ch, err := e.CheckCatalogFile(context.Background(), path); err != nil || ch != nil {
		t.Fatalf("reverting to the file in force reported %+v %v", ch, err)
	}
	if _, degraded := e.Degraded()["catalog"]; degraded {
		t.Fatal("still degraded after reverting to the file in force")
	}
}

// A server restarted with an edited catalog in front of a store that
// outlived it must not serve results of the old content. The row keeps
// revision 1, so only its content digest tells the two apart.
func TestRestartWithEditedCatalogDoesNotReuse(t *testing.T) {
	st := store.NewMemory()
	first := newEnv(t, nil, st, nil)
	if got := amount(t, first.ask(qSeoulAlpha), "amount"); got != 10000 {
		t.Fatalf("alpha=%d", got)
	}
	edited, err := source.Parse(editedDemo(t, "{region: seoul, service: alpha, unit_price: 100", "{region: seoul, service: alpha, unit_price: 170"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults(config.ModeDemo)
	second := &testEnv{Service: New(Options{Config: &cfg, Store: st, Catalog: edited, Secret: []byte("test-secret-0123456789abcdef"),
		Embedder: semantic.Lexical{}, TierSize: 1 << 20}), t: t, admin: first.admin, user: first.user}
	r := second.ask(qSeoulAlpha)
	if got := amount(t, r, "amount"); got != 17000 || r.Nodes[0].Action == "reuse" {
		t.Fatalf("restarted server answered %d (%s), want 17000 computed", got, r.Nodes[0].Action)
	}
	// The row the restart did not touch is still shared.
	first.ask(qSeoulBeta)
	if r := second.ask(qSeoulBeta); r.Nodes[0].Action != "reuse" {
		t.Fatalf("an unchanged row was not reused across the restart: %s", r.Nodes[0].Action)
	}
}

// Writing a source with the content it already holds changes nothing: same
// revision, every result kept. Only a real change invalidates.
func TestUnchangedSourceWriteKeepsResults(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.ask(qSeoulAlpha)
	same := []byte(`{ "billing_minutes": 1, "currency": "KRW", "unit_price": 100 }`)
	out, err := e.SetSource(context.Background(), e.admin, "demo", "price/seoul/alpha", same)
	if err != nil {
		t.Fatal(err)
	}
	if out["unchanged"] != true || out["revision"] != int64(1) || out["removed_entries"] != 0 {
		t.Fatalf("unchanged write reported %v", out)
	}
	r := e.ask(qSeoulAlpha)
	if r.Nodes[0].Action != "reuse" || e.executions(e.user, "demo", "Alpha") != 1 {
		t.Fatalf("an unchanged write invalidated the result (%s)", r.Nodes[0].Action)
	}
	e.setPrice("seoul", "alpha", 101)
	if got := amount(t, e.ask(qSeoulAlpha), "amount"); got != 10100 || e.executions(e.user, "demo", "Alpha") != 2 {
		t.Fatalf("a real change was not applied: %d", got)
	}
	if n := e.Metrics.SourceWrites.With(`outcome="unchanged"`).Load(); n != 1 {
		t.Fatalf("unchanged writes counted %d", n)
	}
}

// The same two cases against a real store server, which outlives the
// process: a new process with an edited catalog computes again, and a
// running process that reloads the catalog removes the obsolete entries
// from the shared store.
func TestRemoteStoreCatalogEdit(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	first := remoteEnv(t, p, nil)
	if got := amount(t, first.ask(qSeoulAlpha), "amount"); got != 10000 {
		t.Fatalf("alpha=%d", got)
	}
	first.ask(qSeoulBeta)
	edited, err := source.Parse(editedDemo(t, "{region: seoul, service: alpha, unit_price: 100", "{region: seoul, service: alpha, unit_price: 170"))
	if err != nil {
		t.Fatal(err)
	}

	restarted := remoteEnv(t, p, nil) // a new process that knows no scope yet
	restarted.ReloadCatalog(context.Background(), edited)
	r := restarted.ask(qSeoulAlpha)
	if got := amount(t, r, "amount"); got != 17000 || r.Nodes[0].Action != "compute" {
		t.Fatalf("restarted process answered %d (%s), want 17000 computed", got, r.Nodes[0].Action)
	}
	if r := restarted.ask(qSeoulBeta); r.Nodes[0].Action != "reuse" {
		t.Fatalf("an unchanged row was not reused from the shared store: %s", r.Nodes[0].Action)
	}

	ch := first.ReloadCatalog(context.Background(), edited)
	if len(ch.Rows) != 1 || ch.Removed < 1 {
		t.Fatalf("the running process did not clean up the shared store: %+v", ch)
	}
	if r := first.ask(qSeoulAlpha); amount(t, r, "amount") != 17000 || r.Nodes[0].Action != "reuse" {
		t.Fatalf("after the reload: %d (%s), want the 17000 the other process stored", amount(t, r, "amount"), r.Nodes[0].Action)
	}
}
