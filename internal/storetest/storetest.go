// Package storetest starts real store servers for tests: a cluster of three
// nodes. It needs the path of a store server binary in
// SPLICECACHE_TEST_STORE_SERVER and skips the test otherwise.
package storetest

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/resp"
)

// Command sends one command to one node and returns the reply.
func Command(t testing.TB, addr string, args ...any) resp.Value {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatalf("%s: %v", addr, err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write(resp.AppendCommand(nil, args...))
	v, err := resp.ReadValue(bufio.NewReader(c), 1<<20)
	if err != nil {
		t.Fatalf("%s %v: %v", addr, args, err)
	}
	return v
}

func freePort(t testing.TB) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// StartCluster starts three store servers in cluster mode, gives each a third
// of the 16384 slots, joins them and waits until the cluster is healthy.
func StartCluster(t testing.TB) []string {
	bin := os.Getenv("SPLICECACHE_TEST_STORE_SERVER")
	if bin == "" {
		t.Skip("NOT RUN: set SPLICECACHE_TEST_STORE_SERVER to a store server binary")
	}
	var addrs []string
	for i := 0; i < 3; i++ {
		port := freePort(t)
		cmd := exec.Command(bin, "--port", fmt.Sprint(port), "--bind", "127.0.0.1", "--dir", t.TempDir(), "--cluster-enabled", "yes",
			"--cluster-config-file", "nodes.conf", "--cluster-node-timeout", "2000", "--appendonly", "no", "--save", "")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		addrs = append(addrs, fmt.Sprintf("127.0.0.1:%d", port))
	}
	for _, a := range addrs {
		deadline := time.Now().Add(10 * time.Second)
		for {
			if c, err := net.DialTimeout("tcp", a, 100*time.Millisecond); err == nil {
				c.Close()
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s did not start", a)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	const slots = 16384
	per := slots / len(addrs)
	for i, a := range addrs {
		from, to := i*per, (i+1)*per-1
		if i == len(addrs)-1 {
			to = slots - 1
		}
		if v := Command(t, a, "CLUSTER", "ADDSLOTSRANGE", from, to); v.Kind == resp.Error {
			t.Fatalf("assigning slots: %s", v.Str)
		}
	}
	for _, a := range addrs[1:] {
		host, port, _ := net.SplitHostPort(a)
		Command(t, addrs[0], "CLUSTER", "MEET", host, port)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		ok := true
		for _, a := range addrs {
			if !strings.Contains(Command(t, a, "CLUSTER", "INFO").String(), "cluster_state:ok") {
				ok = false
			}
		}
		if ok {
			return addrs
		}
		if time.Now().After(deadline) {
			t.Fatal("the cluster did not reach a healthy state")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
