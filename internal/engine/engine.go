// Package engine is the contract between SpliceCache and a model engine, and
// an adapter for engines that speak the chat-completions wire format. The
// planner, verifier and assembler above it never depend on which engine runs.
package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/snclabs/splice-cache/internal/canon"
)

// Request is one generation. Stable material (instructions, shared documents)
// goes in System and Prefix so engines that reuse computed prompt prefixes
// see the same leading tokens; only Question varies.
type Request struct {
	System    string
	Prefix    string
	Question  string
	Salt      string // isolation boundary for engine-side prefix reuse
	MaxTokens int
	JSON      bool
}

// Result is the outcome of one generation. CachedTokens is meaningful only
// when CachedKnown is true: an engine that reports nothing is "unknown",
// never zero.
type Result struct {
	Text             string
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	CachedKnown      bool
	Duration         time.Duration
}

// Engine is what SpliceCache needs from a model engine.
type Engine interface {
	Name() string
	Model() string
	// Revision identifies the served model build; results bound to a model
	// are keyed by it.
	Revision(ctx context.Context) (string, error)
	Generate(ctx context.Context, r Request) (*Result, error)
	// PrefixCounters returns the engine-wide prefix reuse counters, if exposed.
	PrefixCounters(ctx context.Context) (hits, queries float64, ok bool, err error)
	// Isolates reports whether the engine accepts an isolation salt.
	Isolates() bool
}

// Temperature is the sampling temperature of every generation. It is part of
// the generation fingerprint: results generated under another value are not
// reused.
const Temperature = 0

// Configured is implemented by engines that can describe the settings their
// output depends on besides the prompt and the model build. The description
// is hashed into the generation fingerprint.
type Configured interface {
	GenerationSettings() map[string]any
}

// Chat talks to an engine over the chat-completions wire format.
type Chat struct {
	Kind       string // "vllm" or "openai"
	BaseURL    string
	ModelName  string
	Key        string
	MetricsURL string
	Client     *http.Client
}

// Name implements Engine.
func (c *Chat) Name() string { return c.Kind }

// Model implements Engine.
func (c *Chat) Model() string { return c.ModelName }

// GenerationSettings implements Configured.
func (c *Chat) GenerationSettings() map[string]any {
	return map[string]any{"wire": "chat-completions/1", "kind": c.Kind, "model": c.ModelName,
		"temperature": int64(Temperature), "prefix_join": "\n\n"}
}

// Isolates implements Engine.
func (c *Chat) Isolates() bool { return c.Kind == "vllm" }

func (c *Chat) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return http.DefaultClient
}

func (c *Chat) do(ctx context.Context, method, url string, body []byte) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("engine answered %d", resp.StatusCode)
	}
	return raw, nil
}

// Revision implements Engine.
func (c *Chat) Revision(ctx context.Context) (string, error) {
	raw, err := c.do(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/models", nil)
	if err != nil {
		return "", err
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return "", err
	}
	for _, m := range list.Data {
		if id, _ := m["id"].(string); id == c.ModelName {
			root, _ := m["root"].(string)
			created, _ := m["created"].(float64)
			return canon.Hex([]any{id, root, int64(created)})[:16], nil
		}
	}
	return "", fmt.Errorf("engine does not serve model %q", c.ModelName)
}

// Generate implements Engine.
func (c *Chat) Generate(ctx context.Context, r Request) (*Result, error) {
	system := r.System
	if r.Prefix != "" {
		system += "\n\n" + r.Prefix
	}
	body := map[string]any{
		"model": c.ModelName,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": r.Question},
		},
		"temperature": Temperature,
		"stream":      false,
	}
	if r.MaxTokens > 0 {
		body["max_tokens"] = r.MaxTokens
	}
	if r.JSON {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	if r.Salt != "" && c.Isolates() {
		body["cache_salt"] = r.Salt
	}
	payload, _ := json.Marshal(body)
	start := time.Now()
	raw, err := c.do(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/chat/completions", payload)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			Details          *struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("engine reply: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("engine reply has no choices")
	}
	res := &Result{
		Text:         strings.TrimSpace(parsed.Choices[0].Message.Content),
		PromptTokens: parsed.Usage.PromptTokens, CompletionTokens: parsed.Usage.CompletionTokens,
		Duration: time.Since(start),
	}
	if d := parsed.Usage.Details; d != nil && d.CachedTokens != nil {
		res.CachedTokens, res.CachedKnown = *d.CachedTokens, true
	}
	return res, nil
}

// PrefixCounters implements Engine by reading the engine's metrics page.
func (c *Chat) PrefixCounters(ctx context.Context) (float64, float64, bool, error) {
	url := c.MetricsURL
	if url == "" {
		if c.Kind != "vllm" {
			return 0, 0, false, nil
		}
		url = strings.TrimSuffix(strings.TrimRight(c.BaseURL, "/"), "/v1") + "/metrics"
	}
	raw, err := c.do(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, 0, false, err
	}
	var hits, queries float64
	var seenHits, seenQueries bool
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		sp := strings.LastIndexByte(line, ' ')
		if sp < 0 {
			continue
		}
		name := line[:sp]
		if b := strings.IndexByte(name, '{'); b >= 0 {
			name = name[:b]
		}
		name = strings.TrimSuffix(name, "_total")
		v, err := strconv.ParseFloat(line[sp+1:], 64)
		if err != nil {
			continue
		}
		switch name {
		case "vllm:prefix_cache_hits":
			hits += v
			seenHits = true
		case "vllm:prefix_cache_queries":
			queries += v
			seenQueries = true
		}
	}
	return hits, queries, seenHits && seenQueries, nil
}

// Salt derives the engine-side isolation key of a scope. It changes with the
// scope (and so with the permission generation) and with the model build, and
// it cannot be supplied or predicted by a client.
func Salt(secret []byte, scope, modelRevision, promptRevision string) string {
	return canon.MAC(secret, []any{"engine-salt", scope, modelRevision, promptRevision})[:32]
}
