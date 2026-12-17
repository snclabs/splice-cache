//go:build linux

package api

import (
	"bufio"
	"net"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/resp"
)

// RESP2 listener: a client that sends without reading is not read from once
// a bounded amount of output is waiting, and still gets every reply.
func TestRESPBackPressure(t *testing.T) {
	h := start(t)
	if h.srv.events == nil {
		t.Skip("the event loop is not used on this platform")
	}
	conn, err := net.Dial("tcp", h.srv.RespAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	const n = 20000
	go func() {
		w := resp.AppendCommand(nil, "AUTH", h.reader)
		one := resp.AppendCommand(nil, "SPLICE.ASK", question, "NAMESPACE", "demo")
		for i := 0; i < n; i++ {
			w = append(w, one...)
			if len(w) > 64*1024 {
				conn.Write(w)
				w = w[:0]
			}
		}
		conn.Write(w)
	}()
	time.Sleep(1500 * time.Millisecond) // the client does not read for a while
	if peak := h.srv.events.peakPendingOut(); peak > maxPendingOut+64*1024 {
		t.Errorf("%d bytes of output waited for one connection; the bound is %d", peak, maxPendingOut)
	}
	rd := bufio.NewReader(conn)
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for i := 0; i <= n; i++ {
		v, err := resp.ReadValue(rd, 1<<20)
		if err != nil || v.Kind == resp.Error {
			t.Fatalf("reply %d: %v %v", i, v, err)
		}
	}
}
