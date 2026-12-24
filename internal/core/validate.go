package core

import (
	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
	"github.com/snclabs/splice-cache/internal/version"
)

// Stages a result found by similarity passes before it is reused. Each stage
// looks at something the previous ones cannot see:
//
//  1. similarity  - the index nominates candidates in the partition of the
//     request's binding, at or above semantic.min_similarity;
//  2. conditions  - the condition signature of the candidate's wording equals
//     the request's (numbers, negation, aspect, subject, time, direction,
//     content words), when semantic.require_condition_check is on;
//  3. context     - the stored entry itself, not the index, records the same
//     operation, schema, arguments, source rows (revision and content
//     digest), model build, generation fingerprint and context document
//     as the request. The index is derived and may be stale; the entry is
//     what would be returned;
//  4. content     - the stored value still has the digest it was published
//     with and still passes the operation's result checks against the
//     source rows read for this request (for evidence: every quote is in
//     the document revision in force).
//
// A candidate failing a stage is recorded with the stage's reason and the
// next candidate is tried; the request computes if none passes.
const (
	stageSimilarity = "similarity"
	stageConditions = "conditions"
	stageContext    = "context"
	stageContent    = "content"
)

// contextMismatch returns why entry e does not stand for node i in this
// request's context, or "" when it does.
func (r *run) contextMismatch(i int, e *store.Entry) string {
	cn := &r.c.nodes[i]
	switch {
	case e.Op != cn.op.Name || e.OpVersion != cn.op.Version:
		return "context_operation"
	case e.SchemaVersion != version.DataSchema:
		return "context_schema"
	case canon.Hex(plainArgs(e.Args)) != canon.Hex(plainArgs(cn.n.Args)):
		return "context_arguments"
	case !sameSources(e.Sources, r.sourceRefs(cn)):
		return "context_sources"
	}
	if r.s.modelBound(cn.op) && (e.Model != r.modelRev || e.Prompt != r.s.promptIdentity(r.cfg)) {
		return "context_model"
	}
	want := ""
	if cn.op.Name == "llm_answer" {
		want = canon.Fold(r.req.ContextRef)
	}
	if e.Context != want {
		return "context_document"
	}
	return ""
}

// contentMismatch returns why the stored value of e may not be served for
// node i, or "" when it may.
func (r *run) contentMismatch(i int, e *store.Entry) string {
	if e.Value.Digest() != e.ValueDigest {
		return "content_digest"
	}
	cn := &r.c.nodes[i]
	var row *source.Row
	if len(cn.src) > 0 {
		row = r.rows[cn.src[0]]
	}
	if checkValue(cn.op, &e.Value, row) != nil {
		return "content_invalid"
	}
	return ""
}

// plainArgs drops the free text of a node: wording is compared by the
// condition stage, every other argument must be equal.
func plainArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		if k != "topic" && k != "question" {
			out[k] = v
		}
	}
	return out
}

func sameSources(a, b []store.SourceRef) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if a[k] != b[k] {
			return false
		}
	}
	return true
}
