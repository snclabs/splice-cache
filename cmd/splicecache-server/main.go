// Command splicecache-server runs the SpliceCache server.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/snclabs/splice-cache/internal/api"
	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/core"
	"github.com/snclabs/splice-cache/internal/engine"
	"github.com/snclabs/splice-cache/internal/local"
	"github.com/snclabs/splice-cache/internal/ops"
	"github.com/snclabs/splice-cache/internal/scaffold"
	"github.com/snclabs/splice-cache/internal/semantic"
	"github.com/snclabs/splice-cache/internal/source"
	"github.com/snclabs/splice-cache/internal/store"
	"github.com/snclabs/splice-cache/internal/version"
)

const usage = `splicecache-server - standalone partial-result cache server

Usage:
  splicecache-server [run] [options]     start the server (demo mode by default)
  splicecache-server init  --profile demo|standard|full --dir DIR
  splicecache-server check --config FILE [--profile local|compose]
  splicecache-server token --id ID --role reader|operator|admin --credentials-file FILE
  splicecache-server version [--json]

Run options:
  --config FILE       configuration file (or SPLICECACHE_CONFIG)
  --mode MODE         demo, standard or full
  --bind ADDR         address to listen on            (default 127.0.0.1)
  --port N            API port                        (default 7410)
  --admin-port N      diagnostics port                (default 7412)
  --resp-port N       enable the RESP2 listener on N  (off by default)
  --catalog FILE      catalog of services, prices and documents
  --runtime-dir DIR   where the local CLI credential is written
  --log-format FMT    text or json

Settings are layered: options, then SPLICECACHE_* variables (nested keys use
a double underscore, e.g. SPLICECACHE_SERVER__PORT), then the file, then
built-in defaults.
`

// Exit codes shared with splicecache-cli.
const (
	exitOK         = 0
	exitUsage      = 2
	exitDenied     = 3
	exitDependency = 4
	exitTimeout    = 5
	exitValidation = 6
)

func main() {
	args := os.Args[1:]
	cmd := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "run":
		os.Exit(run(args))
	case "init":
		os.Exit(scaffold.InitCommand(args, os.Stdout, os.Stderr))
	case "check":
		os.Exit(scaffold.CheckCommand(args, os.Environ(), os.Stdout, os.Stderr))
	case "token":
		os.Exit(scaffold.TokenCommand(args, os.Stdout, os.Stderr))
	case "version":
		v := version.Get()
		if len(args) > 0 && args[0] == "--json" {
			fmt.Printf("{\"release\":%q,\"commit\":%q,\"build_date\":%q,\"go\":%q,\"os\":%q,\"arch\":%q,\"api\":%q,\"data_schema\":%d,\"config_schema\":%d}\n",
				v.Release, v.Commit, v.BuildDate, v.Go, v.OS, v.Arch, v.API, v.DataSchema, v.Config)
		} else {
			fmt.Printf("splicecache-server %s (commit %s, built %s, %s %s/%s)\ndata schema %d, config schema %d, API %s\n",
				v.Release, v.Commit, v.BuildDate, v.Go, v.OS, v.Arch, v.DataSchema, v.Config, v.API)
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(exitUsage)
	}
}

func run(args []string) int {
	fs := flag.NewFlagSet("splicecache-server", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	cfgPath := fs.String("config", os.Getenv("SPLICECACHE_CONFIG"), "")
	mode := fs.String("mode", "", "")
	bind := fs.String("bind", "", "")
	port := fs.Int("port", 0, "")
	adminPort := fs.Int("admin-port", 0, "")
	respPort := fs.Int("resp-port", 0, "")
	catalogPath := fs.String("catalog", "", "")
	runtimeDir := fs.String("runtime-dir", "", "")
	logFormat := fs.String("log-format", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n\n%s", fs.Arg(0), usage)
		return exitUsage
	}
	flags := config.Overrides{}
	set := func(k, v string) {
		if v != "" && v != "0" {
			flags[k] = v
		}
	}
	set("mode", *mode)
	set("server.bind", *bind)
	set("server.port", strconv.Itoa(*port))
	set("server.admin_port", strconv.Itoa(*adminPort))
	set("catalog.file", *catalogPath)
	set("server.runtime_dir", *runtimeDir)
	set("observability.log_format", *logFormat)
	if *respPort != 0 {
		flags["resp.enabled"], flags["resp.port"] = "true", strconv.Itoa(*respPort)
	}

	cfg, err := config.Load(*cfgPath, os.Environ(), flags)
	if err != nil {
		// A broken configuration stops the server. It never falls back to demo.
		var ce *config.Error
		if errors.As(err, &ce) {
			fmt.Fprintln(os.Stderr, "splicecache-server: the configuration is invalid; nothing was started")
			for _, p := range ce.Problems {
				fmt.Fprintln(os.Stderr, "  - "+p.String())
			}
		} else {
			fmt.Fprintln(os.Stderr, "splicecache-server:", err)
		}
		return exitUsage
	}
	if err := config.ApplySemanticPolicy(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "splicecache-server: semantic.policy_file: %v\n", err)
		return exitUsage
	}
	log := ops.NewLogger(os.Stderr, cfg.Observability.LogFormat)
	applied := ops.ApplyResources(cfg.Resources)

	// Secrets.
	var secret []byte
	if cfg.Auth.ScopeSecretFile != "" {
		s, err := config.ReadSecretFile(cfg.Auth.ScopeSecretFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "splicecache-server: auth.scope_secret_file: %v\n", err)
			return exitUsage
		}
		if len(s) < 32 {
			fmt.Fprintln(os.Stderr, "splicecache-server: auth.scope_secret_file must hold at least 32 characters (fix: splicecache-server init --dir <dir>)")
			return exitUsage
		}
		secret = []byte(s)
	} else {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			fmt.Fprintln(os.Stderr, "splicecache-server:", err)
			return exitDependency
		}
	}

	catalog := source.Demo()
	catalogName := "built-in demonstration catalog"
	if cfg.Catalog.File != "" {
		c, err := source.Load(cfg.Catalog.File)
		if err != nil {
			fmt.Fprintf(os.Stderr, "splicecache-server: catalog.file: %v\n", err)
			return exitUsage
		}
		catalog, catalogName = c, cfg.Catalog.File
	}

	// Result store.
	var st store.Store
	persistence := "none (memory; cleared on exit)"
	switch cfg.Storage.Backend {
	case "memory":
		m := store.NewMemory()
		m.SetBudget(applied.CacheMemory)
		st = m
	case "remote":
		url := cfg.Storage.URL
		if cfg.Storage.URLFile != "" {
			if url, err = config.ReadSecretFile(cfg.Storage.URLFile); err != nil {
				fmt.Fprintf(os.Stderr, "splicecache-server: storage.url_file: %v\n", err)
				return exitUsage
			}
		}
		r, err := store.NewRemote(store.RemoteOptions{URL: url, Prefix: cfg.Storage.Prefix, PoolSize: cfg.Storage.PoolSize,
			Timeout: time.Duration(cfg.Storage.TimeoutMs) * time.Millisecond, MaxEntry: cfg.Storage.MaxEntryBytes})
		if err != nil {
			fmt.Fprintln(os.Stderr, "splicecache-server:", err)
			return exitUsage
		}
		st = r
		persistence = "remote store"
	}
	defer st.Close()

	// Authentication.
	auth, err := api.NewAuthn(cfg.Auth.CredentialsFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "splicecache-server: auth.credentials_file: %v\n", err)
		return exitUsage
	}
	if cfg.Auth.CredentialsFile != "" {
		if _, err := config.ReadSecretFile(cfg.Auth.CredentialsFile); err != nil && strings.Contains(err.Error(), "readable by other users") {
			fmt.Fprintf(os.Stderr, "splicecache-server: auth.credentials_file: %v\n", err)
			return exitUsage
		}
	}

	// Model engine and embeddings.
	var eng engine.Engine
	engineDesc := "none"
	if cfg.Inference.Engine != "none" {
		key := ""
		if cfg.Inference.APIKeyFile != "" {
			if key, err = config.ReadSecretFile(cfg.Inference.APIKeyFile); err != nil {
				fmt.Fprintf(os.Stderr, "splicecache-server: inference.api_key_file: %v\n", err)
				return exitUsage
			}
		}
		eng = &engine.Chat{Kind: cfg.Inference.Engine, BaseURL: cfg.Inference.BaseURL, ModelName: cfg.Inference.Model, Key: key,
			MetricsURL: cfg.Inference.MetricsURL, Client: &http.Client{Timeout: time.Duration(cfg.Inference.TimeoutMs) * time.Millisecond}}
		engineDesc = cfg.Inference.Engine + " " + cfg.Inference.Model + " at " + cfg.Inference.BaseURL
	}
	var emb semantic.Embedder
	embDesc := "off"
	if cfg.Semantic.Enabled {
		switch cfg.Semantic.Embedder {
		case "builtin":
			emb, embDesc = semantic.Lexical{}, "built-in lexical"
		case "http":
			key := ""
			if cfg.Semantic.APIKeyFile != "" {
				if key, err = config.ReadSecretFile(cfg.Semantic.APIKeyFile); err != nil {
					fmt.Fprintf(os.Stderr, "splicecache-server: semantic.api_key_file: %v\n", err)
					return exitUsage
				}
			}
			emb = &semantic.Remote{URL: cfg.Semantic.EmbeddingsURL, Name: cfg.Semantic.EmbeddingModel, Key: key,
				Client: &http.Client{Timeout: time.Duration(cfg.Semantic.TimeoutMs) * time.Millisecond}}
			embDesc = cfg.Semantic.EmbeddingModel + " at " + cfg.Semantic.EmbeddingsURL
		}
	}

	audit, err := ops.NewAudit(cfg.Observability.AuditFile, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "splicecache-server: observability.audit_file: %v\n", err)
		return exitUsage
	}
	defer audit.Close()

	svc := core.New(core.Options{Config: cfg, Store: st, Catalog: catalog, Secret: secret, Embedder: emb, Engine: eng,
		Log: log, Audit: audit, TierSize: cfg.Storage.LocalTierBytes})
	srv := &api.Server{Svc: svc, Auth: auth, Log: log, Env: os.Environ(), Flags: flags}

	// Demo mode: unauthenticated local reads, and a generated admin credential
	// that only this user's CLI can read.
	runtimeFile := ""
	if cfg.Mode == config.ModeDemo && !cfg.Auth.Required {
		auth.AllowAnonymous(&core.Principal{ID: "anonymous", Role: core.RoleReader, Tenant: "local", Group: "local", Namespaces: []string{"demo", "*"}})
	}
	if err := srv.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "splicecache-server:", err)
		return exitUsage
	}
	if cfg.Mode == config.ModeDemo {
		token := api.NewToken()
		auth.Add(&core.Principal{ID: "local-admin", Role: core.RoleAdmin, Tenant: "local", Group: "local", Namespaces: []string{"demo", "*"}}, token)
		if dir, err := local.Dir(cfg.Server.RuntimeDir); err != nil {
			log.Warn("cannot write the local CLI credential; pass --credentials-file to the CLI", "error", err.Error())
		} else {
			runtimeFile = local.Path(dir, cfg.Server.Port)
			if err := local.Write(runtimeFile, local.Info{Addr: srv.MainAddr, AdminAddr: srv.AdminAddr, Token: token, PID: os.Getpid(), Mode: cfg.Mode}); err != nil {
				log.Warn("cannot write the local CLI credential", "error", err.Error())
				runtimeFile = ""
			}
		}
	}
	defer func() {
		if runtimeFile != "" {
			os.Remove(runtimeFile)
		}
	}()

	log.Info("SpliceCache starting", "version", version.Release, "mode", cfg.Mode, "pid", os.Getpid())
	log.Info("listening", "api", srv.MainAddr, "diagnostics", srv.AdminAddr, "resp", orOff(srv.RespAddr), "resp_io", orOff(srv.RespIO))
	log.Info("storage", "backend", cfg.Storage.Backend, "persistence", persistence, "read_consistency", cfg.Storage.ReadConsistency)
	log.Info("models", "engine", engineDesc, "prefix_reuse", cfg.Inference.PrefixCache, "embeddings", embDesc)
	log.Info("catalog", "source", catalogName, "services", len(catalog.Services), "regions", len(catalog.Regions), "documents", len(catalog.Docs))
	log.Info("resources", "cpu_threads", applied.CPUThreads, "memory_limit_bytes", applied.MemoryLimit, "memory_limit_source", applied.Source,
		"cache_memory_bytes", applied.CacheMemory, "max_connections", cfg.Resources.MaxConnections)
	log.Info("authentication", "required", cfg.Auth.Required, "credentials", auth.Count())
	if cfg.Mode == config.ModeDemo {
		log.Info("demo mode: built-in rules and fictional prices; nothing is persisted and no model is called")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go auth.Watch(stopWatch, func(err error) {
		log.Error("credentials file rejected; the previous table stays in use", "error", err.Error())
	})
	go svc.Housekeep(ctx, 15*time.Second)
	if cfg.Catalog.File != "" && cfg.Catalog.WatchIntervalS > 0 {
		go svc.WatchCatalog(ctx, cfg.Catalog.File, time.Duration(cfg.Catalog.WatchIntervalS)*time.Second)
	}
	go becomeReady(ctx, srv, svc, cfg, log)

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, shutdownSignals...)
	grace := time.Duration(cfg.Server.GracefulShutdownS) * time.Second
	select {
	case s := <-sig:
		log.Info("signal received; shutting down", "signal", s.String(), "grace_s", int(grace/time.Second))
	case g := <-srv.StopRequested():
		grace = g
		log.Info("shutdown requested; shutting down", "grace_s", int(grace/time.Second))
	}
	go func() {
		<-sig
		log.Warn("second signal; exiting immediately")
		if runtimeFile != "" {
			os.Remove(runtimeFile)
		}
		os.Exit(1)
	}()
	srv.Shutdown(grace)
	cancel()
	log.Info("stopped")
	return exitOK
}

func orOff(s string) string {
	if s == "" {
		return "off"
	}
	return s
}

// becomeReady waits, with a bound, for the dependencies the mode requires.
// In full mode the server is not ready until prefix reuse was observed on the
// live engine: a flag being set is not evidence.
func becomeReady(ctx context.Context, srv *api.Server, svc *core.Service, cfg *config.Config, log *ops.Logger) {
	deadline := time.Now().Add(time.Duration(cfg.Server.StartupWaitS) * time.Second)
	wait := 250 * time.Millisecond
	system := &core.Principal{ID: "startup", Role: core.RoleAdmin, Tenant: "system", Group: "system", Namespaces: []string{"*"}}
	for attempt := 1; ; attempt++ {
		reason := ""
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := svc.Store.Ping(pctx); err != nil {
			reason = "the result store is unreachable: " + err.Error()
		}
		cancel()
		if reason == "" && cfg.Mode == config.ModeFull {
			rep, e := svc.Doctor(ctx, system, true)
			switch {
			case e != nil:
				reason = e.Message
			case rep["ok"] != true:
				reason = "full mode needs every dependency verified; run: splicecache-cli doctor --strict"
				for _, c := range rep["checks"].([]core.Check) {
					if c.Required && c.Status != "PASS" {
						reason = c.Name + ": " + c.Detail
						break
					}
				}
			}
		}
		if reason == "" {
			srv.SetReady("")
			log.Info("ready", "attempts", attempt)
			return
		}
		srv.SetReady(reason)
		if attempt == 1 || time.Now().After(deadline) {
			log.Warn("not ready", "reason", reason, "attempt", attempt)
		}
		if time.Now().After(deadline) && wait < 30*time.Second {
			wait = 30 * time.Second // past the startup window: keep checking, slowly
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if wait < 5*time.Second {
			wait *= 2
		}
	}
}
