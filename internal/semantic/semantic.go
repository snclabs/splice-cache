// Package semantic nominates stored results whose wording resembles a new
// request. It never decides reuse on its own; see package verify.
package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/snclabs/splice-cache/internal/canon"
)

// Embedder turns texts into vectors.
type Embedder interface {
	Model() string
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// Lexical is the built-in embedder: hashed character n-grams. It needs no
// model or network and recognises re-worded text that shares surface forms.
// It does not understand synonyms; an embedding service does that.
type Lexical struct{}

const lexicalDim = 384

// Model names the built-in embedding scheme.
func (Lexical) Model() string { return "splicecache-lexical-1" }

func fnv(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

// Embed implements Embedder.
func (Lexical) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, lexicalDim)
		add := func(feature string, w float32) {
			h := fnv(feature)
			sign := float32(1)
			if h>>63 == 1 {
				sign = -1
			}
			v[h%lexicalDim] += sign * w
		}
		rs := []rune(" " + canon.Fold(t) + " ")
		for n := 2; n <= 3; n++ {
			for j := 0; j+n <= len(rs); j++ {
				add(string(rs[j:j+n]), float32(n-1))
			}
		}
		for _, w := range strings.Fields(string(rs)) {
			add("w:"+w, 2)
		}
		normalize(v)
		out[i] = v
	}
	return out, nil
}

func normalize(v []float32) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	inv := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
}

// Remote calls an embedding service that accepts {"model","input":[...]} and
// answers {"data":[{"embedding":[...]}]}.
type Remote struct {
	URL    string
	Name   string
	Key    string
	Client *http.Client
}

// Model names the configured embedding model.
func (r *Remote) Model() string { return r.Name }

// Embed implements Embedder.
func (r *Remote) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	body, _ := json.Marshal(map[string]any{"model": r.Name, "input": texts})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if r.Key != "" {
		req.Header.Set("Authorization", "Bearer "+r.Key)
	}
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("embedding service answered %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("embedding service: %w", err)
	}
	if len(parsed.Data) != len(texts) {
		return nil, fmt.Errorf("embedding service returned %d vectors for %d texts", len(parsed.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	for i, d := range parsed.Data {
		idx := d.Index
		if idx < 0 || idx >= len(texts) || out[idx] != nil {
			idx = i
		}
		if len(d.Embedding) == 0 {
			return nil, fmt.Errorf("embedding service returned an empty vector")
		}
		normalize(d.Embedding)
		out[idx] = d.Embedding
	}
	return out, nil
}

// Hit is one nominated candidate.
type Hit struct {
	Key   string
	Text  string
	Score float64
}

type item struct {
	key     string
	text    string
	vec     []float32
	expires int64
}

type partition struct{ items []item }

// Index holds vectors partitioned by scope and by everything else that must
// match exactly (operation, source revision). A search therefore never looks
// outside the caller's scope and never walks the whole store.
type Index struct {
	mu      sync.RWMutex
	parts   map[string]*partition
	maxPart int
}

// NewIndex returns an empty index. maxPart bounds one partition.
func NewIndex(maxPart int) *Index {
	if maxPart <= 0 {
		maxPart = 20000
	}
	return &Index{parts: map[string]*partition{}, maxPart: maxPart}
}

// Partition names the partition of a scope and exact-match binding.
func Partition(scope, binding string) string { return scope + "|" + binding }

// Add inserts or replaces a vector.
func (ix *Index) Add(part, key, text string, vec []float32, expiresMs int64) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	p := ix.parts[part]
	if p == nil {
		p = &partition{}
		ix.parts[part] = p
	}
	for i := range p.items {
		if p.items[i].key == key {
			p.items[i] = item{key, text, vec, expiresMs}
			return
		}
	}
	if len(p.items) >= ix.maxPart {
		p.items = p.items[len(p.items)/10+1:]
	}
	p.items = append(p.items, item{key, text, vec, expiresMs})
}

// Search returns the k most similar unexpired items at or above min.
func (ix *Index) Search(part string, q []float32, k int, min float64, nowMs int64) []Hit {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	p := ix.parts[part]
	if p == nil {
		return nil
	}
	var hits []Hit
	for i := range p.items {
		it := &p.items[i]
		if it.expires <= nowMs || len(it.vec) != len(q) {
			continue
		}
		var dot float64
		for j, x := range it.vec {
			dot += float64(x) * float64(q[j])
		}
		if dot >= min {
			hits = append(hits, Hit{it.key, it.text, dot})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits
}

// Remove drops one key from a partition.
func (ix *Index) Remove(part, key string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	p := ix.parts[part]
	if p == nil {
		return
	}
	for i := range p.items {
		if p.items[i].key == key {
			p.items = append(p.items[:i], p.items[i+1:]...)
			return
		}
	}
}

// ReplaceScope swaps every partition of a scope for a rebuilt set in one step,
// so searches see either the old index or the new one, never a mix.
func (ix *Index) ReplaceScope(scope string, rebuilt *Index) int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	prefix := scope + "|"
	for k := range ix.parts {
		if strings.HasPrefix(k, prefix) {
			delete(ix.parts, k)
		}
	}
	n := 0
	for k, p := range rebuilt.parts {
		if strings.HasPrefix(k, prefix) {
			ix.parts[k] = p
			n += len(p.items)
		}
	}
	return n
}

// DropScope removes every partition of a scope.
func (ix *Index) DropScope(scope string) { ix.ReplaceScope(scope, NewIndex(1)) }

// Count returns the number of vectors held for a scope ("" for all).
func (ix *Index) Count(scope string) int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	n := 0
	for k, p := range ix.parts {
		if scope == "" || strings.HasPrefix(k, scope+"|") {
			n += len(p.items)
		}
	}
	return n
}
