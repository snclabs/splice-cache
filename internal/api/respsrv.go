package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/snclabs/splice-cache/internal/core"
	"github.com/snclabs/splice-cache/internal/resp"
)

// The RESP2 listener exists so existing command-line clients can query
// SpliceCache. It accepts exactly these commands and answers everything else
// with an error. Nothing received here is ever forwarded to the result store.
const respCommands = "AUTH, PING, QUIT, SPLICE.ASK, SPLICE.STATS, SPLICE.EXPLAIN"

func (s *Server) serveRESP(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		s.respConns.Add(1)
		go func() {
			defer s.respConns.Done()
			s.respConn(conn)
		}()
	}
}

func (s *Server) respConn(conn net.Conn) {
	defer conn.Close()
	s.trackConn(conn, true)
	defer s.trackConn(conn, false)
	cfg := s.Svc.Config()
	rd := bufio.NewReaderSize(conn, 32*1024)
	out := make([]byte, 0, 4096)
	var args [][]byte
	p := s.Auth.Anonymous() // nil outside demo mode until AUTH succeeds
	idle := time.Duration(cfg.Resources.IdleTimeoutS) * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	flush := func() bool {
		if len(out) == 0 {
			return true
		}
		conn.SetWriteDeadline(time.Now().Add(time.Duration(cfg.Resources.WriteTimeoutMs) * time.Millisecond))
		_, err := conn.Write(out)
		out = out[:0]
		return err == nil
	}
	for {
		if rd.Buffered() == 0 {
			// Replies to a pipelined batch leave in one write.
			if !flush() {
				return
			}
			if idle > 0 {
				conn.SetReadDeadline(time.Now().Add(idle))
			}
		}
		var err error
		args, err = resp.ReadCommand(rd, cfg.Server.MaxRequestBytes, args)
		if err != nil {
			if errors.Is(err, resp.ErrProtocol) || errors.Is(err, resp.ErrTooLarge) {
				out = resp.AppendError(out, "ERR "+err.Error())
				flush()
			} else if !errors.Is(err, io.EOF) {
				flush()
			}
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(string(args[0]))
		switch cmd {
		case "PING":
			if len(args) > 1 {
				out = resp.AppendBulk(out, args[1])
			} else {
				out = resp.AppendSimple(out, "PONG")
			}
		case "QUIT":
			out = resp.AppendSimple(out, "OK")
			flush()
			return
		case "AUTH":
			if len(args) < 2 || len(args) > 3 {
				out = resp.AppendError(out, "ERR wrong number of arguments for 'AUTH'")
				continue
			}
			np, ok := s.Auth.Authenticate(string(args[len(args)-1]))
			if !ok || np == s.Auth.Anonymous() {
				s.Svc.Metrics.AuthFailures.With(`interface="resp"`).Add(1)
				s.Svc.Audit.Record("auth.failure", "unknown", map[string]any{"interface": "resp", "remote": remoteHost(conn.RemoteAddr().String())})
				out = resp.AppendError(out, "WRONGPASS invalid credential")
				continue
			}
			p = np
			out = resp.AppendSimple(out, "OK")
		case "SPLICE.ASK", "SPLICE.STATS", "SPLICE.EXPLAIN":
			if s.Svc.Draining() {
				out = resp.AppendError(out, "ERR SHUTTING_DOWN the server is shutting down")
				continue
			}
			if p == nil {
				out = resp.AppendError(out, "NOAUTH Authentication required.")
				continue
			}
			out = s.respCommand(ctx, out, p, cmd, args[1:])
		default:
			out = resp.AppendError(out, "ERR unknown command '"+sanitize(string(args[0]))+"'. This listener accepts only "+respCommands+".")
		}
	}
}

func sanitize(s string) string {
	if len(s) > 32 {
		s = s[:32]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

func respErr(out []byte, e *core.Error) []byte {
	msg := "ERR " + e.Code + " " + e.Message
	if e.Question != "" {
		msg += " " + e.Question
	}
	return resp.AppendError(out, strings.NewReplacer("\r", " ", "\n", " ").Replace(msg))
}

// respCommand runs one SPLICE.* command. Options follow the first argument as
// NAME value pairs: NAMESPACE, CACHE, CONVERSATION, FORMAT; EXPLAIN is a flag.
func (s *Server) respCommand(ctx context.Context, out []byte, p *core.Principal, cmd string, args [][]byte) []byte {
	opt := map[string]string{}
	var positional []string
	// Options each command understands; anything else is an argument.
	allowed := map[string]string{"SPLICE.ASK": "NAMESPACE CACHE CONVERSATION FORMAT", "SPLICE.STATS": "NAMESPACE WINDOW", "SPLICE.EXPLAIN": "NAMESPACE"}[cmd]
	for i := 0; i < len(args); i++ {
		a := string(args[i])
		switch u := strings.ToUpper(a); u {
		case "EXPLAIN":
			if cmd == "SPLICE.ASK" && len(positional) > 0 {
				opt[u] = "1"
				continue
			}
			positional = append(positional, a)
		case "NAMESPACE", "CACHE", "CONVERSATION", "FORMAT", "WINDOW":
			if !strings.Contains(allowed, u) {
				if len(positional) > 0 || cmd == "SPLICE.STATS" {
					return resp.AppendError(out, "ERR "+cmd+" does not take "+u)
				}
				positional = append(positional, a)
				continue
			}
			if len(positional) > 0 || cmd == "SPLICE.STATS" {
				if i+1 >= len(args) {
					return resp.AppendError(out, "ERR "+u+" needs a value")
				}
				opt[u] = string(args[i+1])
				i++
				continue
			}
			positional = append(positional, a)
		default:
			positional = append(positional, a)
		}
	}
	var v any
	var e *core.Error
	switch cmd {
	case "SPLICE.ASK":
		if len(positional) != 1 {
			return resp.AppendError(out, "ERR usage: SPLICE.ASK \"question\" [NAMESPACE ns] [CACHE mode] [CONVERSATION id] [FORMAT fmt] [EXPLAIN]")
		}
		req := &core.AskRequest{Query: positional[0], Namespace: opt["NAMESPACE"], Cache: opt["CACHE"],
			ConversationID: opt["CONVERSATION"], ResponseFormat: opt["FORMAT"], Explain: opt["EXPLAIN"] != ""}
		r, e := s.Svc.Ask(ctx, p, req, "resp", nil)
		if e != nil {
			return respErr(out, e)
		}
		raw, err := r.JSON()
		if err != nil {
			return resp.AppendError(out, "ERR the reply could not be encoded")
		}
		return resp.AppendBulk(out, raw)
	case "SPLICE.STATS":
		if len(positional) != 0 {
			return resp.AppendError(out, "ERR usage: SPLICE.STATS [NAMESPACE ns] [WINDOW 5m]")
		}
		window := 5 * time.Minute
		if w := opt["WINDOW"]; w != "" {
			d, err := time.ParseDuration(w)
			if err != nil || d < 0 {
				return resp.AppendError(out, "ERR WINDOW must be a duration such as 30s or 5m")
			}
			window = d
		}
		v, e = s.Svc.Stats(ctx, p, opt["NAMESPACE"], window)
	case "SPLICE.EXPLAIN":
		if len(positional) != 1 {
			return resp.AppendError(out, "ERR usage: SPLICE.EXPLAIN request_id [NAMESPACE ns]")
		}
		v, e = s.Svc.Explain(ctx, p, opt["NAMESPACE"], positional[0])
	}
	if e != nil {
		return respErr(out, e)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return resp.AppendError(out, "ERR the reply could not be encoded")
	}
	return resp.AppendBulk(out, b)
}
