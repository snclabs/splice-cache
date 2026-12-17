package scaffold

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/snclabs/splice-cache/internal/api"
	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/core"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/version"
	"github.com/snclabs/splice-cache/internal/yamlite"
)

const nl = "\n"

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func fill(tpl string, vars map[string]string) string {
	pairs := make([]string, 0, len(vars)*2)
	for k, v := range vars {
		pairs = append(pairs, "{{"+k+"}}", v)
	}
	return strings.NewReplacer(pairs...).Replace(tpl)
}

// InitCommand implements `splicecache-server init`.
func InitCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	profile := fs.String("profile", "standard", "demo, standard or full")
	dir := fs.String("dir", "./deploy", "directory to create")
	layout := fs.String("layout", "compose", "compose (containers) or host (run the binary directly)")
	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: splicecache-server init --profile demo|standard|full --dir DIR [--layout compose|host]\n\n"+
			"Creates configuration, a Compose file, and freshly generated secrets.\nFiles that already exist are kept as they are.\n")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *profile != "demo" && *profile != "standard" && *profile != "full" {
		fmt.Fprintf(stderr, "init: unknown profile %q (demo, standard, full)\n", *profile)
		return 2
	}
	if *layout != "compose" && *layout != "host" {
		fmt.Fprintf(stderr, "init: unknown layout %q (compose, host)\n", *layout)
		return 2
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "init:", err)
		return 2
	}
	for _, d := range []struct {
		path string
		mode os.FileMode
	}{{abs, 0o755}, {filepath.Join(abs, "secrets"), 0o700}, {filepath.Join(abs, "data", "store"), 0o755}} {
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			fmt.Fprintln(stderr, "init:", err)
			return 2
		}
	}
	os.Chmod(filepath.Join(abs, "secrets"), 0o700)

	vars := map[string]string{
		"MODE": *profile, "PROFILE": *profile, "LAYOUT": *layout, "VERSION": version.Release,
		"UID": "10001", "GID": "10001", "STARTUP_WAIT": "120",
		"BIND": "0.0.0.0", "BIND_NOTE": "inside the container network; the host publishes on loopback only",
		"SECRETS": "/run/secrets", "ETC": "/etc/splicecache", "EMBEDDER": "builtin", "EMBED_LINES": "",
		"ENGINE": "none", "ENGINE_LINES": "  prefix_cache: off\n", "STORE_DIR": "/data", "STORE_AUTH": "/run/secrets/store_auth",
	}
	if uid := os.Getuid(); uid > 0 {
		vars["UID"], vars["GID"] = strconv.Itoa(uid), strconv.Itoa(os.Getgid())
	}
	storeHost := "store"
	if *layout == "host" {
		vars["BIND"], vars["BIND_NOTE"] = "127.0.0.1", "loopback only; put a TLS-terminating proxy in front to serve other machines"
		vars["SECRETS"], vars["ETC"] = filepath.ToSlash(filepath.Join(abs, "secrets")), filepath.ToSlash(abs)
		vars["STORE_DIR"] = filepath.ToSlash(filepath.Join(abs, "data", "store"))
		vars["STORE_AUTH"] = filepath.ToSlash(filepath.Join(abs, "secrets", "store_auth.conf"))
		storeHost = "127.0.0.1"
	}
	engineHost, embedHost := "engine:8000", "embed:8080"
	if *layout == "host" {
		engineHost, embedHost = "127.0.0.1:8000", "127.0.0.1:8080"
	}
	if *profile == "full" {
		vars["STARTUP_WAIT"] = "600"
		vars["EMBEDDER"] = "http"
		vars["EMBED_LINES"] = "  embeddings_url: \"http://" + embedHost + "/v1/embeddings\"\n  embedding_model: \"splicecache-embed\"\n"
		vars["ENGINE"] = "vllm"
		vars["ENGINE_LINES"] = "  base_url: \"http://" + engineHost + "/v1\"\n  model: \"splicecache-instruct\"\n  prefix_cache: required    # readiness waits until reuse is observed on the live engine\n  timeout_ms: 60000\n"
	} else {
		vars["EMBED_LINES"] = "  # embeddings_url: \"http://embed:8080/v1/embeddings\"   # with embedder: http\n  # embedding_model: \"splicecache-embed\"\n"
		vars["ENGINE_LINES"] = "  # engine: vllm                 # any engine speaking the chat-completions format\n  # base_url: \"http://engine:8000/v1\"\n  # model: \"splicecache-instruct\"\n  prefix_cache: off\n"
	}

	adminToken, readerToken := api.NewToken(), api.NewToken()
	storePassword := randomHex(24)
	credentials := "# id role tenant group namespaces sha256:<digest of the token>\n" +
		api.CredentialLine("admin", "admin", "default", "default", []string{"*"}, adminToken) + "\n" +
		api.CredentialLine("app", "reader", "default", "default", []string{"default"}, readerToken) + "\n"

	type file struct {
		rel, body string
		mode      os.FileMode
		skip      bool
	}
	cfgBody := fill(configProduction, vars)
	if *profile == "demo" {
		cfgBody = fill(configDemo, vars)
	}
	demo := *profile == "demo"
	steps := map[string]string{"FULL_STEPS": "", "CHECK_PROFILE": *layout}
	if *layout == "host" {
		steps["CHECK_PROFILE"] = "local"
		steps["START"] = "  <store server> ./store.conf        # your store server, started with the generated settings;" + nl +
			"                                     # or point secrets/store_url at one that already runs" + nl +
			"  splicecache-server --config ./splicecache.yaml"
		steps["VERIFY"] = "  splicecache-cli --credentials-file secrets/admin_token doctor --strict\n  splicecache-cli --credentials-file secrets/admin_token info --json"
		steps["RESTART"] = "  splicecache-cli --credentials-file secrets/admin_token shutdown --grace 30s\n  splicecache-server --config ./splicecache.yaml"
	} else {
		svc := "splicecache"
		if demo {
			svc = "splicecache-demo"
		}
		steps["START"] = "  docker compose --profile " + *profile + " up -d --wait"
		steps["VERIFY"] = "  docker compose exec -T " + svc + " splicecache-cli doctor --strict\n  docker compose exec -T " + svc + " splicecache-cli info --json"
		steps["RESTART"] = "  docker compose --profile " + *profile + " stop\n  docker compose --profile " + *profile + " up -d --wait"
	}
	if *profile == "full" {
		steps["FULL_STEPS"] = "     Put the instruction model in models/instruct and the embedding model in models/embed,\n" +
			"     and set VLLM_IMAGE in .env to an image version you verified with your GPU driver.\n" +
			"     No GPU on this host? Point inference.base_url and semantic.embeddings_url at a remote\n" +
			"     engine and start the standard profile instead.\n"
	}
	for k, v := range steps {
		vars[k] = v
	}

	files := []file{
		{"splicecache.yaml", cfgBody, 0o644, false},
		{"catalog.yaml", string(source.DemoYAML()), 0o644, false},
		{"semantic-policy.yaml", semanticPolicy, 0o644, false},
		{"compose.yaml", fill(composeYAML, vars), 0o644, false},
		{".env.example", fill(envExample, vars), 0o644, false},
		{".env", fill(envExample, vars), 0o600, false},
		{"store.conf", fill(storeConf, vars), 0o644, false},
		{".gitignore", "secrets/\ndata/\n.env\nmodels/\n", 0o644, false},
		{"NEXT-STEPS.txt", fill(nextSteps, vars), 0o644, false},
		{"secrets/splicecache_scope", randomHex(32) + "\n", 0o600, demo},
		{"secrets/splicecache_auth", credentials, 0o600, demo},
		{"secrets/admin_token", adminToken + "\n", 0o600, demo},
		{"secrets/reader_token", readerToken + "\n", 0o600, demo},
		{"secrets/store_password", storePassword + "\n", 0o600, demo},
		{"secrets/store_auth.conf", "requirepass " + storePassword + nl, 0o600, demo},
		{"secrets/store_url", "resp://:" + storePassword + "@" + storeHost + ":6379/0" + nl, 0o600, demo},
	}
	// The digests in splicecache_auth belong to the tokens generated in this
	// run, and store_url carries this run's password. If any of a linked set
	// already exists, the whole set is kept so the files stay consistent.
	exists := func(rel string) bool { _, err := os.Stat(filepath.Join(abs, rel)); return err == nil }
	keepAuth := exists("secrets/splicecache_auth") || exists("secrets/admin_token") || exists("secrets/reader_token")
	keepStore := exists("secrets/store_password") || exists("secrets/store_url") || exists("secrets/store_auth.conf")
	if *profile == "full" {
		os.MkdirAll(filepath.Join(abs, "models"), 0o755)
	}
	var created, kept []string
	for _, f := range files {
		if f.skip {
			continue
		}
		path := filepath.Join(abs, f.rel)
		linked := (keepAuth && (f.rel == "secrets/splicecache_auth" || f.rel == "secrets/admin_token" || f.rel == "secrets/reader_token")) ||
			(keepStore && strings.HasPrefix(f.rel, "secrets/store_"))
		if exists(f.rel) || linked {
			if exists(f.rel) {
				kept = append(kept, f.rel)
			}
			continue
		}
		if err := os.WriteFile(path, []byte(f.body), f.mode); err != nil {
			fmt.Fprintln(stderr, "init:", err)
			return 2
		}
		os.Chmod(path, f.mode)
		created = append(created, f.rel)
	}
	fmt.Fprintf(stdout, "Deployment directory: %s (%s profile, %s layout)\n", abs, *profile, *layout)
	for _, c := range created {
		fmt.Fprintln(stdout, "  created  "+c)
	}
	for _, k := range kept {
		fmt.Fprintln(stdout, "  kept     "+k+" (already existed)")
	}
	if !demo {
		fmt.Fprintln(stdout, "Secrets were written to secrets/ with owner-only access and are not shown here.")
		if runtime.GOOS == "windows" {
			io.WriteString(stdout, "On Windows, restrict the folder to your account: icacls secrets /inheritance:r /grant:r \"%USERNAME%:(OI)(CI)F\"\n")
		}
	}
	fmt.Fprintln(stdout, "Next: read NEXT-STEPS.txt in that directory.")
	return 0
}

// TokenCommand implements `splicecache-server token`.
func TokenCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	id := fs.String("id", "", "credential name")
	role := fs.String("role", "reader", "reader, operator or admin")
	tenant := fs.String("tenant", "default", "tenant the credential belongs to")
	group := fs.String("group", "default", "access group inside the tenant")
	namespaces := fs.String("namespaces", "default", "comma-separated namespaces, or *")
	credFile := fs.String("credentials-file", "", "credentials file to append the digest to")
	out := fs.String("out", "", "file to write the token to (owner-only)")
	print := fs.Bool("print", false, "print the token instead of writing --out")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	bad := func(msg string) int { fmt.Fprintln(stderr, "token: "+msg); return 2 }
	if *id == "" || strings.ContainsAny(*id, " \t") {
		return bad("--id is required and must not contain spaces")
	}
	if _, ok := core.ParseRole(*role); !ok {
		return bad("--role must be reader, operator or admin")
	}
	for _, v := range []string{*tenant, *group, *namespaces} {
		if v == "" || strings.ContainsAny(v, " \t") {
			return bad("--tenant, --group and --namespaces must be non-empty and contain no spaces")
		}
	}
	if *credFile == "" {
		return bad("--credentials-file is required")
	}
	if *out == "" && !*print {
		return bad("give --out FILE to store the token, or --print to show it once")
	}
	token := api.NewToken()
	line := api.CredentialLine(*id, *role, *tenant, *group, strings.Split(*namespaces, ","), token)
	if raw, err := os.ReadFile(*credFile); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			if f := strings.Fields(l); len(f) > 0 && f[0] == *id {
				return bad("a credential named " + *id + " already exists in " + *credFile + "; remove that line first to rotate it")
			}
		}
	}
	f, err := os.OpenFile(*credFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return bad(err.Error())
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		f.Close()
		return bad(err.Error())
	}
	f.Close()
	if *out != "" {
		if err := os.WriteFile(*out, []byte(token+"\n"), 0o600); err != nil {
			return bad(err.Error())
		}
		fmt.Fprintf(stdout, "credential %q (%s) added to %s; token written to %s\n", *id, *role, *credFile, *out)
	} else {
		fmt.Fprintln(stdout, token)
	}
	fmt.Fprintln(stderr, "A running server picks the new credential up within a few seconds.")
	return 0
}

type finding struct {
	Status string `json:"status"` // PASS, WARN, FAIL
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

type checker struct{ list []finding }

func (c *checker) add(status, name, detail, fix string) {
	c.list = append(c.list, finding{status, name, detail, fix})
}

func portFree(host string, port int) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return ln.Close()
}

func readEnvFile(path string) map[string]string {
	out := map[string]string{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		if eq := strings.IndexByte(line, '='); eq > 0 {
			out[strings.TrimSpace(line[:eq])] = strings.Trim(strings.TrimSpace(line[eq+1:]), `"'`)
		}
	}
	return out
}

// interpolate resolves ${VAR}, ${VAR:-default} and ${VAR:?message}.
func interpolate(s string, vars map[string]string) (string, error) {
	var b strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			b.WriteString(s)
			return b.String(), nil
		}
		j := strings.IndexByte(s[i:], '}')
		if j < 0 {
			b.WriteString(s)
			return b.String(), nil
		}
		b.WriteString(s[:i])
		expr := s[i+2 : i+j]
		s = s[i+j+1:]
		name, def, required := expr, "", ""
		if k := strings.Index(expr, ":-"); k >= 0 {
			name, def = expr[:k], expr[k+2:]
		} else if k := strings.Index(expr, ":?"); k >= 0 {
			name, required = expr[:k], expr[k+2:]
		}
		v := vars[name]
		switch {
		case v != "":
			b.WriteString(v)
		case required != "":
			return "", fmt.Errorf("%s is not set (%s)", name, required)
		default:
			b.WriteString(def)
		}
	}
}

// CheckCommand implements `splicecache-server check`. It runs before anything
// is started, so it validates files, permissions, images and ports only; it
// never needs container names to resolve. Connectivity and real model
// behaviour are the doctor's job once the services are up.
func CheckCommand(args []string, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", os.Getenv("SPLICECACHE_CONFIG"), "configuration file")
	profile := fs.String("profile", "local", "local or compose")
	composeProfile := fs.String("compose-profile", "", "Compose profile that will be started (default: the configuration's mode)")
	asJSON := fs.Bool("json", false, "print findings as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *cfgPath == "" {
		fmt.Fprintln(stderr, "check: --config is required")
		return 2
	}
	if *profile != "local" && *profile != "compose" {
		fmt.Fprintf(stderr, "check: unknown profile %q (local, compose)\n", *profile)
		return 2
	}
	c := &checker{}
	var cleanEnv []string
	if *profile == "local" {
		cleanEnv = env
	}
	cfg, err := config.Load(*cfgPath, cleanEnv, nil)
	if err != nil {
		var ce *config.Error
		if errors.As(err, &ce) {
			for _, p := range ce.Problems {
				c.add("FAIL", "configuration: "+p.Key, p.Message, p.Fix)
			}
		} else {
			c.add("FAIL", "configuration", err.Error(), "")
		}
		return report(c, *asJSON, stdout)
	}
	c.add("PASS", "configuration", fmt.Sprintf("schema %d, mode %s", cfg.Version, cfg.Mode), "")
	for _, p := range cfg.Validate() {
		if p.Warning {
			c.add("WARN", "configuration: "+p.Key, p.Message, p.Fix)
		}
	}
	base := filepath.Dir(*cfgPath)
	if *profile == "compose" {
		active := *composeProfile
		if active == "" {
			active = cfg.Mode
		}
		checkCompose(c, cfg, base, active)
	} else {
		checkLocal(c, cfg)
	}
	return report(c, *asJSON, stdout)
}

func report(c *checker, asJSON bool, stdout io.Writer) int {
	fails, warns := 0, 0
	for _, f := range c.list {
		switch f.Status {
		case "FAIL":
			fails++
		case "WARN":
			warns++
		}
	}
	if asJSON {
		raw, _ := json.MarshalIndent(map[string]any{"ok": fails == 0, "failed": fails, "warnings": warns, "checks": c.list}, "", "  ")
		fmt.Fprintln(stdout, string(raw))
	} else {
		for _, f := range c.list {
			line := fmt.Sprintf("%-4s  %s", f.Status, f.Name)
			if f.Detail != "" {
				line += " - " + f.Detail
			}
			fmt.Fprintln(stdout, line)
			if f.Fix != "" && f.Status != "PASS" {
				fmt.Fprintln(stdout, "      fix: "+f.Fix)
			}
		}
		fmt.Fprintf(stdout, "\n%d checks, %d failed, %d warnings\n", len(c.list), fails, warns)
	}
	if fails > 0 {
		return 6
	}
	return 0
}

func secretFile(c *checker, name, path string) {
	if path == "" {
		return
	}
	st, err := os.Stat(path)
	switch {
	case err != nil:
		c.add("FAIL", name, path+" does not exist", "splicecache-server init --dir "+filepath.Dir(filepath.Dir(path)))
	case st.Size() == 0:
		c.add("FAIL", name, path+" is empty", "")
	default:
		if _, err := config.ReadSecretFile(path); err != nil {
			c.add("FAIL", name, err.Error(), "chmod 600 "+path)
		} else {
			c.add("PASS", name, "present and not readable by other users", "")
		}
	}
}

func checkLocal(c *checker, cfg *config.Config) {
	secretFile(c, "auth.credentials_file", cfg.Auth.CredentialsFile)
	secretFile(c, "auth.scope_secret_file", cfg.Auth.ScopeSecretFile)
	secretFile(c, "storage.url_file", cfg.Storage.URLFile)
	secretFile(c, "inference.api_key_file", cfg.Inference.APIKeyFile)
	secretFile(c, "semantic.api_key_file", cfg.Semantic.APIKeyFile)
	if cfg.Auth.CredentialsFile != "" {
		if _, err := api.NewAuthn(cfg.Auth.CredentialsFile); err != nil {
			c.add("FAIL", "credentials format", err.Error(), "each line: id role tenant group namespaces sha256:<digest>")
		}
	}
	for _, f := range []struct{ name, path string }{{"catalog.file", cfg.Catalog.File}, {"semantic.policy_file", cfg.Semantic.PolicyFile},
		{"server.tls_cert_file", cfg.Server.TLSCertFile}, {"server.tls_key_file", cfg.Server.TLSKeyFile}} {
		if f.path == "" {
			continue
		}
		if _, err := os.Stat(f.path); err != nil {
			c.add("FAIL", f.name, f.path+" does not exist", "")
		} else {
			c.add("PASS", f.name, f.path, "")
		}
	}
	if cfg.Catalog.File != "" {
		if _, err := source.Load(cfg.Catalog.File); err != nil {
			c.add("FAIL", "catalog contents", err.Error(), "")
		}
	}
	ports := []struct {
		name, host string
		port       int
		on         bool
	}{{"server.port", cfg.Server.Bind, cfg.Server.Port, true}, {"server.admin_port", cfg.AdminBindOrDefault(), cfg.Server.AdminPort, true},
		{"resp.port", cfg.RespBindOrDefault(), cfg.Resp.Port, cfg.Resp.Enabled}}
	for _, p := range ports {
		if !p.on {
			continue
		}
		if err := portFree(p.host, p.port); err != nil {
			c.add("FAIL", p.name, fmt.Sprintf("port %d on %s cannot be bound: %v", p.port, p.host, err), "stop whatever uses it, or choose another port")
		} else {
			c.add("PASS", p.name, fmt.Sprintf("%s:%d is free", p.host, p.port), "")
		}
	}
}

func checkCompose(c *checker, cfg *config.Config, base, composeProfile string) {
	composePath := filepath.Join(base, "compose.yaml")
	raw, err := os.ReadFile(composePath)
	if err != nil {
		c.add("FAIL", "compose file", composePath+" not found", "splicecache-server init --profile "+cfg.Mode+" --dir "+base)
		return
	}
	// The generated file uses one YAML anchor for settings shared by two
	// services; resolve it textually so the rest can be read as plain YAML.
	doc, err := yamlite.Parse(expandAnchors(raw))
	if err != nil {
		c.add("FAIL", "compose file", "cannot be read: "+err.Error(), "")
		return
	}
	root, _ := doc.(map[string]any)
	services, _ := root["services"].(map[string]any)
	if services["splicecache"] == nil && services["splicecache-demo"] == nil {
		c.add("FAIL", "compose file", "no splicecache service", "")
		return
	}
	c.add("PASS", "compose file", composePath, "")

	vars := readEnvFile(filepath.Join(base, ".env"))
	if len(vars) == 0 {
		c.add("WARN", ".env", "not found; Compose will use the defaults in compose.yaml", "cp .env.example .env")
	}
	for _, kv := range os.Environ() {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			if _, ok := vars[kv[:eq]]; !ok {
				vars[kv[:eq]] = kv[eq+1:]
			}
		}
	}
	active := func(svc map[string]any) bool {
		profiles, _ := svc["profiles"].([]any)
		for _, p := range profiles {
			if p == composeProfile {
				return true
			}
		}
		return len(profiles) == 0
	}

	// Secrets declared in the Compose file and the config keys that use them.
	declared := map[string]string{}
	secrets, _ := root["secrets"].(map[string]any)
	for name, v := range secrets {
		if m, _ := v.(map[string]any); m != nil {
			if f, _ := m["file"].(string); f != "" {
				declared[name] = filepath.Join(base, f)
			}
		}
	}
	if cfg.Mode != config.ModeDemo {
		for _, k := range []struct{ key, path string }{{"auth.credentials_file", cfg.Auth.CredentialsFile}, {"auth.scope_secret_file", cfg.Auth.ScopeSecretFile},
			{"storage.url_file", cfg.Storage.URLFile}, {"inference.api_key_file", cfg.Inference.APIKeyFile}, {"semantic.api_key_file", cfg.Semantic.APIKeyFile}} {
			if k.path == "" {
				continue
			}
			name := strings.TrimPrefix(k.path, "/run/secrets/")
			host, ok := declared[name]
			if !ok || name == k.path {
				c.add("FAIL", k.key, k.path+" is not provided by any secret in compose.yaml", "declare the secret under \"secrets:\" and list it on the splicecache service")
				continue
			}
			secretFile(c, k.key, host)
		}
		if host, ok := declared["splicecache_auth"]; ok {
			if _, err := api.NewAuthn(host); err != nil {
				c.add("FAIL", "credentials format", err.Error(), "each line: id role tenant group namespaces sha256:<digest>")
			}
		}
		for _, name := range []string{"store_auth", "admin_token"} {
			if host, ok := declared[name]; ok {
				secretFile(c, "secret "+name, host)
			}
		}
	}

	names := make([]string, 0, len(services))
	for n := range services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		svc, _ := services[name].(map[string]any)
		if svc == nil || !active(svc) {
			continue
		}
		// Image versions.
		if img, _ := svc["image"].(string); img != "" {
			resolved, err := interpolate(img, vars)
			tag := ""
			if i := strings.LastIndexByte(resolved, ':'); i > strings.LastIndexByte(resolved, '/') {
				tag = resolved[i+1:]
			}
			switch {
			case err != nil:
				c.add("FAIL", "image of "+name, err.Error(), "set it in .env")
			case strings.HasPrefix(resolved, "set-") || resolved == "":
				c.add("FAIL", "image of "+name, "no image chosen", "set the image variable in .env to a version you verified")
			case strings.Contains(resolved, "@sha256:"):
				c.add("PASS", "image of "+name, resolved+" (pinned by digest)", "")
			case tag == "" || tag == "latest":
				c.add("FAIL", "image of "+name, resolved+" is not pinned to a version", "use an explicit version tag or a digest")
			default:
				c.add("PASS", "image of "+name, resolved, "")
			}
		}
		// Bind-mounted paths.
		vols, _ := svc["volumes"].([]any)
		for _, v := range vols {
			spec, _ := v.(string)
			spec, err := interpolate(spec, vars)
			if err != nil {
				c.add("FAIL", "volume of "+name, err.Error(), "")
				continue
			}
			hostPath := strings.SplitN(spec, ":", 2)[0]
			if !strings.HasPrefix(hostPath, ".") && !strings.HasPrefix(hostPath, "/") {
				continue // a named volume
			}
			full := hostPath
			if !filepath.IsAbs(full) {
				full = filepath.Join(base, hostPath)
			}
			st, err := os.Stat(full)
			switch {
			case err != nil:
				c.add("FAIL", "volume of "+name, full+" does not exist", "create it, or run splicecache-server init again")
			case strings.Contains(spec, ":/models") && st.IsDir():
				entries, _ := os.ReadDir(full)
				if len(entries) == 0 {
					c.add("FAIL", "model directory", full+" is empty", "place the model folders \"instruct\" and \"embed\" there, or use a remote engine")
				} else {
					c.add("PASS", "model directory", full, "")
				}
			default:
				c.add("PASS", "volume of "+name, full, "")
			}
		}
		// Published ports.
		ports, _ := svc["ports"].([]any)
		for _, p := range ports {
			spec, _ := p.(string)
			spec, err := interpolate(spec, vars)
			if err != nil {
				c.add("FAIL", "port of "+name, err.Error(), "")
				continue
			}
			parts := strings.Split(spec, ":")
			host, hostPort := "0.0.0.0", ""
			switch len(parts) {
			case 3:
				host, hostPort = parts[0], parts[1]
			case 2:
				hostPort = parts[0]
			default:
				continue
			}
			n, err := strconv.Atoi(hostPort)
			if err != nil {
				c.add("FAIL", "port of "+name, "cannot read published port in "+spec, "")
				continue
			}
			if host != "127.0.0.1" && host != "localhost" && host != "::1" {
				c.add("WARN", "port of "+name, fmt.Sprintf("%d is published on %s, beyond loopback", n, host), "keep SPLICECACHE_PUBLISH=127.0.0.1 unless TLS and authentication are in front")
			}
			if err := portFree(host, n); err != nil {
				c.add("FAIL", "port of "+name, fmt.Sprintf("host port %d on %s is not free", n, host), "stop whatever uses it, or change it in .env")
			} else {
				c.add("PASS", "port of "+name, fmt.Sprintf("%s:%d is free", host, n), "")
			}
		}
	}
	if cfg.Mode != config.ModeDemo && cfg.Server.Bind != "0.0.0.0" && cfg.Server.Bind != "::" {
		c.add("FAIL", "server.bind", cfg.Server.Bind+" is not reachable from the container's published port", "set server.bind: 0.0.0.0 (the host still publishes on loopback)")
	}
}

// expandAnchors resolves the single "x-app: &app ... <<: *app" pair used by
// the generated Compose file, which the minimal YAML reader does not support.
func expandAnchors(raw []byte) []byte {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	var shared []string
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, "x-app:") {
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], " ") || strings.TrimSpace(lines[i+1]) == "") {
				i++
				if strings.TrimSpace(lines[i]) != "" {
					shared = append(shared, lines[i])
				}
			}
			continue
		}
		if strings.TrimSpace(line) == "<<: *app" {
			// Keys the service sets itself take precedence over shared ones.
			indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
			own := map[string]bool{}
			for j := i + 1; j < len(lines); j++ {
				l := lines[j]
				if strings.TrimSpace(l) == "" {
					continue
				}
				if !strings.HasPrefix(l, indent) {
					break
				}
				if rest := l[len(indent):]; rest != "" && rest[0] != ' ' && rest[0] != '-' {
					own[strings.SplitN(rest, ":", 2)[0]] = true
				}
			}
			skip := false
			for _, s := range shared {
				body := strings.TrimPrefix(s, "  ")
				if body != "" && body[0] != ' ' && body[0] != '-' {
					skip = own[strings.SplitN(body, ":", 2)[0]]
				}
				if !skip {
					out = append(out, indent+body)
				}
			}
			continue
		}
		out = append(out, line)
	}
	return []byte(strings.Join(out, "\n"))
}
