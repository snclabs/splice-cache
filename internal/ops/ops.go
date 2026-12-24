// Package ops holds what an operator observes: metrics, windowed statistics,
// the slow-request log, the audit trail and the process log.
package ops

import (
	"encoding/json"
	"fmt"
	"io"
	"math/bits"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Histogram counts durations in buckets that double every two steps, which
// keeps percentile error under about 20% from one microsecond to an hour.
type Histogram struct {
	buckets [64]atomic.Uint64
	sumNs   atomic.Uint64
	count   atomic.Uint64
}

func bucketOf(d time.Duration) int {
	us := uint64(d / time.Microsecond)
	if us < 2 {
		return int(us)
	}
	top := bits.Len64(us) - 1
	i := 2*top + int((us>>(top-1))&1)
	if i > 63 {
		i = 63
	}
	return i
}

func bucketUpper(i int) time.Duration {
	if i < 2 {
		return time.Duration(i+1) * time.Microsecond
	}
	top := uint(i / 2)
	us := uint64(1) << top
	if i%2 == 1 {
		us += us / 2
	}
	return time.Duration(us+us/2) * time.Microsecond // midpoint-ish upper edge of the half step
}

// Observe records one duration.
func (h *Histogram) Observe(d time.Duration) {
	if d < 0 {
		d = 0
	}
	h.buckets[bucketOf(d)].Add(1)
	h.sumNs.Add(uint64(d))
	h.count.Add(1)
}

// Batch is the traffic of several requests gathered by one I/O thread and
// applied to the shared counters in one step.
type Batch struct {
	Requests, Eligible, Reused uint64
	SumNs                      uint64
	Hist                       [64]uint32
}

// Add records one request in the batch.
func (b *Batch) Add(d time.Duration, eligible, reused int) {
	b.Requests++
	b.Eligible += uint64(eligible)
	b.Reused += uint64(reused)
	b.SumNs += uint64(d)
	b.Hist[bucketOf(d)]++
}

// Merge adds a batch to the histogram.
func (h *Histogram) Merge(b *Batch) {
	for i, c := range b.Hist {
		if c != 0 {
			h.buckets[i].Add(uint64(c))
		}
	}
	h.sumNs.Add(b.SumNs)
	h.count.Add(b.Requests)
}

// Snapshot is a point-in-time copy of a histogram.
type Snapshot struct {
	Buckets [64]uint64
	SumNs   uint64
	Count   uint64
}

// Snapshot copies the histogram.
func (h *Histogram) Snapshot() Snapshot {
	var s Snapshot
	for i := range h.buckets {
		s.Buckets[i] = h.buckets[i].Load()
	}
	s.SumNs, s.Count = h.sumNs.Load(), h.count.Load()
	return s
}

// Add merges another snapshot into s.
func (s *Snapshot) Add(o Snapshot) {
	for i := range s.Buckets {
		s.Buckets[i] += o.Buckets[i]
	}
	s.SumNs += o.SumNs
	s.Count += o.Count
}

// Quantile returns the q-quantile in milliseconds, or -1 with no samples.
func (s *Snapshot) Quantile(q float64) float64 {
	if s.Count == 0 {
		return -1
	}
	target := uint64(q*float64(s.Count) + 0.5)
	if target < 1 {
		target = 1
	}
	var seen uint64
	for i, c := range s.Buckets {
		seen += c
		if seen >= target {
			return float64(bucketUpper(i)) / float64(time.Millisecond)
		}
	}
	return float64(bucketUpper(63)) / float64(time.Millisecond)
}

// CounterVec is a family of counters distinguished by a fixed label string.
// Labels are always drawn from small closed sets: never request ids, users,
// question text or keys.
type CounterVec struct {
	name, help string
	m          sync.Map
}

// With returns the counter for a rendered label set such as `status="full"`.
func (v *CounterVec) With(labels string) *atomic.Uint64 {
	if c, ok := v.m.Load(labels); ok {
		return c.(*atomic.Uint64)
	}
	c, _ := v.m.LoadOrStore(labels, new(atomic.Uint64))
	return c.(*atomic.Uint64)
}

// Values returns every label set and its count.
func (v *CounterVec) Values() map[string]uint64 {
	out := map[string]uint64{}
	v.m.Range(func(k, c any) bool {
		out[k.(string)] = c.(*atomic.Uint64).Load()
		return true
	})
	return out
}

// Metrics is the registry exposed at /metrics.
type Metrics struct {
	Requests       CounterVec
	Nodes          CounterVec
	ReuseRejected  CounterVec
	StoreErrors    CounterVec
	PublishRefused CounterVec
	Engine         CounterVec
	Removed        CounterVec
	AuthFailures   CounterVec
	Verified       CounterVec
	SourceWrites   CounterVec
	CatalogReloads CounterVec
	Duration       Histogram
	CachedTokens   atomic.Uint64
	PromptTokens   atomic.Uint64
	InFlight       atomic.Int64
	Queued         atomic.Int64
	gauges         sync.Map // name -> func() float64
	// RemovedExtra adds causes counted outside the vector (by the store).
	RemovedExtra func() map[string]uint64
	start        time.Time
}

// NewMetrics returns an empty registry.
func NewMetrics() *Metrics {
	return &Metrics{
		Requests:       CounterVec{name: "splicecache_requests_total", help: "Requests by interface and cache outcome."},
		Nodes:          CounterVec{name: "splicecache_nodes_total", help: "Plan nodes by how they were satisfied."},
		ReuseRejected:  CounterVec{name: "splicecache_reuse_rejected_total", help: "Reuse candidates rejected, by reason."},
		StoreErrors:    CounterVec{name: "splicecache_store_errors_total", help: "Store operations that failed, by operation."},
		PublishRefused: CounterVec{name: "splicecache_publish_refused_total", help: "Results not published because a condition no longer held."},
		Engine:         CounterVec{name: "splicecache_engine_calls_total", help: "Model and embedding calls by kind and outcome."},
		Removed:        CounterVec{name: "splicecache_entries_removed_total", help: "Entries removed, by cause."},
		AuthFailures:   CounterVec{name: "splicecache_auth_failures_total", help: "Rejected credentials, by interface."},
		Verified:       CounterVec{name: "splicecache_reuse_verified_total", help: "Reused results recomputed as a sample and compared, by outcome."},
		SourceWrites:   CounterVec{name: "splicecache_source_writes_total", help: "Source writes, by whether the content changed."},
		CatalogReloads: CounterVec{name: "splicecache_catalog_reloads_total", help: "Catalog file checks that found a change, by outcome."},
		start:          time.Now(),
	}
}

// Gauge registers a value read at scrape time.
func (m *Metrics) Gauge(name, help string, f func() float64) {
	m.gauges.Store(name, gauge{help, f})
}

type gauge struct {
	help string
	f    func() float64
}

// Write renders the registry in the Prometheus text exposition format.
func (m *Metrics) Write(w io.Writer) {
	vec := func(v *CounterVec) {
		vals := v.Values()
		if v == &m.Removed && m.RemovedExtra != nil {
			for k, n := range m.RemovedExtra() {
				vals[k] += n
			}
		}
		keys := make([]string, 0, len(vals))
		for k := range vals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", v.name, v.help, v.name)
		for _, k := range keys {
			if k == "" {
				fmt.Fprintf(w, "%s %d\n", v.name, vals[k])
			} else {
				fmt.Fprintf(w, "%s{%s} %d\n", v.name, k, vals[k])
			}
		}
	}
	for _, v := range []*CounterVec{&m.Requests, &m.Nodes, &m.ReuseRejected, &m.StoreErrors, &m.PublishRefused, &m.Engine, &m.Removed, &m.AuthFailures, &m.Verified, &m.SourceWrites, &m.CatalogReloads} {
		vec(v)
	}
	fmt.Fprintf(w, "# HELP splicecache_model_cached_tokens_total Prompt tokens the engine reported as reused.\n# TYPE splicecache_model_cached_tokens_total counter\nsplicecache_model_cached_tokens_total %d\n", m.CachedTokens.Load())
	fmt.Fprintf(w, "# HELP splicecache_model_prompt_tokens_total Prompt tokens sent to the engine.\n# TYPE splicecache_model_prompt_tokens_total counter\nsplicecache_model_prompt_tokens_total %d\n", m.PromptTokens.Load())

	s := m.Duration.Snapshot()
	fmt.Fprint(w, "# HELP splicecache_request_duration_seconds Request latency.\n# TYPE splicecache_request_duration_seconds histogram\n")
	var cum uint64
	for i := 0; i < 64; i++ {
		cum += s.Buckets[i]
		if i >= 8 && i <= 48 && i%2 == 1 {
			fmt.Fprintf(w, "splicecache_request_duration_seconds_bucket{le=\"%s\"} %d\n", strconv.FormatFloat(bucketUpper(i).Seconds(), 'g', 6, 64), cum)
		}
	}
	fmt.Fprintf(w, "splicecache_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", s.Count)
	fmt.Fprintf(w, "splicecache_request_duration_seconds_sum %g\nsplicecache_request_duration_seconds_count %d\n", float64(s.SumNs)/1e9, s.Count)

	fmt.Fprintf(w, "# TYPE splicecache_in_flight gauge\nsplicecache_in_flight %d\n# TYPE splicecache_queued gauge\nsplicecache_queued %d\n", m.InFlight.Load(), m.Queued.Load())
	fmt.Fprintf(w, "# TYPE splicecache_uptime_seconds gauge\nsplicecache_uptime_seconds %d\n", int64(time.Since(m.start).Seconds()))
	var names []string
	m.gauges.Range(func(k, _ any) bool { names = append(names, k.(string)); return true })
	sort.Strings(names)
	for _, n := range names {
		g, _ := m.gauges.Load(n)
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", n, g.(gauge).help, n, n, g.(gauge).f())
	}
}

const (
	windowStep    = 10 // seconds per bucket
	windowBuckets = 90 // fifteen minutes
)

type windowBucket struct {
	stamp    atomic.Int64
	requests atomic.Uint64
	errors   atomic.Uint64
	server   atomic.Uint64
	eligible atomic.Uint64
	reused   atomic.Uint64
	computed atomic.Uint64
	joined   atomic.Uint64
	hist     Histogram
}

func (b *windowBucket) reset() {
	b.requests.Store(0)
	b.errors.Store(0)
	b.server.Store(0)
	b.eligible.Store(0)
	b.reused.Store(0)
	b.computed.Store(0)
	b.joined.Store(0)
	for i := range b.hist.buckets {
		b.hist.buckets[i].Store(0)
	}
	b.hist.sumNs.Store(0)
	b.hist.count.Store(0)
}

// Window keeps the last fifteen minutes of traffic in ten-second buckets.
type Window struct {
	buckets [windowBuckets]windowBucket
	total   windowBucket
}

// Sample is one finished request.
type Sample struct {
	Duration                         time.Duration
	Failed                           bool // any refused or failed request
	ServerError                      bool // failed on the server's side (5xx)
	Eligible, Reused, Computed, Join int
}

// Record adds a finished request.
func (w *Window) Record(now time.Time, s Sample) {
	slot := now.Unix() / windowStep
	b := &w.buckets[slot%windowBuckets]
	if old := b.stamp.Load(); old != slot && b.stamp.CompareAndSwap(old, slot) {
		b.reset()
	}
	for _, t := range []*windowBucket{b, &w.total} {
		t.requests.Add(1)
		if s.Failed {
			t.errors.Add(1)
		}
		if s.ServerError {
			t.server.Add(1)
		}
		t.eligible.Add(uint64(s.Eligible))
		t.reused.Add(uint64(s.Reused))
		t.computed.Add(uint64(s.Computed))
		t.joined.Add(uint64(s.Join))
		t.hist.Observe(s.Duration)
	}
}

// RecordBatch adds the requests of a batch.
func (w *Window) RecordBatch(now time.Time, batch *Batch) {
	slot := now.Unix() / windowStep
	b := &w.buckets[slot%windowBuckets]
	if old := b.stamp.Load(); old != slot && b.stamp.CompareAndSwap(old, slot) {
		b.reset()
	}
	for _, t := range []*windowBucket{b, &w.total} {
		t.requests.Add(batch.Requests)
		t.eligible.Add(batch.Eligible)
		t.reused.Add(batch.Reused)
		t.hist.Merge(batch)
	}
}

// Summary describes a span of traffic. Ratios with a zero denominator are
// reported as null: "not computable" is not the same as zero.
type Summary struct {
	WindowS       int      `json:"window_s"`
	Requests      uint64   `json:"requests"`
	Errors        uint64   `json:"errors"` // every refused or failed request, as in the requests metric
	ErrorRate     *float64 `json:"error_rate"`
	ServerErrors  uint64   `json:"server_errors"` // the part of Errors that failed on the server's side (5xx)
	ServerRate    *float64 `json:"server_error_rate"`
	PerSecond     float64  `json:"requests_per_second"`
	Eligible      uint64   `json:"eligible_nodes"`
	Reused        uint64   `json:"reused_nodes"`
	Computed      uint64   `json:"computed_nodes"`
	Joined        uint64   `json:"joined_nodes"`
	NodeReuseRate *float64 `json:"node_reuse_rate"`
	P50Ms         *float64 `json:"p50_ms"`
	P95Ms         *float64 `json:"p95_ms"`
	P99Ms         *float64 `json:"p99_ms"`
	MeanMs        *float64 `json:"mean_ms"`
}

func ratio(a, b uint64) *float64 {
	if b == 0 {
		return nil
	}
	r := float64(a) / float64(b)
	return &r
}

// Summarize reports the last span of traffic; span <= 0 means since start.
func (w *Window) Summarize(now time.Time, span time.Duration) Summary {
	var s Summary
	var hist Snapshot
	take := func(b *windowBucket) {
		s.Requests += b.requests.Load()
		s.Errors += b.errors.Load()
		s.ServerErrors += b.server.Load()
		s.Eligible += b.eligible.Load()
		s.Reused += b.reused.Load()
		s.Computed += b.computed.Load()
		s.Joined += b.joined.Load()
		hist.Add(b.hist.Snapshot())
	}
	if span <= 0 {
		take(&w.total)
	} else {
		if span > windowStep*windowBuckets*time.Second {
			span = windowStep * windowBuckets * time.Second
		}
		s.WindowS = int(span / time.Second)
		cur := now.Unix() / windowStep
		n := int64(span/time.Second+windowStep-1) / windowStep
		for i := int64(0); i < n; i++ {
			b := &w.buckets[(cur-i)%windowBuckets]
			if b.stamp.Load() == cur-i {
				take(b)
			}
		}
		s.PerSecond = float64(int64(float64(s.Requests)/span.Seconds()*1000+0.5)) / 1000
	}
	s.ErrorRate = ratio(s.Errors, s.Requests)
	s.ServerRate = ratio(s.ServerErrors, s.Requests)
	s.NodeReuseRate = ratio(s.Reused, s.Eligible)
	if hist.Count > 0 {
		p50, p95, p99 := hist.Quantile(0.50), hist.Quantile(0.95), hist.Quantile(0.99)
		mean := float64(hist.SumNs) / float64(hist.Count) / 1e6
		s.P50Ms, s.P95Ms, s.P99Ms, s.MeanMs = &p50, &p95, &p99, &mean
	}
	return s
}

// SlowEntry is one slow request with everything sensitive left out.
type SlowEntry struct {
	Time       time.Time `json:"time"`
	RequestID  string    `json:"request_id"`
	DurationMs float64   `json:"duration_ms"`
	Status     string    `json:"status"`
	Planner    string    `json:"planner,omitempty"`
	Nodes      int       `json:"nodes"`
	Computed   int       `json:"computed"`
	Slowest    string    `json:"slowest_stage,omitempty"`
	scope      string
}

// SlowLog keeps the most recent slow requests.
type SlowLog struct {
	mu   sync.Mutex
	buf  []SlowEntry
	next int
	full bool
}

// NewSlowLog returns a log holding up to n entries.
func NewSlowLog(n int) *SlowLog {
	if n <= 0 {
		n = 128
	}
	return &SlowLog{buf: make([]SlowEntry, n)}
}

// Add records a slow request for a scope.
func (l *SlowLog) Add(scope string, e SlowEntry) {
	e.scope = scope
	l.mu.Lock()
	l.buf[l.next] = e
	l.next = (l.next + 1) % len(l.buf)
	if l.next == 0 {
		l.full = true
	}
	l.mu.Unlock()
}

// List returns up to limit entries, newest first; scope "" lists all scopes.
func (l *SlowLog) List(scope string, limit int) []SlowEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.next
	if l.full {
		n = len(l.buf)
	}
	out := []SlowEntry{}
	for i := 1; i <= n && len(out) < limit; i++ {
		e := l.buf[(l.next-i+len(l.buf))%len(l.buf)]
		if scope == "" || e.scope == scope {
			out = append(out, e)
		}
	}
	return out
}

// Logger writes the process log as text or JSON lines.
type Logger struct {
	mu   sync.Mutex
	w    io.Writer
	json bool
}

// NewLogger returns a logger writing to w.
func NewLogger(w io.Writer, format string) *Logger { return &Logger{w: w, json: format == "json"} }

func (l *Logger) write(level, msg string, kv []any) {
	if l == nil {
		return
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.json {
		m := map[string]any{"ts": now, "level": level, "msg": msg}
		for i := 0; i+1 < len(kv); i += 2 {
			m[fmt.Sprint(kv[i])] = kv[i+1]
		}
		b, _ := json.Marshal(m)
		l.w.Write(append(b, '\n'))
		return
	}
	var b strings.Builder
	b.WriteString(now + " " + level + " " + msg)
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&b, " %v=%v", kv[i], kv[i+1])
	}
	b.WriteByte('\n')
	io.WriteString(l.w, b.String())
}

// Info logs at INFO.
func (l *Logger) Info(msg string, kv ...any) { l.write("INFO", msg, kv) }

// Warn logs at WARN.
func (l *Logger) Warn(msg string, kv ...any) { l.write("WARN", msg, kv) }

// Error logs at ERROR.
func (l *Logger) Error(msg string, kv ...any) { l.write("ERROR", msg, kv) }

// Audit is the append-only record of security-relevant actions.
type Audit struct {
	mu sync.Mutex
	w  io.Writer
	f  *os.File
}

// NewAudit opens the audit trail; an empty path writes to fallback.
func NewAudit(path string, fallback io.Writer) (*Audit, error) {
	if path == "" {
		return &Audit{w: fallback}, nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &Audit{w: f, f: f}, nil
}

// Record appends one event. Values must already be free of secrets and of
// question text.
func (a *Audit) Record(event, actor string, detail map[string]any) {
	if a == nil {
		return
	}
	m := map[string]any{"ts": time.Now().UTC().Format(time.RFC3339Nano), "audit": event, "actor": actor}
	for k, v := range detail {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	a.mu.Lock()
	a.w.Write(append(b, '\n'))
	a.mu.Unlock()
}

// Close closes the audit file.
func (a *Audit) Close() {
	if a != nil && a.f != nil {
		a.f.Close()
	}
}
