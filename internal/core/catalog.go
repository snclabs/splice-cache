package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"time"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/planner"
	"github.com/snclabs/splice-cache/internal/source"
)

// catalogState is one loaded catalog with the lexicon read from it. It is
// replaced as a whole, so a request always plans and computes against one
// consistent catalog.
type catalogState struct {
	cat    *source.Catalog
	lex    *planner.Lexicon
	vocab  string // fingerprint of what questions can name
	loaded time.Time
}

// catalogFile is what the watcher last read from the catalog file, whether
// or not it could be put in force, and the digest of the file in force.
type catalogFile struct {
	sha256  string // the file last read
	size    int64
	mtime   time.Time
	at      time.Time
	inForce string // the file the catalog in force was read from
}

func newCatalogState(c *source.Catalog, at time.Time) *catalogState {
	return &catalogState{cat: c, lex: planner.NewLexicon(c), vocab: vocabularyOf(c), loaded: at}
}

// noteCatalogFile records the file just read; inForce is the digest of the
// file the catalog in force came from (unchanged when the read failed).
func (s *Service) noteCatalogFile(path, digest, inForce string) {
	f := &catalogFile{sha256: digest, at: time.Now(), inForce: inForce}
	if fi, err := os.Stat(path); err == nil {
		f.size, f.mtime = fi.Size(), fi.ModTime()
	}
	s.catFile.Store(f)
}

func (s *Service) catalogInForce() string {
	if f := s.catFile.Load(); f != nil {
		return f.inForce
	}
	return ""
}

// vocabularyOf fingerprints the names a question can resolve to. A change to
// it makes every memoized plan of the old catalog unusable.
func vocabularyOf(c *source.Catalog) string {
	names := func(list []source.Named) []any {
		out := make([]any, len(list))
		for i, n := range list {
			aliases := make([]any, len(n.Aliases))
			for k, a := range n.Aliases {
				aliases[k] = a
			}
			out[i] = []any{n.ID, n.Name, n.NameKo, aliases}
		}
		return out
	}
	return canon.Hex([]any{int64(c.LexiconVersion), c.Currency, names(c.Services), names(c.Regions), names(c.Docs)})[:24]
}

// Catalog returns the catalog in force.
func (s *Service) Catalog() *source.Catalog { return s.cat.Load().cat }

// Lexicon returns the lexicon of the catalog in force.
func (s *Service) Lexicon() *planner.Lexicon { return s.cat.Load().lex }

func (s *Service) catalogInfo() map[string]any {
	st := s.cat.Load()
	out := map[string]any{"version": st.cat.Version, "lexicon_version": st.lex.Version, "services": len(st.cat.Services),
		"regions": len(st.cat.Regions), "documents": len(st.cat.Docs), "vocabulary_digest": st.vocab}
	if f := s.catFile.Load(); f != nil {
		out["file_sha256"] = f.inForce
		out["file_checked_at"] = f.at.UTC().Format(time.RFC3339)
	}
	if !st.loaded.IsZero() {
		out["reloaded_at"] = st.loaded.UTC().Format(time.RFC3339)
	}
	return out
}

// CatalogChange reports what a reload found.
type CatalogChange struct {
	// Rows lists the sources whose content was added, removed or edited.
	Rows []string `json:"changed_sources"`
	// Vocabulary is true when names, aliases or the lexicon version changed;
	// memoized plans of the old catalog are then dropped.
	Vocabulary bool `json:"vocabulary_changed"`
	// Removed counts entries deleted because they were computed from an
	// edited row in a namespace where that row was in force.
	Removed int `json:"removed_entries"`
}

// ReloadCatalog puts next in force and cleans up what the change made
// obsolete.
//
// Correctness does not depend on the clean-up: keys carry the content
// digest of every source row they read, so results computed from an edited
// row stop being found the moment next is in force. The clean-up only frees
// their space, and only in namespaces where the catalog row was the one in
// force (a namespace that stored its own revision of the row is untouched).
func (s *Service) ReloadCatalog(ctx context.Context, next *source.Catalog) CatalogChange {
	prev := s.cat.Load()
	st := newCatalogState(next, time.Now())
	ch := CatalogChange{Rows: source.ChangedRows(prev.cat, next), Vocabulary: st.vocab != prev.vocab}
	if len(ch.Rows) == 0 && !ch.Vocabulary {
		// Nothing a computation reads or a question names changed (comments,
		// formatting): the catalog in force and every plan bound to it stay.
		s.Metrics.CatalogReloads.With(`outcome="unchanged"`).Add(1)
		return ch
	}
	s.cat.Store(st)
	s.scopes.Range(func(_, v any) bool {
		sc := v.(*scopeState)
		sc.view.Store(nil)
		if ch.Vocabulary {
			sc.mu.Lock()
			sc.plans = map[string]*compiled{}
			sc.mu.Unlock()
		}
		if len(ch.Rows) == 0 {
			return true
		}
		_, stored, err := s.Store.View(ctx, sc.id, ch.Rows)
		if err != nil {
			return true // the keys already exclude them; they expire on their own
		}
		var keys []string
		for i, id := range ch.Rows {
			if stored[i] != nil {
				continue // this namespace has its own revision of the row
			}
			k, err := s.computedFromOther(ctx, sc, id, next.Rows[id])
			if err == nil {
				keys = append(keys, k...)
			}
		}
		if len(keys) > 0 {
			ch.Removed += s.deleteKeys(ctx, sc, keys)
		}
		return true
	})
	s.Metrics.CatalogReloads.With(`outcome="changed"`).Add(1)
	s.Metrics.Removed.With(`cause="catalog_changed"`).Add(uint64(ch.Removed))
	if s.Audit != nil {
		s.Audit.Record("catalog.reload", "server", map[string]any{"changed_sources": len(ch.Rows),
			"vocabulary_changed": ch.Vocabulary, "removed_entries": ch.Removed})
	}
	if s.Log != nil {
		s.Log.Info("catalog reloaded", "changed_sources", len(ch.Rows), "vocabulary_changed", ch.Vocabulary, "removed_entries", ch.Removed)
	}
	return ch
}

// computedFromOther returns the results that read source id with content
// other than row's (row nil: the source was removed), and everything built on
// them. A result another server already computed from the new content is
// kept.
func (s *Service) computedFromOther(ctx context.Context, sc *scopeState, id string, row *source.Row) ([]string, error) {
	deps, err := s.Store.Dependents(ctx, sc.id, id, affectedCap)
	if err != nil || len(deps) == 0 {
		return nil, err
	}
	ents, err := s.Store.Get(ctx, sc.id, deps)
	if err != nil {
		return nil, err
	}
	var stale []string
	for k, e := range ents {
		if e == nil {
			continue
		}
		for _, ref := range e.Sources {
			if ref.ID == id && (row == nil || ref.Rev != row.Rev || ref.Digest != row.Digest()) {
				stale = append(stale, deps[k])
				break
			}
		}
	}
	keys, _, err := s.withConsumers(ctx, sc, stale)
	return keys, err
}

// CheckCatalogFile reads the catalog file and, if its content differs from
// the catalog in force, puts it in force. A file that cannot be read or
// parsed leaves the catalog in force unchanged and marks the catalog
// dependency degraded until a good file is found.
func (s *Service) CheckCatalogFile(ctx context.Context, path string) (*CatalogChange, error) {
	if fi, err := os.Stat(path); err == nil {
		if f := s.catFile.Load(); f != nil && f.size == fi.Size() && f.mtime.Equal(fi.ModTime()) {
			return nil, nil // same size and time as the file already read
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		s.catalogFailed(err)
		return nil, err
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	inForce := s.catalogInForce()
	if f := s.catFile.Load(); f != nil && f.sha256 == digest {
		s.noteCatalogFile(path, digest, inForce) // touched, not changed
		return nil, nil
	}
	if digest == inForce {
		// Back to the file the catalog in force came from (a broken edit was
		// reverted): nothing to load, and nothing is degraded any more.
		s.noteCatalogFile(path, digest, inForce)
		s.clearDegraded("catalog")
		return nil, nil
	}
	next, err := source.Parse(raw)
	if err != nil {
		// Remember the broken file so it is reported once, not at every check.
		s.noteCatalogFile(path, digest, inForce)
		s.catalogFailed(err)
		return nil, err
	}
	s.clearDegraded("catalog")
	ch := s.ReloadCatalog(ctx, next)
	s.noteCatalogFile(path, digest, digest)
	return &ch, nil
}

func (s *Service) catalogFailed(err error) {
	s.Metrics.CatalogReloads.With(`outcome="error"`).Add(1)
	if _, already := s.degraded.Load("catalog"); !already && s.Log != nil {
		s.Log.Warn("catalog file not reloaded; the catalog in force is kept", "error", err.Error())
	}
	s.markDegraded("catalog", err)
}

// WatchCatalog checks the catalog file every interval until ctx ends. The
// first check only records the file the server started with.
func (s *Service) WatchCatalog(ctx context.Context, path string, every time.Duration) {
	if s.catFile.Load() == nil {
		if raw, err := os.ReadFile(path); err == nil {
			sum := sha256.Sum256(raw)
			d := hex.EncodeToString(sum[:])
			s.noteCatalogFile(path, d, d)
		}
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = s.CheckCatalogFile(ctx, path)
		}
	}
}
