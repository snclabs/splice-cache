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
//
// It works against a single store server and against a store cluster that
// partitions keys into 16384 slots. In a cluster every command is sent to the
// node that owns the slot of its routing key; all keys of one scope share a
// hash tag and therefore a slot, so the commands of one operation always go
// to one node. Redirections from the cluster refresh the slot table.
type rclient struct {
	seed     string
	user     string
	pass     string
	db       int
	tls      *tls.Config // template; the server name is set per node
	timeout  time.Duration
	maxReply int
	poolSize int

	mu    sync.Mutex
	shut  bool
	pools map[string]*pool

	topoMu    sync.RWMutex
	checked   bool // whether the server was asked if it is a cluster
	cluster   bool
	slotOwner []string // slot -> node address; nil outside cluster mode
	refreshMu sync.Mutex
}

type pool struct {
	c     *rclient
	addr  string
	idle  chan *rconn
	slots chan struct{}
}

type rconn struct {
	c   net.Conn
	rd  *bufio.Reader
	buf []byte
}

const clusterSlots = 16384

func parseStoreURL(raw string) (*rclient, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("storage url: %w", err)
	}
	c := &rclient{pools: map[string]*pool{}}
	switch u.Scheme {
	case "resp":
	case "resps":
		c.tls = &tls.Config{MinVersion: tls.VersionTLS12}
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
	c.seed = net.JoinHostPort(host, port)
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

// slotOf computes the cluster slot of a key: CRC16 (XMODEM) of the hash tag
// between the first "{" and the next "}", or of the whole key without one.
func slotOf(key string) int {
	if s := strings.IndexByte(key, '{'); s >= 0 {
		if e := strings.IndexByte(key[s+1:], '}'); e > 0 {
			key = key[s+1 : s+1+e]
		}
	}
	var crc uint16
	for i := 0; i < len(key); i++ {
		crc ^= uint16(key[i]) << 8
		for b := 0; b < 8; b++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return int(crc) % clusterSlots
}

func (c *rclient) pool(addr string) *pool {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pools[addr]
	if p == nil {
		p = &pool{c: c, addr: addr, idle: make(chan *rconn, c.poolSize), slots: make(chan struct{}, c.poolSize)}
		c.pools[addr] = p
	}
	return p
}

func (p *pool) dial(ctx context.Context) (*rconn, error) {
	c := p.c
	d := net.Dialer{Timeout: c.timeout * 4}
	var nc net.Conn
	var err error
	if c.tls != nil {
		cfg := c.tls.Clone()
		cfg.ServerName, _, _ = net.SplitHostPort(p.addr)
		nc, err = (&tls.Dialer{NetDialer: &d, Config: cfg}).DialContext(ctx, "tcp", p.addr)
	} else {
		nc, err = d.DialContext(ctx, "tcp", p.addr)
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

func (p *pool) get(ctx context.Context) (*rconn, error) {
	select {
	case rc := <-p.idle:
		return rc, nil
	default:
	}
	select {
	case rc := <-p.idle:
		return rc, nil
	case p.slots <- struct{}{}:
		rc, err := p.dial(ctx)
		if err != nil {
			<-p.slots
			return nil, err
		}
		return rc, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *pool) put(rc *rconn, healthy bool) {
	if !healthy {
		rc.c.Close()
		<-p.slots
		return
	}
	p.c.mu.Lock()
	shut := p.c.shut
	p.c.mu.Unlock()
	if shut {
		rc.c.Close()
		<-p.slots
		return
	}
	select {
	case p.idle <- rc:
	default:
		rc.c.Close()
		<-p.slots
	}
}

// send runs one batch on one node, retrying once on a fresh connection when
// a pooled one turned out to be closed.
func (c *rclient) send(ctx context.Context, addr string, deadline time.Time, cmds [][]any) ([]resp.Value, error) {
	p := c.pool(addr)
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		rc, err := p.get(ctx)
		if err != nil {
			return nil, err
		}
		vals, err := c.exchange(rc, deadline, cmds)
		if err == nil {
			p.put(rc, true)
			return vals, nil
		}
		p.put(rc, false)
		lastErr = err
		var ne net.Error
		if (errors.As(err, &ne) && ne.Timeout()) || ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

// discover asks the seed server whether it is part of a cluster and, if so,
// which node owns which slots.
func (c *rclient) discover(ctx context.Context) error {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	addrs := []string{c.seed}
	c.topoMu.RLock()
	for _, a := range c.slotOwner {
		if a != "" && a != addrs[len(addrs)-1] {
			addrs = append(addrs, a)
			if len(addrs) > 8 {
				break
			}
		}
	}
	c.topoMu.RUnlock()
	var lastErr error
	for _, addr := range addrs {
		vals, err := c.send(ctx, addr, time.Now().Add(c.timeout*4), [][]any{{"CLUSTER", "SLOTS"}})
		if err != nil {
			lastErr = err
			continue
		}
		v := vals[0]
		if v.Kind == resp.Error {
			// Not a cluster: a single server owns every key.
			c.topoMu.Lock()
			c.checked, c.cluster, c.slotOwner = true, false, nil
			c.topoMu.Unlock()
			return nil
		}
		owner := make([]string, clusterSlots)
		host, _, _ := net.SplitHostPort(addr)
		for _, rng := range v.Arr {
			if len(rng.Arr) < 3 || len(rng.Arr[2].Arr) < 2 {
				continue
			}
			from, _ := rng.Arr[0].AsInt()
			to, _ := rng.Arr[1].AsInt()
			nodeHost, port := rng.Arr[2].Arr[0].String(), rng.Arr[2].Arr[1].String()
			if nodeHost == "" || nodeHost == "?" {
				nodeHost = host
			}
			a := net.JoinHostPort(nodeHost, port)
			for s := from; s <= to && s < clusterSlots; s++ {
				owner[s] = a
			}
		}
		if c.db != 0 {
			return fmt.Errorf("store: a store cluster has database 0 only; remove the database number from the storage URL")
		}
		c.topoMu.Lock()
		c.checked, c.cluster, c.slotOwner = true, true, owner
		c.topoMu.Unlock()
		return nil
	}
	return lastErr
}

func (c *rclient) addrFor(route string) string {
	c.topoMu.RLock()
	defer c.topoMu.RUnlock()
	if !c.cluster || route == "" {
		return c.seed
	}
	if a := c.slotOwner[slotOf(route)]; a != "" {
		return a
	}
	return c.seed
}

// redirect reads a MOVED or ASK reply.
func redirect(v resp.Value) (kind, addr string, slot int) {
	if v.Kind != resp.Error {
		return "", "", 0
	}
	f := strings.Fields(string(v.Str))
	if len(f) != 3 || (f[0] != "MOVED" && f[0] != "ASK") {
		return "", "", 0
	}
	slot, _ = strconv.Atoi(f[1])
	return f[0], f[2], slot
}

// pipeline sends commands in one write to the node that owns route and reads
// their replies in order. route is any key of the operation; "" means any node.
func (c *rclient) pipeline(ctx context.Context, route string, cmds [][]any) ([]resp.Value, error) {
	deadline := time.Now().Add(c.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	c.topoMu.RLock()
	checked := c.checked
	c.topoMu.RUnlock()
	if !checked {
		if err := c.discover(ctx); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
	}
	addr := c.addrFor(route)
	asking := false
	for hop := 0; hop < 5; hop++ {
		batch := cmds
		if asking {
			batch = make([][]any, 0, 2*len(cmds))
			for _, cmd := range cmds {
				batch = append(batch, []any{"ASKING"}, cmd)
			}
		}
		vals, err := c.send(ctx, addr, deadline, batch)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		if asking {
			out := make([]resp.Value, 0, len(cmds))
			for i := 1; i < len(vals); i += 2 {
				out = append(out, vals[i])
			}
			vals = out
		}
		kind, target, slot := "", "", 0
		for _, v := range vals {
			if k, a, s := redirect(v); k != "" {
				kind, target, slot = k, a, s
				break
			}
			if v.Kind == resp.Error && (strings.HasPrefix(string(v.Str), "TRYAGAIN") || strings.HasPrefix(string(v.Str), "CLUSTERDOWN")) {
				kind = "retry"
				break
			}
		}
		switch kind {
		case "":
			return vals, nil
		case "MOVED":
			// The slot has a new owner: remember it, and refresh the whole
			// table in the background in case more slots moved.
			c.topoMu.Lock()
			if c.slotOwner != nil && slot >= 0 && slot < clusterSlots {
				c.slotOwner[slot] = target
			}
			c.topoMu.Unlock()
			go c.discover(context.Background())
			addr, asking = target, false
		case "ASK":
			addr, asking = target, true
		default:
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return nil, fmt.Errorf("%w: %v", ErrUnavailable, ctx.Err())
			}
		}
	}
	return nil, fmt.Errorf("%w: too many cluster redirections", ErrUnavailable)
}

func (c *rclient) do(ctx context.Context, route string, args ...any) (resp.Value, error) {
	vals, err := c.pipeline(ctx, route, [][]any{args})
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
// does not know it yet. route is declared as the script's one key, which is
// how a cluster knows where to run it; the scripts only touch keys that share
// its hash tag.
func (c *rclient) eval(ctx context.Context, route string, s *script, args ...any) (resp.Value, error) {
	cmd := append([]any{"EVALSHA", s.sha, 1, route}, args...)
	vals, err := c.pipeline(ctx, route, [][]any{cmd})
	if err != nil {
		return resp.Value{}, err
	}
	if vals[0].Kind == resp.Error && strings.HasPrefix(string(vals[0].Str), "NOSCRIPT") {
		cmd[0], cmd[1] = "EVAL", s.src
		if vals, err = c.pipeline(ctx, route, [][]any{cmd}); err != nil {
			return resp.Value{}, err
		}
	}
	if vals[0].Kind == resp.Error {
		return vals[0], fmt.Errorf("store script: %s", vals[0].Str)
	}
	return vals[0], nil
}

// Cluster reports whether the store is a cluster, once known.
func (c *rclient) isCluster() bool {
	c.topoMu.RLock()
	defer c.topoMu.RUnlock()
	return c.cluster
}

func (c *rclient) close() {
	c.mu.Lock()
	c.shut = true
	pools := make([]*pool, 0, len(c.pools))
	for _, p := range c.pools {
		pools = append(pools, p)
	}
	c.mu.Unlock()
	for _, p := range pools {
		for {
			select {
			case rc := <-p.idle:
				rc.c.Close()
				<-p.slots
				continue
			default:
			}
			break
		}
	}
}
