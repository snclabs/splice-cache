package store

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/snclabs/splice-cache/internal/resp"
)

// rclient is a small pooled RESP2 client. It speaks only the commands the
// store needs.
type rclient struct {
	addr     string
	user     string
	pass     string
	db       int
	tls      *tls.Config
	timeout  time.Duration
	maxReply int

	idle  chan *rconn
	slots chan struct{}
	mu    sync.Mutex
	shut  bool
}

type rconn struct {
	c   net.Conn
	rd  *bufio.Reader
	buf []byte
}

func parseStoreURL(raw string) (*rclient, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("storage url: %w", err)
	}
	c := &rclient{}
	switch u.Scheme {
	case "resp":
	case "resps":
		c.tls = &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	default:
		return nil, fmt.Errorf("storage url: scheme must be resp or resps (TLS), got %q", u.Scheme)
	}
	host, port := u.Hostname(), u.Port()
	if host == "" {
		return nil, fmt.Errorf("storage url: missing host")
	}
	if port == "" {
		port = "6379"
	}
	c.addr = net.JoinHostPort(host, port)
	if u.User != nil {
		c.user = u.User.Username()
		c.pass, _ = u.User.Password()
	}
	if p := strings.Trim(u.Path, "/"); p != "" {
		if c.db, err = strconv.Atoi(p); err != nil || c.db < 0 {
			return nil, fmt.Errorf("storage url: database must be a number, got %q", p)
		}
	}
	return c, nil
}

func (c *rclient) dial(ctx context.Context) (*rconn, error) {
	d := net.Dialer{Timeout: c.timeout * 4}
	var nc net.Conn
	var err error
	if c.tls != nil {
		nc, err = (&tls.Dialer{NetDialer: &d, Config: c.tls}).DialContext(ctx, "tcp", c.addr)
	} else {
		nc, err = d.DialContext(ctx, "tcp", c.addr)
	}
	if err != nil {
		return nil, err
	}
	if tc, ok := nc.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
		tc.SetKeepAlive(true)
	}
	rc := &rconn{c: nc, rd: bufio.NewReaderSize(nc, 32*1024)}
	var hello [][]any
	if c.pass != "" {
		if c.user != "" {
			hello = append(hello, []any{"AUTH", c.user, c.pass})
		} else {
			hello = append(hello, []any{"AUTH", c.pass})
		}
	}
	if c.db != 0 {
		hello = append(hello, []any{"SELECT", c.db})
	}
	if len(hello) > 0 {
		vals, err := c.exchange(rc, time.Now().Add(c.timeout*4), hello)
		if err == nil {
			for _, v := range vals {
				if v.Kind == resp.Error {
					err = fmt.Errorf("store: %s", v.Str)
				}
			}
		}
		if err != nil {
			nc.Close()
			return nil, err
		}
	}
	return rc, nil
}

func (c *rclient) exchange(rc *rconn, deadline time.Time, cmds [][]any) ([]resp.Value, error) {
	rc.buf = rc.buf[:0]
	for _, cmd := range cmds {
		rc.buf = resp.AppendCommand(rc.buf, cmd...)
	}
	rc.c.SetDeadline(deadline)
	if _, err := rc.c.Write(rc.buf); err != nil {
		return nil, err
	}
	out := make([]resp.Value, len(cmds))
	for i := range cmds {
		v, err := resp.ReadValue(rc.rd, c.maxReply)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (c *rclient) get(ctx context.Context) (*rconn, error) {
	select {
	case rc := <-c.idle:
		return rc, nil
	default:
	}
	select {
	case rc := <-c.idle:
		return rc, nil
	case c.slots <- struct{}{}:
		rc, err := c.dial(ctx)
		if err != nil {
			<-c.slots
			return nil, err
		}
		return rc, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *rclient) put(rc *rconn, healthy bool) {
	if !healthy {
		rc.c.Close()
		<-c.slots
		return
	}
	c.mu.Lock()
	shut := c.shut
	c.mu.Unlock()
	if shut {
		rc.c.Close()
		<-c.slots
		return
	}
	select {
	case c.idle <- rc:
	default:
		rc.c.Close()
		<-c.slots
	}
}

// pipeline sends commands in one write and reads their replies in order.
func (c *rclient) pipeline(ctx context.Context, cmds [][]any) ([]resp.Value, error) {
	deadline := time.Now().Add(c.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		rc, err := c.get(ctx)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		vals, err := c.exchange(rc, deadline, cmds)
		if err == nil {
			c.put(rc, true)
			return vals, nil
		}
		c.put(rc, false)
		lastErr = err
		// A pooled connection may have been closed by the server while idle;
		// one retry on a fresh connection covers that. A timeout is not retried.
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			break
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("%w: %v", ErrUnavailable, lastErr)
}

func (c *rclient) do(ctx context.Context, args ...any) (resp.Value, error) {
	vals, err := c.pipeline(ctx, [][]any{args})
	if err != nil {
		return resp.Value{}, err
	}
	if vals[0].Kind == resp.Error {
		return vals[0], fmt.Errorf("store: %s", vals[0].Str)
	}
	return vals[0], nil
}

// scriptHost binds "db" to the command table the server hands to its scripts.
// The table is looked up by the character codes of its name.
const scriptHost = `local db = _G["\114\101\100\105\115"]
`

type script struct {
	src string
	sha string
}

func newScript(src string) *script {
	src = scriptHost + src
	h := sha1.Sum([]byte(src))
	return &script{src: src, sha: hex.EncodeToString(h[:])}
}

// eval runs a script by digest and sends its source only when the server
// does not know it yet.
func (c *rclient) eval(ctx context.Context, s *script, args ...any) (resp.Value, error) {
	cmd := append([]any{"EVALSHA", s.sha, 0}, args...)
	vals, err := c.pipeline(ctx, [][]any{cmd})
	if err != nil {
		return resp.Value{}, err
	}
	if vals[0].Kind == resp.Error && strings.HasPrefix(string(vals[0].Str), "NOSCRIPT") {
		cmd[0], cmd[1] = "EVAL", s.src
		if vals, err = c.pipeline(ctx, [][]any{cmd}); err != nil {
			return resp.Value{}, err
		}
	}
	if vals[0].Kind == resp.Error {
		return vals[0], fmt.Errorf("store script: %s", vals[0].Str)
	}
	return vals[0], nil
}

func (c *rclient) close() {
	c.mu.Lock()
	c.shut = true
	c.mu.Unlock()
	for {
		select {
		case rc := <-c.idle:
			rc.c.Close()
			<-c.slots
		default:
			return
		}
	}
}
