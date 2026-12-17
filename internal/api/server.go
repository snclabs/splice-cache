package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/core"
	"github.com/snclabs/splice-cache/internal/ops"
)

// Server owns the listeners of one SpliceCache process.
type Server struct {
	Svc   *core.Service
	Auth  *Authn
	Log   *ops.Logger
	Env   []string
	Flags config.Overrides

	main, admin *http.Server
	respLn      net.Listener
	events      *evServer // readiness-driven RESP serving, where supported
	// RespIO names how the RESP listener is served: "event-loop" or "goroutines".
	RespIO    string
	respConns sync.WaitGroup
	connMu    sync.Mutex
	conns     map[net.Conn]struct{}
	ready     atomic.Bool
	notReady  atomic.Pointer[string]
	stop      chan time.Duration
	stopOnce  sync.Once

	// Addresses actually bound, for callers that asked for port 0.
	MainAddr, AdminAddr, RespAddr string
}

// limited caps the number of connections one listener holds open.
type limited struct {
	net.Listener
	slots chan struct{}
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

func (l *limited) Accept() (net.Conn, error) {
	l.slots <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.slots }}, nil
}

func limit(ln net.Listener, n int) net.Listener {
	if n <= 0 {
		return ln
	}
	return &limited{Listener: ln, slots: make(chan struct{}, n)}
}

// listen binds an address and explains a conflict in plain terms.
func listen(what, host string, port int, flag string) (net.Listener, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	if errors.Is(err, syscall.EADDRINUSE) || strings.Contains(err.Error(), "address already in use") || strings.Contains(err.Error(), "Only one usage of each socket address") {
		return nil, fmt.Errorf("%s port %d on %s is already in use (is another splicecache-server running?); stop it or choose another port with %s", what, port, host, flag)
	}
	return nil, fmt.Errorf("cannot listen for %s on %s: %w", what, addr, err)
}

// Start binds every listener and begins serving.
func (s *Server) Start() error {
	cfg := s.Svc.Config()
	s.stop = make(chan time.Duration, 1)
	s.conns = map[net.Conn]struct{}{}
	why := "starting"
	s.notReady.Store(&why)

	mainLn, err := listen("the API", cfg.Server.Bind, cfg.Server.Port, "--port")
	if err != nil {
		return err
	}
	adminLn, err := listen("diagnostics", cfg.AdminBindOrDefault(), cfg.Server.AdminPort, "--admin-port")
	if err != nil {
		mainLn.Close()
		return err
	}
	if cfg.Resp.Enabled {
		ln, err := listen("the RESP listener", cfg.RespBindOrDefault(), cfg.Resp.Port, "--resp-port")
		if err != nil {
			mainLn.Close()
			adminLn.Close()
			return err
		}
		s.RespAddr = ln.Addr().String()
		s.respLn, s.RespIO = limit(ln, cfg.Resources.MaxConnections), "goroutines"
		if cfg.Resp.TLS {
			// Encrypted connections are served by goroutines; the I/O
			// threads work on plain sockets.
			cert, err := tls.LoadX509KeyPair(cfg.Server.TLSCertFile, cfg.Server.TLSKeyFile)
			if err != nil {
				mainLn.Close()
				adminLn.Close()
				ln.Close()
				return fmt.Errorf("server.tls_cert_file: %w", err)
			}
			s.respLn = tls.NewListener(s.respLn, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
			s.RespIO = "goroutines+tls"
		} else if eventLoopSupported && cfg.Resp.EventLoop != "off" {
			if es, err := startEventLoops(s, ln, cfg.Resp.IOThreads, cfg.Resources.MaxConnections); err == nil {
				s.respLn, s.events, s.RespIO = ln, es, "event-loop"
			} else {
				s.Log.Warn("event loop unavailable; serving RESP with goroutines", "error", err.Error())
			}
		}
	}
	s.MainAddr, s.AdminAddr = mainLn.Addr().String(), adminLn.Addr().String()

	onPanic := func(v any) { s.Log.Error("handler panic", "panic", fmt.Sprint(v)) }
	mk := func(h http.Handler) *http.Server {
		return &http.Server{
			Handler:           recoverer(h, onPanic),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       time.Duration(cfg.Resources.ReadTimeoutMs) * time.Millisecond,
			WriteTimeout:      time.Duration(cfg.Resources.WriteTimeoutMs) * time.Millisecond,
			IdleTimeout:       time.Duration(cfg.Resources.IdleTimeoutS) * time.Second,
			MaxHeaderBytes:    cfg.Resources.MaxHeaderBytes,
		}
	}
	s.main, s.admin = mk(s.mainMux()), mk(s.adminMux())
	var serveMain net.Listener = limit(mainLn, cfg.Resources.MaxConnections)
	if cfg.Server.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.Server.TLSCertFile, cfg.Server.TLSKeyFile)
		if err != nil {
			mainLn.Close()
			adminLn.Close()
			return fmt.Errorf("server.tls_cert_file: %w", err)
		}
		serveMain = tls.NewListener(serveMain, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	}
	var serveAdmin net.Listener = adminLn
	if cfg.Server.AdminTLS && cfg.Server.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.Server.TLSCertFile, cfg.Server.TLSKeyFile)
		if err != nil {
			mainLn.Close()
			adminLn.Close()
			return fmt.Errorf("server.tls_cert_file: %w", err)
		}
		serveAdmin = tls.NewListener(adminLn, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	}
	go s.main.Serve(serveMain)
	go s.admin.Serve(serveAdmin)
	if s.respLn != nil && s.events == nil {
		go s.serveRESP(s.respLn)
	}
	return nil
}

// SetReady marks the server ready ("" ) or not ready with a reason.
func (s *Server) SetReady(reason string) {
	if reason == "" {
		s.notReady.Store(nil)
		s.ready.Store(true)
		return
	}
	s.notReady.Store(&reason)
	s.ready.Store(false)
}

// Ready reports whether the mode's required dependencies are usable.
func (s *Server) Ready() (bool, string) {
	if !s.ready.Load() {
		if why := s.notReady.Load(); why != nil {
			return false, *why
		}
		return false, "not ready"
	}
	if s.Svc.Draining() {
		return false, "shutting down"
	}
	if _, bad := s.Svc.Degraded()["store"]; bad {
		return false, "the result store is unreachable"
	}
	return true, ""
}

func (s *Server) trackConn(c net.Conn, add bool) {
	s.connMu.Lock()
	if add {
		s.conns[c] = struct{}{}
	} else {
		delete(s.conns, c)
	}
	s.connMu.Unlock()
}

// RequestShutdown asks the process to stop after a grace period.
func (s *Server) RequestShutdown(grace time.Duration) {
	s.stopOnce.Do(func() { s.stop <- grace })
}

// StopRequested yields the grace period once a shutdown was requested.
func (s *Server) StopRequested() <-chan time.Duration { return s.stop }

// Shutdown withdraws readiness, refuses new work, lets work in progress
// finish within the grace period, then closes what remains.
func (s *Server) Shutdown(grace time.Duration) {
	s.SetReady("shutting down")
	s.Svc.Drain()
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if s.main != nil && s.main.Shutdown(ctx) != nil {
			s.main.Close()
		}
	}()
	if s.respLn != nil && s.events != nil {
		s.respLn.Close()
		s.events.stop(ctx)
	} else if s.respLn != nil {
		s.respLn.Close()
		done := make(chan struct{})
		go func() { s.respConns.Wait(); close(done) }()
		// Idle clients are released at once; a command in progress gets the grace period.
		s.connMu.Lock()
		for c := range s.conns {
			c.SetReadDeadline(time.Now())
		}
		s.connMu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			s.connMu.Lock()
			for c := range s.conns {
				c.Close()
			}
			s.connMu.Unlock()
		}
	}
	wg.Wait()
	if s.admin != nil {
		actx, acancel := context.WithTimeout(context.Background(), 2*time.Second)
		if s.admin.Shutdown(actx) != nil {
			s.admin.Close()
		}
		acancel()
	}
}
