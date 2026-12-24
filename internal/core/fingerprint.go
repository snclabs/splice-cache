package core

import (
	"sort"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/engine"
)

// Request layouts: the fixed text model requests are built from around the
// prompts. They change what the model sees as much as the prompts do.
const (
	evidenceLayout = "Document:\n<doc>|Topic: <topic>|json"
	answerLayout   = "Context:\n<doc>|<question>"
	synthLayout    = "Question: <q>\nFindings:\n<n>. <sub> -> <text>"
)

// generationPrompts are the instructions behind every stored model result,
// by operation. The planning prompt is not here: a plan is validated against
// the question and its results are keyed by the plan's arguments, so a
// different planning prompt cannot change what a key stands for.
func generationPrompts() map[string]string {
	return map[string]string{
		"doc_evidence": evidencePrompt + "\x00" + evidenceLayout,
		"llm_answer":   answerPrompt + "\x00" + answerLayout,
		"synthesize":   synthesisPrompt + "\x00" + synthLayout,
	}
}

// genFingerprint is the identity of how model results are generated, for one
// configuration. It replaces the hand-maintained prompt revision in keys:
// the label an operator sets (inference.prompt_revision) is kept as its
// readable prefix, and a digest of everything else that shapes the output
// follows it, so a changed prompt or setting can no longer be forgotten.
type genFingerprint struct {
	cfg   *config.Config
	id    string
	parts map[string]string
}

// promptIdentity returns the generation fingerprint for cfg. It is derived
// once per configuration and engine.
func (s *Service) promptIdentity(cfg *config.Config) string {
	return s.generationFingerprint(cfg).id
}

func (s *Service) generationFingerprint(cfg *config.Config) *genFingerprint {
	if f := s.genFP.Load(); f != nil && f.cfg == cfg {
		return f
	}
	parts := map[string]string{}
	for op, text := range generationPrompts() {
		parts["prompt/"+op] = canon.Hex(text)[:12]
	}
	parts["max_tokens"] = canon.Hex(int64(cfg.Inference.MaxTokens))[:12]
	var settings map[string]any
	if c, ok := s.Engine.(engine.Configured); ok && s.Engine != nil {
		settings = c.GenerationSettings()
	} else if s.Engine != nil {
		settings = map[string]any{"kind": s.Engine.Name(), "model": s.Engine.Model(), "temperature": int64(engine.Temperature)}
	}
	parts["engine"] = canon.Hex(settings)[:12]

	names := make([]string, 0, len(parts))
	for k := range parts {
		names = append(names, k)
	}
	sort.Strings(names)
	all := make([]any, 0, 2*len(names))
	for _, k := range names {
		all = append(all, k, parts[k])
	}
	label := cfg.Inference.PromptRevision
	f := &genFingerprint{cfg: cfg, parts: parts, id: label + "+" + canon.Hex(all)[:12]}
	s.genFP.Store(f)
	return f
}

// fingerprintInfo describes the fingerprint for `info`: the label, the
// identity used in keys, and a digest per component so an operator can see
// which one moved.
func (s *Service) fingerprintInfo(cfg *config.Config) map[string]any {
	f := s.generationFingerprint(cfg)
	parts := map[string]any{}
	for k, v := range f.parts {
		parts[k] = v
	}
	return map[string]any{"prompt_revision": cfg.Inference.PromptRevision, "generation_fingerprint": f.id, "components": parts}
}
