package scaffold

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/snclabs/splice-cache/internal/api"
	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/yamlite"
)

func initDir(t *testing.T, args ...string) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "배포 dir") // spaces and Korean in the path
	var out, errOut bytes.Buffer
	if code := InitCommand(append(args, "--dir", dir), &out, &errOut); code != 0 {
		t.Fatalf("init exit %d: %s", code, errOut.String())
	}
	return dir, out.String()
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// What init writes must be accepted by the server it ships with.
func TestInitProducesAValidDeployment(t *testing.T) {
	for _, profile := range []string{"standard", "full"} {
		dir, out := initDir(t, "--profile", profile)
		cfg, err := config.Load(filepath.Join(dir, "splicecache.yaml"), nil, nil)
		if err != nil {
			t.Fatalf("%s: generated configuration rejected: %v", profile, err)
		}
		if cfg.Mode != profile || !cfg.Auth.Required || cfg.Storage.Backend != "remote" || cfg.Server.Bind != "0.0.0.0" {
			t.Errorf("%s: %+v", profile, cfg)
		}
		if profile == "full" && (cfg.Inference.PrefixCache != "required" || cfg.Semantic.Embedder != "http") {
			t.Errorf("full: %+v %+v", cfg.Inference, cfg.Semantic)
		}
		// Secrets: present, owner-only, never echoed.
		admin := strings.TrimSpace(read(t, filepath.Join(dir, "secrets", "admin_token")))
		password := strings.TrimSpace(read(t, filepath.Join(dir, "secrets", "store_password")))
		for _, secret := range []string{admin, password, strings.TrimSpace(read(t, filepath.Join(dir, "secrets", "splicecache_scope")))} {
			if len(secret) < 32 || strings.Contains(out, secret) {
				t.Errorf("%s: a secret is too short or was printed", profile)
			}
		}
		if runtime.GOOS != "windows" {
			for _, name := range []string{"admin_token", "reader_token", "store_password", "store_url", "store_auth.conf", "splicecache_auth", "splicecache_scope"} {
				st, err := os.Stat(filepath.Join(dir, "secrets", name))
				if err != nil || st.Mode().Perm() != 0o600 {
					t.Errorf("%s: secrets/%s mode %v err %v", profile, name, st.Mode().Perm(), err)
				}
			}
		}
		// The credentials file holds digests that match the generated tokens, never the tokens.
		creds := read(t, filepath.Join(dir, "secrets", "splicecache_auth"))
		if strings.Contains(creds, admin) {
			t.Errorf("%s: the credentials file holds a usable token", profile)
		}
		auth, err := api.NewAuthn(filepath.Join(dir, "secrets", "splicecache_auth"))
		if err != nil {
			t.Fatal(err)
		}
		if p, ok := auth.Authenticate(admin); !ok || p.Role.String() != "admin" {
			t.Errorf("%s: the generated admin token does not authenticate", profile)
		}
		if !strings.Contains(read(t, filepath.Join(dir, "secrets", "store_url")), password) || !strings.Contains(read(t, filepath.Join(dir, "secrets", "store_auth.conf")), password) {
			t.Errorf("%s: the store URL, its password and the server password file disagree", profile)
		}
		// The Compose file is readable and declares every secret the configuration uses.
		doc, err := yamlite.Parse(expandAnchors([]byte(read(t, filepath.Join(dir, "compose.yaml")))))
		if err != nil {
			t.Fatalf("%s: compose.yaml: %v", profile, err)
		}
		root := doc.(map[string]any)
		secrets := root["secrets"].(map[string]any)
		for _, name := range []string{"splicecache_auth", "splicecache_scope", "store_url", "store_auth", "admin_token"} {
			if secrets[name] == nil {
				t.Errorf("%s: compose.yaml does not declare secret %s", profile, name)
			}
		}
		services := root["services"].(map[string]any)
		app := services["splicecache"].(map[string]any)
		if app["read_only"] != true || app["image"] == nil || app["healthcheck"] == nil {
			t.Errorf("%s: the shared service settings were not merged: %v", profile, app)
		}
		for _, port := range app["ports"].([]any) {
			if !strings.HasPrefix(port.(string), "${SPLICECACHE_PUBLISH:-127.0.0.1}:") {
				t.Errorf("%s: port %v is not published on loopback by default", profile, port)
			}
		}
		for _, internal := range []string{"store", "engine", "embed"} {
			if svc, _ := services[internal].(map[string]any); svc != nil && svc["ports"] != nil {
				t.Errorf("%s: %s publishes a port on the host", profile, internal)
			}
		}
	}
}

// Running init again keeps every existing file, secrets above all.
func TestInitKeepsExistingFiles(t *testing.T) {
	dir, _ := initDir(t, "--profile", "standard")
	token := read(t, filepath.Join(dir, "secrets", "admin_token"))
	os.WriteFile(filepath.Join(dir, "splicecache.yaml"), []byte("version: 1\n# edited by the operator\n"), 0o644)
	os.Remove(filepath.Join(dir, "store.conf"))
	os.Remove(filepath.Join(dir, "secrets", "reader_token")) // one file of a linked set missing

	var out, errOut bytes.Buffer
	if code := InitCommand([]string{"--profile", "standard", "--dir", dir}, &out, &errOut); code != 0 {
		t.Fatal(errOut.String())
	}
	if read(t, filepath.Join(dir, "secrets", "admin_token")) != token {
		t.Error("an existing token was replaced")
	}
	if !strings.Contains(read(t, filepath.Join(dir, "splicecache.yaml")), "edited by the operator") {
		t.Error("an edited configuration was overwritten")
	}
	if _, err := os.Stat(filepath.Join(dir, "store.conf")); err != nil {
		t.Error("a missing non-secret file was not restored")
	}
	// A new reader token would not match the digest already in the credentials file.
	if _, err := os.Stat(filepath.Join(dir, "secrets", "reader_token")); err == nil {
		t.Error("a token was regenerated although its digest file was kept")
	}
	if !strings.Contains(out.String(), "kept     secrets/admin_token") {
		t.Errorf("kept files are not reported: %s", out.String())
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

func runCheck(t *testing.T, args ...string) (int, map[string]string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := CheckCommand(append(args, "--json"), nil, &out, &errOut)
	var rep struct {
		Checks []finding `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("check output: %s %s", out.String(), errOut.String())
	}
	// Several findings may share a name (one per volume, per port): keep the worst.
	rank := map[string]int{"PASS": 0, "WARN": 1, "FAIL": 2}
	status := map[string]string{}
	for _, f := range rep.Checks {
		if prev, seen := status[f.Name]; !seen || rank[f.Status] > rank[prev] {
			status[f.Name] = f.Status
		}
	}
	return code, status
}

// check runs before anything is started: it must pass on a fresh directory
// without resolving any container name, and catch what would stop the start.
func TestCheckCompose(t *testing.T) {
	dir, _ := initDir(t, "--profile", "standard")
	cfg := filepath.Join(dir, "splicecache.yaml")
	// A fresh directory names no store image: that is the one thing the operator must choose.
	code, status := runCheck(t, "--config", cfg, "--profile", "compose")
	if code != 6 || status["image of store"] != "FAIL" {
		t.Fatalf("a missing store image was not reported: exit %d, %v", code, status)
	}
	envFile := filepath.Join(dir, ".env")
	os.WriteFile(envFile, []byte(strings.Replace(read(t, envFile), "STORE_IMAGE=", "STORE_IMAGE=registry.example/store:1.2.3", 1)), 0o600)
	if code, status = runCheck(t, "--config", cfg, "--profile", "compose"); code != 0 {
		t.Fatalf("the directory failed the check after an image was chosen: %v", status)
	}
	for _, name := range []string{"configuration", "compose file", "auth.credentials_file", "storage.url_file", "image of store", "image of splicecache"} {
		if status[name] != "PASS" {
			t.Errorf("%s = %q", name, status[name])
		}
	}
	// A world-readable secret, an unpinned image and a missing mount are caught.
	if runtime.GOOS != "windows" {
		os.Chmod(filepath.Join(dir, "secrets", "store_url"), 0o644)
	}
	env := read(t, filepath.Join(dir, ".env"))
	os.WriteFile(filepath.Join(dir, ".env"), []byte(strings.Replace(env, "STORE_IMAGE=registry.example/store:1.2.3", "STORE_IMAGE=registry.example/store:latest", 1)), 0o600)
	os.Remove(filepath.Join(dir, "catalog.yaml"))
	code, status = runCheck(t, "--config", cfg, "--profile", "compose")
	if code != 6 || status["image of store"] != "FAIL" || status["volume of splicecache"] != "FAIL" {
		t.Errorf("exit %d, %v", code, status)
	}
	if runtime.GOOS != "windows" && status["storage.url_file"] != "FAIL" {
		t.Errorf("a world-readable secret passed: %v", status)
	}
	// A broken configuration is reported, with exit status 6.
	os.WriteFile(cfg, []byte("version: 1\nmode: standard\nbogus: true\n"), 0o644)
	if code, status = runCheck(t, "--config", cfg, "--profile", "compose"); code != 6 || status["configuration: bogus"] != "FAIL" {
		t.Errorf("exit %d, %v", code, status)
	}
}

func TestCheckFullProfileNeedsAnEngineImageAndModels(t *testing.T) {
	dir, _ := initDir(t, "--profile", "full")
	code, status := runCheck(t, "--config", filepath.Join(dir, "splicecache.yaml"), "--profile", "compose")
	if code != 6 || status["image of engine"] != "FAIL" || status["model directory"] != "FAIL" {
		t.Errorf("a full profile without an engine image and models passed: exit %d, %v", code, status)
	}
}

func TestHostLayoutAndLocalCheck(t *testing.T) {
	dir, _ := initDir(t, "--profile", "standard", "--layout", "host")
	cfg, err := config.Load(filepath.Join(dir, "splicecache.yaml"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Bind != "127.0.0.1" || !strings.HasPrefix(cfg.Auth.CredentialsFile, filepath.ToSlash(dir)) {
		t.Errorf("host layout should use loopback and paths inside the directory: %+v %+v", cfg.Server, cfg.Auth)
	}
	if !strings.Contains(read(t, filepath.Join(dir, "store.conf")), "dir "+filepath.ToSlash(filepath.Join(dir, "data", "store"))) {
		t.Error("store.conf does not point at the generated data directory")
	}
	// Free ports so the check does not depend on what else runs on this machine.
	body := strings.Replace(read(t, filepath.Join(dir, "splicecache.yaml")), "port: 7410", "port: "+freePort(t), 1)
	body = strings.Replace(body, "admin_port: 7412", "admin_port: "+freePort(t), 1)
	os.WriteFile(filepath.Join(dir, "splicecache.yaml"), []byte(body), 0o644)
	if code, status := runCheck(t, "--config", filepath.Join(dir, "splicecache.yaml"), "--profile", "local"); code != 0 {
		t.Errorf("exit %d, %v", code, status)
	}
}

func TestTokenCommand(t *testing.T) {
	dir := t.TempDir()
	creds, tokenFile := filepath.Join(dir, "auth"), filepath.Join(dir, "alice.token")
	var out, errOut bytes.Buffer
	args := []string{"--id", "alice", "--role", "operator", "--tenant", "acme", "--group", "eng", "--namespaces", "prod,staging", "--credentials-file", creds, "--out", tokenFile}
	if code := TokenCommand(args, &out, &errOut); code != 0 {
		t.Fatal(errOut.String())
	}
	token := strings.TrimSpace(read(t, tokenFile))
	if strings.Contains(out.String(), token) || strings.Contains(read(t, creds), token) {
		t.Error("the token leaked to the output or into the credentials file")
	}
	auth, err := api.NewAuthn(creds)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := auth.Authenticate(token)
	if !ok || p.ID != "alice" || p.Role.String() != "operator" || p.Tenant != "acme" || !p.Allows("staging") || p.Allows("other") {
		t.Errorf("%+v %v", p, ok)
	}
	if code := TokenCommand(args, &out, &errOut); code != 2 {
		t.Error("a second credential with the same name was added")
	}
	if code := TokenCommand([]string{"--id", "bob", "--role", "root", "--credentials-file", creds, "--print"}, &out, &errOut); code != 2 {
		t.Error("an unknown role was accepted")
	}
	if code := TokenCommand([]string{"--id", "bob", "--credentials-file", creds}, &out, &errOut); code != 2 {
		t.Error("a token was created with nowhere to put it")
	}
}

func TestInterpolate(t *testing.T) {
	vars := map[string]string{"A": "x", "EMPTY": ""}
	for in, want := range map[string]string{"${A}": "x", "${B:-d}": "d", "${A:-d}:${B:-7410}:7410": "x:7410:7410", "${EMPTY:-fallback}": "fallback", "plain": "plain"} {
		if got, err := interpolate(in, vars); err != nil || got != want {
			t.Errorf("%q -> %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := interpolate("${MISSING:?set it}", vars); err == nil || !strings.Contains(err.Error(), "set it") {
		t.Errorf("a required variable was not enforced: %v", err)
	}
}
