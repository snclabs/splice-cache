//go:build linux

package api

import (
	"context"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/snclabs/splice-cache/internal/core"
	"github.com/snclabs/splice-cache/internal/resp"
)

// On Linux the RESP listener is served by a small set of I/O threads, each
// multiplexing its connections with epoll. A lookup that can be answered from
// memory is answered right on the I/O thread: one readiness wait, one read,
// one write, no hand-off. Anything that may wait (a computation, a model
// call, the shared store) runs on a goroutine and its reply is handed back,
// so a slow command never stalls the other connections of its thread.

const eventLoopSupported = true

// maxPendingOut bounds the replies a connection may have waiting to be sent.
// A client that sends commands without reading the replies is not read from
// again until it catches up, so it cannot make the server hold an unbounded
// amount of output.
const maxPendingOut = 1 << 20

type evConn struct {
	paused     bool // not read from until pending output drains
	fd         int
	remote     string
	in         []byte // input carried over while a command is incomplete
	out        []byte
	p          *core.Principal
	busy       bool // a command of this connection is running on a goroutine
	closed     bool
	closeAfter bool
	armed      uint32 // epoll interest currently registered
	last       int64
	cancel     context.CancelFunc
}

type evAdd struct {
	fd     int
	remote string
}

type evDone struct {
	c     *evConn
	reply []byte
}

type evLoop struct {
	srv          *Server
	epfd         int
	wakeR, wakeW int
	mu           sync.Mutex
	adds         []evAdd
	done         []evDone
	conns        map[int]*evConn
	buf          []byte
	scratch      []byte
	args         [][]byte
	local        *core.Local
	open         atomic.Int32 // connections assigned to this thread
	peakOut      atomic.Int64 // largest output a connection had waiting, for tests and diagnostics
	stopAt       atomic.Int64 // unix nanoseconds after which remaining connections are cut; 0 while running
	exited       chan struct{}
}

type evServer struct {
	loops  []*evLoop
	ln     net.Listener
	open   atomic.Int64
	max    int64
	active int // threads in use so far; only the accept goroutine touches it
}

func startEventLoops(s *Server, ln net.Listener, threads, maxConns int) (*evServer, error) {
	if threads <= 0 {
		threads = runtime.GOMAXPROCS(0) / 2
		if threads < 1 {
			threads = 1
		}
		if threads > 16 {
			threads = 16
		}
	}
	es := &evServer{ln: ln, max: int64(maxConns), active: 1}
	for i := 0; i < threads; i++ {
		epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
		if err != nil {
			return nil, err
		}
		var pipe [2]int
		if err := syscall.Pipe2(pipe[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
			return nil, err
		}
		l := &evLoop{srv: s, epfd: epfd, wakeR: pipe[0], wakeW: pipe[1], conns: map[int]*evConn{},
			buf: make([]byte, 64*1024), exited: make(chan struct{}), local: s.Svc.NewLocal("resp")}
		ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(l.wakeR)}
		if err := syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, l.wakeR, &ev); err != nil {
			return nil, err
		}
		es.loops = append(es.loops, l)
		go l.run(es)
	}
	go es.accept()
	return es, nil
}

// spread is how many connections a thread takes before the next thread is
// brought in. A few connections are served best by one thread that never
// goes idle; many are served best by all of them.
const spread = 12

// pick chooses the I/O thread for a new connection.
func (es *evServer) pick() *evLoop {
	best := es.loops[0]
	for _, l := range es.loops[:es.active] {
		if l.open.Load() < best.open.Load() {
			best = l
		}
	}
	if best.open.Load() >= spread && es.active < len(es.loops) {
		best = es.loops[es.active]
		es.active++
	}
	return best
}

func (es *evServer) accept() {
	for {
		conn, err := es.ln.Accept()
		if err != nil {
			if isClosed(err) {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		tc, ok := conn.(*net.TCPConn)
		if !ok || (es.max > 0 && es.open.Load() >= es.max) {
			conn.Close()
			continue
		}
		remote := remoteHost(tc.RemoteAddr().String())
		f, err := tc.File() // a duplicate of the socket, owned by us from here on
		tc.Close()
		if err != nil {
			continue
		}
		fd, err := syscall.Dup(int(f.Fd()))
		f.Close()
		if err != nil {
			continue
		}
		syscall.CloseOnExec(fd)
		if syscall.SetNonblock(fd, true) != nil {
			syscall.Close(fd)
			continue
		}
		es.open.Add(1)
		l := es.pick()
		l.open.Add(1)
		l.mu.Lock()
		l.adds = append(l.adds, evAdd{fd, remote})
		l.mu.Unlock()
		l.wake()
	}
}

func isClosed(err error) bool {
	if ne, ok := err.(*net.OpError); ok {
		return ne.Err.Error() == "use of closed network connection"
	}
	return false
}

func (es *evServer) stop(ctx context.Context) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Second)
	}
	for _, l := range es.loops {
		l.stopAt.Store(deadline.UnixNano())
		l.wake()
	}
	for _, l := range es.loops {
		<-l.exited
	}
}

func (l *evLoop) wake() { syscall.Write(l.wakeW, []byte{1}) }

func (l *evLoop) arm(c *evConn, events uint32) {
	if c.armed == events || c.closed {
		return
	}
	ev := syscall.EpollEvent{Events: events, Fd: int32(c.fd)}
	op := syscall.EPOLL_CTL_MOD
	if c.armed == ^uint32(0) {
		op = syscall.EPOLL_CTL_ADD
	}
	if syscall.EpollCtl(l.epfd, op, c.fd, &ev) == nil {
		c.armed = events
	}
}

const evRead = syscall.EPOLLIN | syscall.EPOLLRDHUP

func (l *evLoop) run(es *evServer) {
	runtime.LockOSThread()
	defer close(l.exited)
	events := make([]syscall.EpollEvent, 256)
	lastSweep := time.Now().Unix()
	for {
		n, err := syscall.EpollWait(l.epfd, events, 500)
		if err != nil && err != syscall.EINTR {
			return
		}
		for i := 0; i < n; i++ {
			fd := int(events[i].Fd)
			if fd == l.wakeR {
				var drain [64]byte
				for {
					if k, _ := syscall.Read(l.wakeR, drain[:]); k < len(drain) {
						break
					}
				}
				l.onWake(es)
				continue
			}
			c := l.conns[fd]
			if c == nil {
				continue
			}
			ev := events[i].Events
			if ev&(syscall.EPOLLERR|syscall.EPOLLHUP) != 0 {
				l.close(es, c)
				continue
			}
			if ev&syscall.EPOLLOUT != 0 {
				l.flush(es, c)
			}
			if ev&evRead != 0 && !c.busy && !c.closed {
				l.read(es, c)
			}
		}
		l.local.Flush() // statistics of everything answered in this pass
		now := time.Now()
		if stop := l.stopAt.Load(); stop != 0 {
			// Shutting down: idle connections go at once, commands in
			// progress get until the deadline.
			for _, c := range l.conns {
				if (!c.busy && len(c.out) == 0) || now.UnixNano() >= stop {
					l.close(es, c)
				}
			}
			if len(l.conns) == 0 {
				syscall.Close(l.epfd)
				syscall.Close(l.wakeR)
				syscall.Close(l.wakeW)
				return
			}
			continue
		}
		if idle := int64(l.srv.Svc.Config().Resources.IdleTimeoutS); idle > 0 && now.Unix() != lastSweep {
			lastSweep = now.Unix()
			for _, c := range l.conns {
				if !c.busy && lastSweep-c.last > idle {
					l.close(es, c)
				}
			}
		}
	}
}

func (l *evLoop) onWake(es *evServer) {
	l.mu.Lock()
	adds, done := l.adds, l.done
	l.adds, l.done = nil, nil
	l.mu.Unlock()
	for _, add := range adds {
		fd := add.fd
		if l.stopAt.Load() != 0 {
			syscall.Close(fd)
			es.open.Add(-1)
			l.open.Add(-1)
			continue
		}
		c := &evConn{fd: fd, remote: add.remote, p: l.srv.Auth.Anonymous(), armed: ^uint32(0), last: time.Now().Unix()}
		l.conns[fd] = c
		l.arm(c, evRead)
	}
	for _, d := range done {
		c := d.c
		if c.cancel != nil {
			c.cancel()
			c.cancel = nil
		}
		if c.closed {
			continue
		}
		c.busy = false
		c.out = append(c.out, d.reply...)
		// Commands that arrived behind the slow one are processed now, in order.
		if len(c.in) > 0 {
			pending := c.in
			used := l.process(es, c, pending)
			if c.closed {
				continue
			}
			c.in = append(c.in[:0], pending[used:]...)
		}
		l.flush(es, c)
		if !c.closed && !c.busy {
			l.arm(c, evRead|(c.armed&syscall.EPOLLOUT))
		}
	}
}

func (l *evLoop) close(es *evServer, c *evConn) {
	if c.closed {
		return
	}
	c.closed = true
	if c.cancel != nil {
		c.cancel() // the client is gone: stop what was running for it
	}
	delete(l.conns, c.fd)
	syscall.Close(c.fd)
	es.open.Add(-1)
	l.open.Add(-1)
}

func (l *evLoop) read(es *evServer, c *evConn) {
	n, err := syscall.Read(c.fd, l.buf)
	if err == syscall.EAGAIN || err == syscall.EINTR {
		return
	}
	if err != nil || n <= 0 {
		l.close(es, c)
		return
	}
	c.last = time.Now().Unix()
	data := l.buf[:n]
	if len(c.in) > 0 {
		c.in = append(c.in, data...)
		data = c.in
	}
	for {
		used := l.process(es, c, data)
		if c.closed {
			return
		}
		// Commands may be left over because output is backing up (they are
		// complete and wait their turn) or because the last one is not
		// complete yet; only the latter is bounded by the request size.
		pressured := len(c.out) >= maxPendingOut
		rest := data[used:]
		if !pressured && len(rest) > l.srv.Svc.Config().Server.MaxRequestBytes+64*1024 {
			c.out = resp.AppendError(c.out, "ERR "+resp.ErrTooLarge.Error())
			c.closeAfter = true
			rest = nil
		}
		c.in = append(c.in[:0], rest...)
		l.flush(es, c)
		// Keep going while the output drained and complete commands remain.
		if c.closed || c.paused || c.busy || !pressured || len(c.out) > 0 || len(c.in) == 0 {
			return
		}
		data = c.in
	}
}

func upperEq(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'a' && c <= 'z' {
			c -= 32
		}
		if c != s[i] {
			return false
		}
	}
	return true
}

// process handles the complete commands at the front of data and returns how
// many bytes it consumed. It stops early when a command had to be handed off.
func (l *evLoop) process(es *evServer, c *evConn, data []byte) int {
	s := l.srv
	max := s.Svc.Config().Server.MaxRequestBytes
	pos := 0
	for pos < len(data) && !c.busy && !c.closeAfter && len(c.out) < maxPendingOut {
		args, n, err := resp.ParseCommand(data[pos:], max, l.args)
		if err != nil {
			c.out = resp.AppendError(c.out, "ERR "+err.Error())
			c.closeAfter = true
			return len(data)
		}
		if n == 0 {
			break
		}
		l.args = args
		pos += n
		if len(args) == 0 {
			continue
		}
		cmd := args[0]
		switch {
		case upperEq(cmd, "PING"):
			if len(args) > 1 {
				c.out = resp.AppendBulk(c.out, args[1])
			} else {
				c.out = resp.AppendSimple(c.out, "PONG")
			}
		case upperEq(cmd, "QUIT"):
			c.out = resp.AppendSimple(c.out, "OK")
			c.closeAfter = true
		case upperEq(cmd, "AUTH"):
			if len(args) < 2 || len(args) > 3 {
				c.out = resp.AppendError(c.out, "ERR wrong number of arguments for 'AUTH'")
				continue
			}
			np, ok := s.Auth.Authenticate(string(args[len(args)-1]))
			if !ok || np == s.Auth.Anonymous() {
				s.Svc.Metrics.AuthFailures.With(`interface="resp"`).Add(1)
				s.Svc.Audit.Record("auth.failure", "unknown", map[string]any{"interface": "resp", "remote": c.remote})
				c.out = resp.AppendError(c.out, "WRONGPASS invalid credential")
				continue
			}
			c.p = np
			c.out = resp.AppendSimple(c.out, "OK")
		case upperEq(cmd, "SPLICE.ASK"), upperEq(cmd, "SPLICE.STATS"), upperEq(cmd, "SPLICE.EXPLAIN"):
			if s.Svc.Draining() {
				c.out = resp.AppendError(c.out, "ERR SHUTTING_DOWN the server is shutting down")
				continue
			}
			if c.p == nil {
				c.out = resp.AppendError(c.out, "NOAUTH Authentication required.")
				continue
			}
			if len(args) == 2 && upperEq(cmd, "SPLICE.ASK") {
				// The hot lookup: answered here if memory alone can answer it.
				var ok bool
				if l.scratch, ok = l.local.AppendAnswer(l.scratch[:0], c.p, args[1]); ok {
					c.out = resp.AppendBulk(c.out, l.scratch)
					continue
				}
			}
			l.handOff(c, args)
		default:
			c.out = resp.AppendError(c.out, "ERR unknown command '"+sanitize(string(cmd))+"'. This listener accepts only "+respCommands+".")
		}
	}
	return pos
}

// handOff runs a command that may wait on a goroutine. The connection is
// parked until the reply comes back, which keeps its replies in order.
func (l *evLoop) handOff(c *evConn, args [][]byte) {
	name := string(args[0])
	rest := make([][]byte, len(args)-1)
	for i, a := range args[1:] {
		rest[i] = append([]byte(nil), a...)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.busy, c.cancel = true, cancel
	l.arm(c, c.armed&syscall.EPOLLOUT) // stop reading this connection for now
	p := c.p
	go func() {
		upper := []byte(name)
		for i, ch := range upper {
			if ch >= 'a' && ch <= 'z' {
				upper[i] = ch - 32
			}
		}
		reply := l.srv.respCommand(ctx, nil, p, string(upper), rest)
		l.mu.Lock()
		l.done = append(l.done, evDone{c, reply})
		l.mu.Unlock()
		l.wake()
	}()
}

func (l *evLoop) flush(es *evServer, c *evConn) {
	for len(c.out) > 0 {
		n, err := syscall.Write(c.fd, c.out)
		if err == syscall.EAGAIN {
			// The peer is not reading fast enough: wait for writability, and
			// stop reading from it while too much output is waiting.
			if (len(c.out) >= maxPendingOut || len(c.in) > 0) && !c.paused {
				c.paused = true
				l.arm(c, syscall.EPOLLOUT)
			} else {
				l.arm(c, c.armed|syscall.EPOLLOUT)
			}
			if n := int64(len(c.out)); n > l.peakOut.Load() {
				l.peakOut.Store(n)
			}
			return
		}
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n <= 0 {
			l.close(es, c)
			return
		}
		if n < len(c.out) {
			c.out = append(c.out[:0], c.out[n:]...)
			continue
		}
		c.out = c.out[:0]
	}
	if cap(c.out) > 1<<20 {
		c.out = nil
	}
	if c.armed&syscall.EPOLLOUT != 0 {
		l.arm(c, c.armed&^syscall.EPOLLOUT)
	}
	if c.closeAfter {
		l.close(es, c)
		return
	}
	if c.paused {
		// The peer caught up: handle what it sent meanwhile, then read again.
		c.paused = false
		if len(c.in) > 0 && !c.busy {
			pending := c.in
			used := l.process(es, c, pending)
			if c.closed {
				return
			}
			c.in = append(c.in[:0], pending[used:]...)
			if len(c.out) > 0 {
				l.flush(es, c)
				return
			}
		}
		if !c.busy {
			l.arm(c, evRead|(c.armed&syscall.EPOLLOUT))
		}
	}
}

// peakPendingOut reports the largest output any connection had waiting.
func (es *evServer) peakPendingOut() int64 {
	var peak int64
	for _, l := range es.loops {
		if n := l.peakOut.Load(); n > peak {
			peak = n
		}
	}
	return peak
}
