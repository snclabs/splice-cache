package config

import (
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "splicecache.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func problems(t *testing.T, err error) map[string]Problem {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("want a configuration error, got %v", err)
	}
	out := map[string]Problem{}
	for _, p := range ce.Problems {
		out[p.Key] = p
	}
	return out
}

func TestDefaultsAreDemo(t *testing.T) {
	c, err := Load("", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != ModeDemo || c.Server.Bind != "127.0.0.1" || c.Server.Port != 7410 || c.Server.AdminPort != 7412 || c.Resp.Enabled ||
		c.Storage.Backend != "memory" || c.Auth.Required || c.Inference.Engine != "none" {
		t.Fatalf("%+v", c)
	}
}

// Options beat the environment, the environment beats the file, the file
// beats the defaults.
func TestPrecedence(t *testing.T) {
	path := write(t, "version: 1\nserver:\n  port: 8001\n  admin_port: 8002\nplanner:\n  max_nodes: 10\n")
	env := []string{"SPLICECACHE_SERVER__PORT=9001", "SPLICECACHE_PLANNER__MAX_DEPTH=2", "UNRELATED=1"}
	c, err := Load(path, env, Overrides{"server.port": "9999"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.Port != 9999 || c.Server.AdminPort != 8002 || c.Planner.MaxNodes != 10 || c.Planner.MaxDepth != 2 || c.Planner.MaxParallel != 4 {
		t.Fatalf("port=%d admin=%d nodes=%d depth=%d parallel=%d", c.Server.Port, c.Server.AdminPort, c.Planner.MaxNodes, c.Planner.MaxDepth, c.Planner.MaxParallel)
	}
}

// Variables an orchestrator injects for a service named "splicecache", and
// the launchers' own variables, are not settings.
func TestForeignVariablesAreIgnored(t *testing.T) {
	env := []string{
		"SPLICECACHE_PORT=tcp://10.0.0.7:7410", "SPLICECACHE_SERVICE_HOST=10.0.0.7", "SPLICECACHE_PORT_7410_TCP_ADDR=10.0.0.7",
		"SPLICECACHE_TOKEN_FILE=/run/secrets/t", "SPLICECACHE_ADDR=127.0.0.1:1", "SPLICECACHE_CONFIG=/etc/x.yaml",
	}
	if _, err := Load("", env, nil); err != nil {
		t.Fatalf("a foreign variable was read as a setting: %v", err)
	}
	if _, err := Load("", []string{"SPLICECACHE_SERVER__PROT=1"}, nil); err == nil {
		t.Fatal("a misspelt nested setting was accepted")
	}
}

func TestEverythingWrongIsReportedAtOnce(t *testing.T) {
	path := write(t, `version: 1
mode: standard
server:
  port: 7410
  admin_port: 7410
  request_timeout_ms: 30s
  colour: blue
storage:
  backend: remote
unknown_section:
  a: 1
`)
	_, err := Load(path, nil, nil)
	got := problems(t, err)
	for _, key := range []string{"server.admin_port", "server.request_timeout_ms", "server.colour", "storage.url_file", "unknown_section", "auth.credentials_file", "auth.scope_secret_file"} {
		if _, ok := got[key]; !ok {
			t.Errorf("no finding for %s in %v", key, err)
		}
	}
	if p := got["server.request_timeout_ms"]; !strings.Contains(p.Fix, "bare number") {
		t.Errorf("a value with a unit should explain itself: %+v", p)
	}
	if p := got["server.admin_port"]; !strings.Contains(p.Message, "7410") {
		t.Errorf("a port conflict should name the port: %+v", p)
	}
}

func TestModeRules(t *testing.T) {
	if _, err := Load("", nil, Overrides{"mode": "turbo"}); err == nil {
		t.Error("an unknown mode was accepted")
	}
	// Outside demo, authentication cannot be switched off.
	_, err := Load("", nil, Overrides{"mode": "standard", "auth.required": "false", "storage.url": "resp://h:6379/0"})
	if _, ok := problems(t, err)["auth.required"]; !ok {
		t.Errorf("authentication was disabled outside demo mode: %v", err)
	}
	// Full mode needs an engine and required prefix reuse.
	_, err = Load("", nil, Overrides{"mode": "full", "inference.engine": "none", "inference.prefix_cache": "off"})
	got := problems(t, err)
	if _, ok := got["inference.engine"]; !ok {
		t.Errorf("full mode without an engine was accepted: %v", err)
	}
	if _, ok := got["inference.prefix_cache"]; !ok {
		t.Errorf("full mode without required prefix reuse was accepted: %v", err)
	}
}

func TestSizes(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "1024": 1024, "512MiB": 512 << 20, "2G": 2 << 30, "1.5GiB": 3 << 29, "64kb": 64 << 10} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "lots", "10 parsecs", "-1"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) accepted", bad)
		}
	}
	if _, err := Load("", nil, Overrides{"resources.max_memory": "plenty"}); err == nil {
		t.Error("a malformed memory limit was accepted")
	}
}

func TestReloadAppliesOnlyReloadableSettings(t *testing.T) {
	cur := Defaults(ModeDemo)
	next := cur
	next.Planner.MaxParallel = 9
	next.Storage.DefaultTTLS = 60
	next.Server.Port = 9000         // needs a restart
	next.Storage.Backend = "remote" // needs a restart
	merged, applied, restart := MergeReloadable(&cur, &next)
	if merged.Planner.MaxParallel != 9 || merged.Storage.DefaultTTLS != 60 || merged.Server.Port != 7410 || merged.Storage.Backend != "memory" {
		t.Fatalf("%+v", merged)
	}
	if strings.Join(applied, ",") != "planner.max_parallel,storage.default_ttl_s" || strings.Join(restart, ",") != "server.port,storage.backend" {
		t.Fatalf("applied=%v restart=%v", applied, restart)
	}
	if cur.Planner.MaxParallel != 4 {
		t.Error("the running configuration was modified in place")
	}
}

func TestSecretFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret")
	os.WriteFile(p, []byte("  value-with-space-around \n"), 0o600)
	if s, err := ReadSecretFile(p); err != nil || s != "value-with-space-around" {
		t.Fatalf("%q %v", s, err)
	}
	os.WriteFile(p, []byte("\n"), 0o600)
	if _, err := ReadSecretFile(p); err == nil {
		t.Error("an empty secret was accepted")
	}
	if _, err := ReadSecretFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing secret was accepted")
	}
}

func TestSemanticPolicyFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "policy.yaml")
	os.WriteFile(p, []byte("version: 1\nmin_similarity: 0.9\ntop_k: 3\nrequire_condition_check: true\ntuned_on: dev set 3\nfrozen_at: \"2026-12-01\"\n"), 0o644)
	c := Defaults(ModeDemo)
	c.Semantic.PolicyFile = p
	if err := ApplySemanticPolicy(&c); err != nil || c.Semantic.MinSimilarity != 0.9 || c.Semantic.TopK != 3 {
		t.Fatalf("%+v %v", c.Semantic, err)
	}
	os.WriteFile(p, []byte("min_similarity: 0.9\nsurprise: 1\n"), 0o644)
	if err := ApplySemanticPolicy(&c); err == nil {
		t.Error("an unknown policy key was accepted")
	}
	os.WriteFile(p, []byte("min_similarity: 7\n"), 0o644)
	if err := ApplySemanticPolicy(&c); err == nil {
		t.Error("a similarity threshold above 1 was accepted")
	}
}

// J: 500 mutated configuration files. Each must either load or be refused
// with findings; none may crash the loader or the YAML reader.
func TestScenarioMutatedConfigurations(t *testing.T) {
	base := strings.Split(`version: 1
mode: demo
server:
  bind: 127.0.0.1
  port: 7410
  admin_port: 7412
  request_timeout_ms: 60000
resp:
  enabled: true
  port: 7411
  event_loop: auto
storage:
  backend: memory
  default_ttl_s: 3600
  max_namespace_bytes: 536870912
planner:
  max_nodes: 32
  max_parallel: 4
semantic:
  enabled: true
  min_similarity: 0.82
  top_k: 8
limits:
  max_concurrent: 256
  tenant_rate_per_s: 0
resources:
  max_memory: auto
  cpu_threads: 0
observability:
  log_format: text
  verify_sample_rate: 0`, "\n")
	tokens := []string{"", "abc", "-1", "0", "99999999999999999999", "true", "[1, 2]", "{a: 1}", `"x"`, "'y'", "1.5", "30s", "~", "512MiB", "auto", "off", "remote", "&anchor", "*alias", "|", ">", "\t1", "null", "🙂", "#"}
	rng := rand.New(rand.NewSource(808))
	dir := t.TempDir()
	failures, loaded, refused := 0, 0, 0
	for i := 0; i < 500; i++ {
		lines := append([]string(nil), base...)
		for m := 0; m < 1+rng.Intn(4); m++ {
			k := rng.Intn(len(lines))
			switch rng.Intn(7) {
			case 0: // replace a value
				if c := strings.Index(lines[k], ":"); c >= 0 {
					lines[k] = lines[k][:c+1] + " " + tokens[rng.Intn(len(tokens))]
				}
			case 1: // drop a line
				lines = append(lines[:k], lines[k+1:]...)
			case 2: // duplicate a line
				lines = append(lines[:k+1], lines[k:]...)
			case 3: // change indentation
				lines[k] = strings.Repeat(" ", rng.Intn(5)) + strings.TrimLeft(lines[k], " ")
			case 4: // unknown key
				lines = append(lines, "  "+tokens[rng.Intn(len(tokens))]+"_key: 1")
			case 5: // a second document or a tab
				lines = append(lines, pick3(rng, []string{"---", "\tport: 1", "- item", "key without colon"}))
			default: // truncate the line
				if len(lines[k]) > 1 {
					lines[k] = lines[k][:rng.Intn(len(lines[k]))]
				}
			}
		}
		text := strings.Join(lines, "\n")
		path := filepath.Join(dir, "c.yaml")
		os.WriteFile(path, []byte(text), 0o644)
		func() {
			defer func() {
				if v := recover(); v != nil {
					failures++
					t.Errorf("panic %v on:\n%s", v, text)
				}
			}()
			cfg, err := Load(path, nil, nil)
			var ce *Error
			switch {
			case err == nil && cfg != nil:
				loaded++
				if p := cfg.Validate(); len(p) > 0 {
					for _, x := range p {
						if !x.Warning {
							failures++
							t.Errorf("a loaded configuration fails its own validation: %v", x)
						}
					}
				}
			case errors.As(err, &ce) && len(ce.Problems) > 0:
				refused++
			default:
				failures++
				t.Errorf("neither loaded nor refused with findings: %v", err)
			}
		}()
	}
	t.Logf("EVIDENCE scenario J configurations: 500 cases (%d loaded, %d refused with findings), %d failures", loaded, refused, failures)
}

func pick3(rng *rand.Rand, list []string) string { return list[rng.Intn(len(list))] }

func TestSynonymsInPolicyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "policy.yaml")
	os.WriteFile(p, []byte("version: 1\nmin_similarity: 0.8\nsynonyms:\n  - [연결, 접속]\n  - [길어진, 늘어난, 증가한]\n"), 0o644)
	c := Defaults(ModeDemo)
	c.Semantic.PolicyFile = p
	if err := ApplySemanticPolicy(&c); err != nil || len(c.Semantic.Synonyms) != 2 || c.Semantic.Synonyms[1][2] != "증가한" {
		t.Fatalf("%v %v", c.Semantic.Synonyms, err)
	}
	for _, bad := range []string{"synonyms: [연결]\n", "synonyms:\n  - [연결]\n", "synonyms:\n  - [연결, 3]\n", "synonyms:\n  - [연결, 접속]\n  - [접속, 링크]\n"} {
		os.WriteFile(p, []byte(bad), 0o644)
		if err := ApplySemanticPolicy(&c); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	os.WriteFile(p, []byte("synonyms: []\n"), 0o644)
	if err := ApplySemanticPolicy(&c); err != nil || len(c.Semantic.Synonyms) != 0 {
		t.Errorf("an empty list: %v %v", c.Semantic.Synonyms, err)
	}
}

func TestReloadAppliesSynonyms(t *testing.T) {
	cur := Defaults(ModeDemo)
	next := cur
	next.Semantic.Synonyms = [][]string{{"연결", "접속"}}
	merged, applied, _ := MergeReloadable(&cur, &next)
	if len(merged.Semantic.Synonyms) != 1 || strings.Join(applied, ",") != "semantic.synonyms" {
		t.Fatalf("%v %v", merged.Semantic.Synonyms, applied)
	}
}
