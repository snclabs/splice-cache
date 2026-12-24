// Package config loads, layers and validates SpliceCache settings.
//
// Precedence, highest first: explicit command-line options, SPLICECACHE_*
// environment variables, the configuration file, built-in defaults.
package config

import (
	"fmt"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/snclabs/splice-cache/internal/verify"
	"github.com/snclabs/splice-cache/internal/version"
	"github.com/snclabs/splice-cache/internal/yamlite"
)

// Modes.
const (
	ModeDemo     = "demo"
	ModeStandard = "standard"
	ModeFull     = "full"
)

// Config is the complete server configuration.
type Config struct {
	Version       int           `yaml:"version"`
	Mode          string        `yaml:"mode"`
	Server        Server        `yaml:"server"`
	Resp          Resp          `yaml:"resp"`
	Auth          Auth          `yaml:"auth"`
	Storage       Storage       `yaml:"storage"`
	Planner       Planner       `yaml:"planner"`
	Semantic      Semantic      `yaml:"semantic"`
	Inference     Inference     `yaml:"inference"`
	Catalog       Catalog       `yaml:"catalog"`
	Limits        Limits        `yaml:"limits"`
	Resources     Resources     `yaml:"resources"`
	Observability Observability `yaml:"observability"`

	// Path is the file the configuration was read from, if any.
	Path string `yaml:"-"`
}

// Server holds listener and lifecycle settings.
type Server struct {
	Bind              string `yaml:"bind"`
	Port              int    `yaml:"port"`
	AdminBind         string `yaml:"admin_bind"`
	AdminPort         int    `yaml:"admin_port"`
	MaxRequestBytes   int    `yaml:"max_request_bytes"`
	RequestTimeoutMs  int    `yaml:"request_timeout_ms"`
	GracefulShutdownS int    `yaml:"graceful_shutdown_s"`
	StartupWaitS      int    `yaml:"startup_wait_s"`
	TLSCertFile       string `yaml:"tls_cert_file"`
	TLSKeyFile        string `yaml:"tls_key_file"`
	AdminTLS          bool   `yaml:"admin_tls"` // serve the diagnostics listener with the same certificate
	RuntimeDir        string `yaml:"runtime_dir"`
}

// Resp holds the optional RESP2 listener settings.
type Resp struct {
	Enabled   bool   `yaml:"enabled"`
	Bind      string `yaml:"bind"`
	Port      int    `yaml:"port"`
	EventLoop string `yaml:"event_loop"` // auto: readiness-driven I/O threads where the platform has them; off: one goroutine per connection
	IOThreads int    `yaml:"io_threads"` // 0: chosen from the CPU count
	TLS       bool   `yaml:"tls"`        // serve the listener over TLS with the server certificate
}

// Auth holds authentication settings.
type Auth struct {
	Required        bool   `yaml:"required"`
	CredentialsFile string `yaml:"credentials_file"`
	ScopeSecretFile string `yaml:"scope_secret_file"`
	PolicyEpoch     int    `yaml:"policy_epoch"`
}

// Storage holds result store settings.
type Storage struct {
	Backend            string `yaml:"backend"`
	URL                string `yaml:"url"`
	URLFile            string `yaml:"url_file"`
	Prefix             string `yaml:"prefix"`
	TimeoutMs          int    `yaml:"timeout_ms"`
	PoolSize           int    `yaml:"pool_size"`
	DefaultTTLS        int    `yaml:"default_ttl_s"`
	MaxEntryBytes      int    `yaml:"max_entry_bytes"`
	MaxNamespaceBytes  int64  `yaml:"max_namespace_bytes"`
	LeaseTTLMs         int    `yaml:"lease_ttl_ms"`
	ReadConsistency    string `yaml:"read_consistency"`
	BoundedStalenessMs int    `yaml:"bounded_staleness_ms"`
	LocalTierBytes     int64  `yaml:"local_tier_bytes"`
	ResponseCache      bool   `yaml:"response_cache"`
}

// Planner bounds decomposition.
type Planner struct {
	MaxDepth    int `yaml:"max_depth"`
	MaxNodes    int `yaml:"max_nodes"`
	MaxParallel int `yaml:"max_parallel"`
	MaxReplans  int `yaml:"max_replans"`
}

// Semantic holds candidate search settings.
type Semantic struct {
	Enabled               bool    `yaml:"enabled"`
	Embedder              string  `yaml:"embedder"`
	EmbeddingsURL         string  `yaml:"embeddings_url"`
	EmbeddingModel        string  `yaml:"embedding_model"`
	APIKeyFile            string  `yaml:"api_key_file"`
	TopK                  int     `yaml:"top_k"`
	MinSimilarity         float64 `yaml:"min_similarity"`
	PolicyFile            string  `yaml:"policy_file"`
	RequireConditionCheck bool    `yaml:"require_condition_check"`
	TimeoutMs             int     `yaml:"timeout_ms"`
	// Synonyms are groups of words declared equivalent, read from the
	// policy file together with the threshold they were tuned with.
	Synonyms [][]string `yaml:"-"`
}

// Inference holds model engine settings.
type Inference struct {
	Engine         string `yaml:"engine"`
	BaseURL        string `yaml:"base_url"`
	Model          string `yaml:"model"`
	APIKeyFile     string `yaml:"api_key_file"`
	MetricsURL     string `yaml:"metrics_url"`
	PrefixCache    string `yaml:"prefix_cache"`
	IsolateByScope bool   `yaml:"isolate_by_scope"`
	TimeoutMs      int    `yaml:"timeout_ms"`
	MaxTokens      int    `yaml:"max_tokens"`
	PromptRevision string `yaml:"prompt_revision"`
}

// Catalog points at the data set of sources (price rows, documents).
type Catalog struct {
	File string `yaml:"file"`
	// WatchIntervalS is how often the file is checked for changes; 0 turns
	// the check off. A changed file is put in force without a restart.
	WatchIntervalS int `yaml:"watch_interval_s"`
}

// Limits bounds what one caller may consume.
type Limits struct {
	MaxConcurrent    int `yaml:"max_concurrent"`
	QueueLimit       int `yaml:"queue_limit"`
	TenantConcurrent int `yaml:"tenant_concurrent"`
	TenantRatePerS   int `yaml:"tenant_rate_per_s"`
	TenantBurst      int `yaml:"tenant_burst"`
	// Enforcement says where tenant limits are counted: "server" (each
	// server on its own), "cluster" (in the store, shared by every server
	// using it) or "auto" (cluster with a remote store, server otherwise).
	Enforcement       string `yaml:"enforcement"`
	MaxQueryBytes     int    `yaml:"max_query_bytes"`
	ConversationTTLS  int    `yaml:"conversation_ttl_s"`
	PreviewTTLS       int    `yaml:"preview_ttl_s"`
	LeafRetries       int    `yaml:"leaf_retries"`
	WaitForLeaderMs   int    `yaml:"wait_for_leader_ms"`
	PlanMemoEntries   int    `yaml:"plan_memo_entries"`
	TraceBufferSize   int    `yaml:"trace_buffer_size"`
	SlowlogBufferSize int    `yaml:"slowlog_buffer_size"`
}

// Resources caps what the process itself may consume. Sizes accept a unit
// suffix (KiB, MiB, GiB, or K, M, G); "auto" derives the value from the
// container or host, and "0" removes the cap.
type Resources struct {
	MaxMemory              string `yaml:"max_memory"`
	CacheMemory            string `yaml:"cache_memory"`
	CPUThreads             int    `yaml:"cpu_threads"`
	MaxConnections         int    `yaml:"max_connections"`
	MaxEntriesPerNamespace int64  `yaml:"max_entries_per_namespace"`
	MaxNamespaces          int    `yaml:"max_namespaces"`
	ReadTimeoutMs          int    `yaml:"read_timeout_ms"`
	WriteTimeoutMs         int    `yaml:"write_timeout_ms"`
	IdleTimeoutS           int    `yaml:"idle_timeout_s"`
	MaxHeaderBytes         int    `yaml:"max_header_bytes"`
}

// ParseSize reads "512MiB", "2G", "1048576" and the like into bytes.
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	mul := float64(1)
	switch strings.ToLower(strings.TrimSpace(s[i:])) {
	case "", "b":
	case "k", "kb", "kib":
		mul = 1 << 10
	case "m", "mb", "mib":
		mul = 1 << 20
	case "g", "gb", "gib":
		mul = 1 << 30
	case "t", "tb", "tib":
		mul = 1 << 40
	default:
		return 0, fmt.Errorf("bad size unit in %q (use KiB, MiB or GiB)", s)
	}
	return int64(n * mul), nil
}

// Observability holds logging and metric settings.
type Observability struct {
	Metrics       bool   `yaml:"metrics"`
	LogRawQueries bool   `yaml:"log_raw_queries"`
	LogFormat     string `yaml:"log_format"`
	TraceTTLS     int    `yaml:"trace_ttl_s"`
	SlowlogMs     int    `yaml:"slowlog_ms"`
	// VerifySampleRate recomputes one in this many reused results and
	// compares it with what was stored. 0 turns the check off.
	VerifySampleRate int    `yaml:"verify_sample_rate"`
	AuditFile        string `yaml:"audit_file"`
}

// Problem is one validation finding, with the command that fixes it when
// there is one.
type Problem struct {
	Key     string `json:"key"`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
	Warning bool   `json:"warning,omitempty"`
}

func (p Problem) String() string {
	s := p.Key + ": " + p.Message
	if p.Fix != "" {
		s += " (fix: " + p.Fix + ")"
	}
	return s
}

// Error carries every problem found, so one run reports them all.
type Error struct{ Problems []Problem }

func (e *Error) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.String()
	}
	return "invalid configuration: " + strings.Join(parts, "; ")
}

// Defaults returns the built-in settings for a mode.
func Defaults(mode string) Config {
	c := Config{
		Version: version.Config,
		Mode:    mode,
		Server: Server{
			Bind: "127.0.0.1", Port: 7410, AdminBind: "", AdminPort: 7412,
			MaxRequestBytes: 262144, RequestTimeoutMs: 60000, GracefulShutdownS: 30, StartupWaitS: 120,
		},
		Resp: Resp{Enabled: false, Port: 7411, EventLoop: "auto"},
		Auth: Auth{Required: mode != ModeDemo, PolicyEpoch: 1},
		Storage: Storage{
			Backend: "memory", Prefix: version.KeyPrefix, TimeoutMs: 250, PoolSize: 32,
			DefaultTTLS: 3600, MaxEntryBytes: 1048576, MaxNamespaceBytes: 536870912,
			LeaseTTLMs: 15000, ReadConsistency: "strict", BoundedStalenessMs: 100,
			LocalTierBytes: 268435456, ResponseCache: true,
		},
		Planner:  Planner{MaxDepth: 4, MaxNodes: 32, MaxParallel: 4, MaxReplans: 1},
		Semantic: Semantic{Enabled: true, Embedder: "builtin", EmbeddingModel: "splicecache-embed", TopK: 8, MinSimilarity: 0.82, RequireConditionCheck: true, TimeoutMs: 3000},
		Inference: Inference{
			Engine: "none", PrefixCache: "off", IsolateByScope: true, TimeoutMs: 60000,
			MaxTokens: 512, PromptRevision: "p1",
		},
		Catalog: Catalog{WatchIntervalS: 30},
		Limits: Limits{
			MaxConcurrent: 256, QueueLimit: 1024, TenantConcurrent: 64, TenantRatePerS: 0, TenantBurst: 0,
			MaxQueryBytes: 8192, ConversationTTLS: 1800, PreviewTTLS: 120, Enforcement: "auto",
			LeafRetries: 1, WaitForLeaderMs: 10000, PlanMemoEntries: 65536, TraceBufferSize: 8192, SlowlogBufferSize: 128,
		},
		Resources: Resources{
			MaxMemory: "auto", CacheMemory: "auto", CPUThreads: 0, MaxConnections: 10000,
			MaxEntriesPerNamespace: 0, MaxNamespaces: 10000,
			ReadTimeoutMs: 30000, WriteTimeoutMs: 120000, IdleTimeoutS: 120, MaxHeaderBytes: 16384,
		},
		Observability: Observability{Metrics: true, LogFormat: "text", TraceTTLS: 900, SlowlogMs: 250},
	}
	if mode != ModeDemo {
		c.Storage.Backend = "remote"
		c.Semantic.Embedder = "http"
	}
	if mode == ModeFull {
		c.Inference.Engine = "vllm"
		c.Inference.PrefixCache = "required"
	}
	return c
}

// Overrides maps dotted keys (for example "server.port") to raw values.
type Overrides map[string]string

// Load builds the effective configuration from a file, the environment and
// explicit overrides, then validates it.
func Load(path string, env []string, flags Overrides) (*Config, error) {
	var doc map[string]any
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, &Error{[]Problem{{Key: "config", Message: err.Error(), Fix: "splicecache-server init --dir <dir>"}}}
		}
		v, err := yamlite.Parse(raw)
		if err != nil {
			return nil, &Error{[]Problem{{Key: path, Message: err.Error()}}}
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, &Error{[]Problem{{Key: path, Message: "top level must be a mapping"}}}
		}
		doc = m
	}
	envOver := envOverrides(env)

	mode := ModeDemo
	if v, ok := doc["mode"].(string); ok {
		mode = v
	}
	if v, ok := envOver["mode"]; ok {
		mode = v
	}
	if v, ok := flags["mode"]; ok {
		mode = v
	}
	if mode != ModeDemo && mode != ModeStandard && mode != ModeFull {
		return nil, &Error{[]Problem{{Key: "mode", Message: fmt.Sprintf("unknown mode %q", mode), Fix: "use demo, standard or full"}}}
	}
	cfg := Defaults(mode)
	cfg.Path = path

	var problems []Problem
	if doc != nil {
		if err := decode(reflect.ValueOf(&cfg).Elem(), doc, ""); err != nil {
			problems = append(problems, err...)
		}
	}
	for _, layer := range []Overrides{envOver, flags} {
		keys := make([]string, 0, len(layer))
		for k := range layer {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := setPath(reflect.ValueOf(&cfg).Elem(), strings.Split(k, "."), layer[k], k); err != nil {
				problems = append(problems, *err)
			}
		}
	}
	problems = append(problems, cfg.Validate()...)
	var hard []Problem
	for _, p := range problems {
		if !p.Warning {
			hard = append(hard, p)
		}
	}
	if len(hard) > 0 {
		return nil, &Error{hard}
	}
	return &cfg, nil
}

func envOverrides(env []string) Overrides {
	out := Overrides{}
	for _, kv := range env {
		if !strings.HasPrefix(kv, "SPLICECACHE_") {
			continue
		}
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			continue
		}
		name := kv[len("SPLICECACHE_"):eq]
		// A configuration variable names a top-level setting (MODE, VERSION)
		// or a nested one with a double underscore (SERVER__PORT). Anything
		// else with this prefix belongs to someone else: the launchers' own
		// variables, or the service-discovery variables an orchestrator
		// injects for a service that happens to be called "splicecache"
		// (SPLICECACHE_PORT, SPLICECACHE_SERVICE_HOST and the like).
		if name != "MODE" && name != "VERSION" && !strings.Contains(name, "__") {
			continue
		}
		out[strings.ToLower(strings.ReplaceAll(name, "__", "."))] = kv[eq+1:]
	}
	return out
}

func fieldByKey(v reflect.Value, key string) (reflect.Value, bool) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).Tag.Get("yaml") == key {
			return v.Field(i), true
		}
	}
	return reflect.Value{}, false
}

func knownKeys(t reflect.Type) string {
	var ks []string
	for i := 0; i < t.NumField(); i++ {
		if k := t.Field(i).Tag.Get("yaml"); k != "" && k != "-" {
			ks = append(ks, k)
		}
	}
	return strings.Join(ks, ", ")
}

func decode(dst reflect.Value, src map[string]any, prefix string) []Problem {
	var problems []Problem
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		full := prefix + k
		f, ok := fieldByKey(dst, k)
		if !ok {
			problems = append(problems, Problem{Key: full, Message: "unknown key", Fix: "allowed here: " + knownKeys(dst.Type())})
			continue
		}
		val := src[k]
		if f.Kind() == reflect.Struct {
			m, ok := val.(map[string]any)
			if !ok {
				if val != nil {
					problems = append(problems, Problem{Key: full, Message: "expected a mapping"})
				}
				continue
			}
			problems = append(problems, decode(f, m, full+".")...)
			continue
		}
		if err := assign(f, val, full); err != nil {
			problems = append(problems, *err)
		}
	}
	return problems
}

func assign(f reflect.Value, val any, key string) *Problem {
	bad := func(want string) *Problem {
		p := &Problem{Key: key, Message: fmt.Sprintf("expected %s, got %v", want, val)}
		// "30s", "5m", "64mb": a number with a unit glued to it.
		if s, ok := val.(string); ok && len(s) > 0 && s[0] >= '0' && s[0] <= '9' && strings.TrimLeft(s, "0123456789.") != "" {
			p.Fix = "give a bare number; the unit is part of the key name (_ms, _s, _bytes)"
		}
		return p
	}
	switch f.Kind() {
	case reflect.String:
		switch x := val.(type) {
		case string:
			f.SetString(x)
		case nil:
			f.SetString("")
		case int64:
			f.SetString(strconv.FormatInt(x, 10))
		default:
			return bad("a string")
		}
	case reflect.Bool:
		switch x := val.(type) {
		case bool:
			f.SetBool(x)
		case string:
			b, err := strconv.ParseBool(x)
			if err != nil {
				return bad("true or false")
			}
			f.SetBool(b)
		default:
			return bad("true or false")
		}
	case reflect.Int, reflect.Int64:
		switch x := val.(type) {
		case int64:
			f.SetInt(x)
		case string:
			n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
			if err != nil {
				return bad("an integer")
			}
			f.SetInt(n)
		default:
			return bad("an integer")
		}
	case reflect.Float64:
		switch x := val.(type) {
		case float64:
			f.SetFloat(x)
		case int64:
			f.SetFloat(float64(x))
		case string:
			n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if err != nil {
				return bad("a number")
			}
			f.SetFloat(n)
		default:
			return bad("a number")
		}
	default:
		return &Problem{Key: key, Message: "unsupported setting type"}
	}
	return nil
}

func setPath(v reflect.Value, path []string, raw, full string) *Problem {
	f, ok := fieldByKey(v, path[0])
	if !ok {
		return &Problem{Key: full, Message: "unknown key", Fix: "allowed here: " + knownKeys(v.Type())}
	}
	if f.Kind() == reflect.Struct {
		if len(path) == 1 {
			return &Problem{Key: full, Message: "names a section, not a setting"}
		}
		return setPath(f, path[1:], raw, full)
	}
	if len(path) != 1 {
		return &Problem{Key: full, Message: "unknown key"}
	}
	return assign(f, raw, full)
}

// Validate reports every problem in the configuration.
func (c *Config) Validate() []Problem {
	var ps []Problem
	add := func(key, msg, fix string) { ps = append(ps, Problem{Key: key, Message: msg, Fix: fix}) }
	warn := func(key, msg string) { ps = append(ps, Problem{Key: key, Message: msg, Warning: true}) }

	if c.Version != version.Config {
		add("version", fmt.Sprintf("configuration schema %d is not supported by this build (expects %d)", c.Version, version.Config), "see docs/operations/versioning.md")
	}
	ports := map[int]string{}
	checkPort := func(key string, p int, enabled bool) {
		if !enabled {
			return
		}
		if p < 1 || p > 65535 {
			add(key, fmt.Sprintf("port %d is out of range", p), "choose 1-65535")
			return
		}
		if other, dup := ports[p]; dup {
			add(key, fmt.Sprintf("port %d is already used by %s", p, other), "give each listener its own port")
		}
		ports[p] = key
	}
	checkPort("server.port", c.Server.Port, true)
	checkPort("server.admin_port", c.Server.AdminPort, true)
	checkPort("resp.port", c.Resp.Port, c.Resp.Enabled)

	pos := func(key string, v int64) {
		if v <= 0 {
			add(key, "must be greater than zero", "")
		}
	}
	pos("server.max_request_bytes", int64(c.Server.MaxRequestBytes))
	pos("server.request_timeout_ms", int64(c.Server.RequestTimeoutMs))
	pos("storage.default_ttl_s", int64(c.Storage.DefaultTTLS))
	pos("storage.max_entry_bytes", int64(c.Storage.MaxEntryBytes))
	pos("storage.max_namespace_bytes", c.Storage.MaxNamespaceBytes)
	pos("storage.timeout_ms", int64(c.Storage.TimeoutMs))
	pos("storage.lease_ttl_ms", int64(c.Storage.LeaseTTLMs))
	pos("planner.max_depth", int64(c.Planner.MaxDepth))
	pos("planner.max_nodes", int64(c.Planner.MaxNodes))
	pos("planner.max_parallel", int64(c.Planner.MaxParallel))
	pos("limits.max_concurrent", int64(c.Limits.MaxConcurrent))
	if c.Server.GracefulShutdownS < 0 {
		add("server.graceful_shutdown_s", "must not be negative", "")
	}
	if c.Planner.MaxReplans < 0 || c.Planner.MaxReplans > 5 {
		add("planner.max_replans", "must be between 0 and 5", "")
	}
	if c.Resp.TLS && c.Server.TLSCertFile == "" {
		add("resp.tls", "needs server.tls_cert_file and server.tls_key_file", "")
	}
	if c.Server.AdminTLS && c.Server.TLSCertFile == "" {
		add("server.admin_tls", "needs server.tls_cert_file and server.tls_key_file", "")
	}
	if (c.Server.TLSCertFile == "") != (c.Server.TLSKeyFile == "") {
		add("server.tls_cert_file", "tls_cert_file and tls_key_file must be set together", "")
	}

	switch c.Storage.Backend {
	case "memory":
		if c.Mode != ModeDemo {
			warn("storage.backend", "memory storage does not survive a restart")
		}
	case "remote":
		if c.Storage.URL == "" && c.Storage.URLFile == "" {
			add("storage.url_file", "remote storage needs url_file (preferred) or url", "splicecache-server init --profile "+c.Mode+" --dir ./deploy")
		}
		if c.Storage.URL != "" && strings.Contains(c.Storage.URL, "@") {
			warn("storage.url", "the URL carries a password in the configuration file; prefer storage.url_file")
		}
	default:
		add("storage.backend", fmt.Sprintf("unknown backend %q", c.Storage.Backend), "use memory or remote")
	}
	switch c.Limits.Enforcement {
	case "auto", "server", "cluster":
	default:
		add("limits.enforcement", fmt.Sprintf("unknown value %q", c.Limits.Enforcement), "use auto, server or cluster")
	}
	if c.Limits.Enforcement == "cluster" && c.Storage.Backend == "memory" {
		warn("limits.enforcement", "cluster enforcement needs a shared store; with the in-process store each server counts on its own")
	}
	if c.Resp.EventLoop != "auto" && c.Resp.EventLoop != "off" {
		add("resp.event_loop", fmt.Sprintf("unknown value %q", c.Resp.EventLoop), "use auto or off")
	}
	if c.Resp.IOThreads < 0 || c.Resp.IOThreads > 256 {
		add("resp.io_threads", "must be between 0 (auto) and 256", "")
	}
	switch c.Storage.ReadConsistency {
	case "strict", "bounded":
	default:
		add("storage.read_consistency", fmt.Sprintf("unknown value %q", c.Storage.ReadConsistency), "use strict or bounded")
	}
	if !strings.HasPrefix(c.Storage.Prefix, "sc:") {
		add("storage.prefix", "must start with \"sc:\"", "use "+version.KeyPrefix)
	}

	if c.Mode != ModeDemo {
		if !c.Auth.Required {
			add("auth.required", "authentication cannot be disabled outside demo mode", "set auth.required: true")
		}
		if c.Auth.CredentialsFile == "" {
			add("auth.credentials_file", "is required outside demo mode", "splicecache-server init --profile "+c.Mode+" --dir ./deploy")
		}
		if c.Auth.ScopeSecretFile == "" {
			add("auth.scope_secret_file", "is required outside demo mode", "splicecache-server init --profile "+c.Mode+" --dir ./deploy")
		}
	}

	if c.Catalog.WatchIntervalS < 0 || c.Catalog.WatchIntervalS > 86400 {
		add("catalog.watch_interval_s", "must be between 0 (off) and 86400", "")
	}

	if c.Semantic.Enabled {
		switch c.Semantic.Embedder {
		case "builtin":
			if c.Mode != ModeDemo {
				warn("semantic.embedder", "the built-in embedder is lexical; use an embedding service for real semantic matching")
			}
		case "http":
			if c.Semantic.EmbeddingsURL == "" {
				add("semantic.embeddings_url", "is required when semantic.embedder is http", "set it, or set semantic.enabled: false")
			}
		default:
			add("semantic.embedder", fmt.Sprintf("unknown embedder %q", c.Semantic.Embedder), "use builtin or http")
		}
		if c.Semantic.MinSimilarity <= 0 || c.Semantic.MinSimilarity > 1 {
			add("semantic.min_similarity", "must be in (0, 1]", "")
		}
		pos("semantic.top_k", int64(c.Semantic.TopK))
	}

	switch c.Inference.Engine {
	case "none":
		if c.Mode == ModeFull {
			add("inference.engine", "full mode needs a model engine", "set inference.engine: vllm and inference.base_url")
		}
	case "vllm", "openai":
		if c.Inference.BaseURL == "" {
			add("inference.base_url", "is required when an engine is configured", "")
		}
		if c.Inference.Model == "" {
			add("inference.model", "is required when an engine is configured", "")
		}
	default:
		add("inference.engine", fmt.Sprintf("unknown engine %q", c.Inference.Engine), "use none, vllm or openai")
	}
	switch c.Inference.PrefixCache {
	case "off", "optional", "required":
	default:
		add("inference.prefix_cache", fmt.Sprintf("unknown value %q", c.Inference.PrefixCache), "use off, optional or required")
	}
	if c.Mode == ModeFull && c.Inference.PrefixCache != "required" {
		add("inference.prefix_cache", "full mode requires verified prefix reuse", "set inference.prefix_cache: required")
	}
	for key, v := range map[string]string{"resources.max_memory": c.Resources.MaxMemory, "resources.cache_memory": c.Resources.CacheMemory} {
		if v != "auto" {
			if _, err := ParseSize(v); err != nil {
				add(key, err.Error(), "use auto, 0, or a size such as 2GiB")
			}
		}
	}
	if c.Resources.CPUThreads < 0 || c.Resources.CPUThreads > 4096 {
		add("resources.cpu_threads", "must be between 0 (auto) and 4096", "")
	}
	pos("resources.max_connections", int64(c.Resources.MaxConnections))
	pos("resources.max_namespaces", int64(c.Resources.MaxNamespaces))
	if c.Resources.MaxEntriesPerNamespace < 0 {
		add("resources.max_entries_per_namespace", "must not be negative (0 means unlimited)", "")
	}
	if c.Observability.VerifySampleRate < 0 {
		add("observability.verify_sample_rate", "must not be negative (0 turns sampling off)", "")
	}
	switch c.Observability.LogFormat {
	case "text", "json":
	default:
		add("observability.log_format", "must be text or json", "")
	}
	if c.Mode != ModeDemo && c.Server.Bind != "127.0.0.1" && c.Server.Bind != "localhost" && c.Server.Bind != "::1" && c.Server.TLSCertFile == "" {
		warn("server.bind", "listening beyond loopback without TLS here; terminate TLS in front of the server")
	}
	return ps
}

// AdminBindOrDefault returns the address of the diagnostics listener.
func (c *Config) AdminBindOrDefault() string {
	if c.Server.AdminBind != "" {
		return c.Server.AdminBind
	}
	return c.Server.Bind
}

// RespBindOrDefault returns the address of the RESP2 listener.
func (c *Config) RespBindOrDefault() string {
	if c.Resp.Bind != "" {
		return c.Resp.Bind
	}
	return c.Server.Bind
}

// ReadSecretFile reads a one-line secret and refuses files other users can read.
func ReadSecretFile(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if insecurePerm(st) {
		return "", fmt.Errorf("%s is readable by other users; run: chmod 600 %s", path, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return s, nil
}

// Reloadable lists the keys that `config reload` may change without a restart.
var Reloadable = []string{
	"storage.default_ttl_s", "storage.max_entry_bytes", "storage.max_namespace_bytes", "storage.response_cache",
	"planner.max_parallel", "planner.max_nodes", "planner.max_depth", "planner.max_replans",
	"semantic.top_k", "semantic.min_similarity",
	"limits.queue_limit", "limits.tenant_concurrent", "limits.tenant_rate_per_s",
	"limits.tenant_burst", "limits.enforcement", "limits.max_query_bytes", "limits.leaf_retries", "limits.wait_for_leader_ms",
	"observability.log_raw_queries", "observability.slowlog_ms", "observability.trace_ttl_s", "observability.verify_sample_rate",
	"server.request_timeout_ms", "resources.max_entries_per_namespace", "resources.max_namespaces",
}

// Flatten returns every setting as dotted-key/value pairs.
func (c *Config) Flatten() map[string]string {
	out := map[string]string{}
	flatten(reflect.ValueOf(c).Elem(), "", out)
	return out
}

func flatten(v reflect.Value, prefix string, out map[string]string) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		k := t.Field(i).Tag.Get("yaml")
		if k == "" || k == "-" {
			continue
		}
		f := v.Field(i)
		if f.Kind() == reflect.Struct {
			flatten(f, prefix+k+".", out)
			continue
		}
		out[prefix+k] = fmt.Sprint(f.Interface())
	}
}

// MergeReloadable copies the reloadable settings of next into a copy of cur
// and reports which differing keys were left alone because they need a restart.
func MergeReloadable(cur, next *Config) (*Config, []string, []string) {
	merged := *cur
	a, b := cur.Flatten(), next.Flatten()
	allowed := map[string]bool{}
	for _, k := range Reloadable {
		allowed[k] = true
	}
	var applied, restart []string
	for k, nv := range b {
		if a[k] == nv {
			continue
		}
		if !allowed[k] {
			restart = append(restart, k)
			continue
		}
		if p := setPath(reflect.ValueOf(&merged).Elem(), strings.Split(k, "."), nv, k); p == nil {
			applied = append(applied, k)
		}
	}
	// Synonyms come from the policy file, not from a configuration key.
	if !reflect.DeepEqual(cur.Semantic.Synonyms, next.Semantic.Synonyms) {
		merged.Semantic.Synonyms = next.Semantic.Synonyms
		applied = append(applied, "semantic.synonyms")
	}
	sort.Strings(applied)
	sort.Strings(restart)
	return &merged, applied, restart
}

// ApplySemanticPolicy overlays the frozen similarity policy file, when one is
// configured, on the semantic settings. The threshold then lives in one
// reviewed file together with the record of what it was tuned on.
func ApplySemanticPolicy(c *Config) error {
	if c.Semantic.PolicyFile == "" {
		return nil
	}
	raw, err := os.ReadFile(c.Semantic.PolicyFile)
	if err != nil {
		return err
	}
	v, err := yamlite.Parse(raw)
	if err != nil {
		return err
	}
	m, _ := v.(map[string]any)
	for k, val := range m {
		switch k {
		case "min_similarity", "top_k", "require_condition_check":
			f, _ := fieldByKey(reflect.ValueOf(&c.Semantic).Elem(), k)
			if p := assign(f, val, "semantic."+k); p != nil {
				return fmt.Errorf("%s", p.String())
			}
		case "synonyms":
			groups, ok := val.([]any)
			if !ok && val != nil {
				return fmt.Errorf("synonyms must be a list of word lists")
			}
			c.Semantic.Synonyms = nil
			for i, g := range groups {
				words, ok := g.([]any)
				if !ok || len(words) < 2 {
					return fmt.Errorf("synonym group %d must list at least two words", i+1)
				}
				var group []string
				for _, w := range words {
					str, ok := w.(string)
					if !ok || strings.TrimSpace(str) == "" {
						return fmt.Errorf("synonym group %d holds something that is not a word", i+1)
					}
					group = append(group, str)
				}
				c.Semantic.Synonyms = append(c.Semantic.Synonyms, group)
			}
			// The same rules the server applies: refuse now, not on first use.
			if _, err := verify.NewSynonyms(c.Semantic.Synonyms); err != nil {
				return err
			}
		case "version", "tuned_on", "frozen_at":
		default:
			return fmt.Errorf("unknown key %q", k)
		}
	}
	if c.Semantic.MinSimilarity <= 0 || c.Semantic.MinSimilarity > 1 {
		return fmt.Errorf("min_similarity must be in (0, 1]")
	}
	return nil
}
