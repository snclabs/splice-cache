package core

import (
	"bufio"
	"context"
	"fmt"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/config"
	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/resp"
	"github.com/snclabs/splice-cache/internal/store"
)

// These tests need a real store server. Set SPLICECACHE_TEST_STORE_SERVER to the path
// of a store server binary: each test then starts its own instance on a free
// port with a private data directory, so it can stop, kill and restore it.
// Without it they are skipped and must be reported as NOT RUN.

type storeProc struct {
	t    *testing.T
	dir  string
	port int
	cmd  *exec.Cmd
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func startStore(t *testing.T, dir string, port int) *storeProc {
	bin := os.Getenv("SPLICECACHE_TEST_STORE_SERVER")
	if bin == "" {
		t.Skip("NOT RUN: set SPLICECACHE_TEST_STORE_SERVER to a store server binary")
	}
	if port == 0 {
		port = freePort(t)
	}
	p := &storeProc{t: t, dir: dir, port: port}
	p.start()
	t.Cleanup(func() { p.kill() })
	return p
}

func (p *storeProc) start() {
	bin := os.Getenv("SPLICECACHE_TEST_STORE_SERVER")
	p.cmd = exec.Command(bin, "--port", fmt.Sprint(p.port), "--bind", "127.0.0.1", "--dir", p.dir,
		"--appendonly", "yes", "--appendfsync", "everysec", "--maxmemory-policy", "noeviction", "--save", "")
	if err := p.cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p.port), 100*time.Millisecond); err == nil {
			c.Close()
			// The port opens before the append-only file is replayed.
			s := p.store()
			err := s.Ping(context.Background())
			s.Close()
			if err == nil {
				return
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	p.t.Fatal("the store server did not start")
}

func (p *storeProc) stop() { // orderly shutdown
	p.cmd.Process.Signal(syscall.SIGTERM)
	p.cmd.Wait()
}

func (p *storeProc) kill() { // crash
	if p.cmd != nil && p.cmd.ProcessState == nil {
		p.cmd.Process.Kill()
		p.cmd.Wait()
	}
}

func (p *storeProc) url() string { return fmt.Sprintf("resp://127.0.0.1:%d/0", p.port) }

func (p *storeProc) store() *store.Remote {
	s, err := store.NewRemote(store.RemoteOptions{URL: p.url(), Prefix: "sc:v1", Timeout: 2 * time.Second, MaxEntry: 1 << 20})
	if err != nil {
		p.t.Fatal(err)
	}
	return s
}

func remoteEnv(t *testing.T, p *storeProc, mutate func(*config.Config)) *testEnv {
	s := p.store()
	t.Cleanup(func() { s.Close() })
	return newEnv(t, func(c *config.Config) {
		c.Storage.Backend = "remote"
		if mutate != nil {
			mutate(c)
		}
	}, s, nil)
}

const (
	qAlpha = "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?"
	qBeta  = "서울에서 Beta 한 대를 100시간 쓰면 얼마야?"
	qGamma = "서울에서 Gamma 한 대를 100시간 쓰면 얼마야?"
)

// T09: results survive stopping the application and the store together; what
// expired while they were down is gone; no deadline moved.
func TestT09RestartKeepsValidEntries(t *testing.T) {
	dir := t.TempDir()
	p := startStore(t, dir, 0)
	e := remoteEnv(t, p, nil)
	if _, err := e.askWith(e.user, AskRequest{Query: qAlpha, TTLS: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.askWith(e.user, AskRequest{Query: qBeta, TTLS: 600}); err != nil {
		t.Fatal(err)
	}
	warm := e.ask(qBeta)
	before, _ := e.Entry(context.Background(), e.user, "demo", warm.Nodes[0].Entry)

	e.Store.Close() // the application goes down ...
	p.stop()        // ... and so does the store, in an orderly way
	time.Sleep(2500 * time.Millisecond)
	p.start()

	e2 := remoteEnv(t, p, nil) // a new process: nothing in memory
	r := e2.ask(qBeta)
	if r.Cache.Status != "full" || r.Work.LeafExecutions != 0 {
		t.Fatalf("a valid entry was lost by the restart: %+v", r.Cache)
	}
	after, _ := e2.Entry(context.Background(), e2.user, "demo", r.Nodes[0].Entry)
	if !after.Expires.Equal(before.Expires) {
		t.Errorf("the deadline moved across the restart: %v -> %v", before.Expires, after.Expires)
	}
	if r := e2.ask(qAlpha); r.Cache.Status != "miss" || r.Work.LeafExecutions != 1 {
		t.Errorf("an entry that expired during the outage was served: %+v", r.Cache)
	}
}

// T09 (crash part): how much a hard kill loses with appendfsync everysec.
func TestT09CrashLossIsReported(t *testing.T) {
	dir := t.TempDir()
	p := startStore(t, dir, 0)
	e := remoteEnv(t, p, nil)
	const settled, burst = 30, 30
	for i := 1; i <= settled; i++ {
		e.ask(fmt.Sprintf("서울에서 Alpha %d대를 100시간 쓰면 얼마야?", i))
	}
	time.Sleep(1500 * time.Millisecond) // more than one fsync interval
	for i := 1; i <= burst; i++ {
		e.ask(fmt.Sprintf("서울에서 Beta %d대를 100시간 쓰면 얼마야?", i))
	}
	p.kill() // no shutdown, no final sync
	e.Store.Close()
	p.start()
	e2 := remoteEnv(t, p, nil)
	lostSettled, lostBurst := 0, 0
	for i := 1; i <= settled; i++ {
		if r := e2.ask(fmt.Sprintf("서울에서 Alpha %d대를 100시간 쓰면 얼마야?", i)); r.Cache.Status != "full" {
			lostSettled++
		}
	}
	for i := 1; i <= burst; i++ {
		if r := e2.ask(fmt.Sprintf("서울에서 Beta %d대를 100시간 쓰면 얼마야?", i)); r.Cache.Status != "full" {
			lostBurst++
		}
	}
	t.Logf("EVIDENCE crash loss: %d of %d entries written more than 1.5 s before the kill were lost; %d of %d written in the last moments were lost", lostSettled, settled, lostBurst, burst)
	if lostSettled != 0 {
		t.Errorf("entries older than the fsync interval were lost: %d", lostSettled)
	}
}

// T10: two servers, one store, twenty simultaneous requests for one key.
func TestT10TwoServersComputeOnce(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	a, b := remoteEnv(t, p, nil), remoteEnv(t, p, nil)
	var runs atomic.Int32
	hook := func(*graph.Node) { runs.Add(1); time.Sleep(150 * time.Millisecond) }
	a.Hooks.BeforeLeaf, b.Hooks.BeforeLeaf = hook, hook
	var wg sync.WaitGroup
	var computed, joined, failed atomic.Int32
	for i := 0; i < 20; i++ {
		env := a
		if i%2 == 1 {
			env = b
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := env.askWith(env.user, AskRequest{Query: qAlpha})
			if err != nil || amount(t, r, "amount") != 10000 {
				failed.Add(1)
				return
			}
			computed.Add(int32(r.Cache.Computed))
			joined.Add(int32(r.Cache.Joined))
		}()
	}
	wg.Wait()
	if runs.Load() != 1 || computed.Load() != 1 || joined.Load() != 19 || failed.Load() != 0 {
		t.Errorf("runs=%d computed=%d joined=%d failed=%d, want 1/1/19/0", runs.Load(), computed.Load(), joined.Load(), failed.Load())
	}
}

// T10 (failure part): the server computing a result stops; another takes over
// within the time limit, and the first one's late result is refused.
func TestT10OwnerFailureIsTakenOver(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	short := func(c *config.Config) { c.Storage.LeaseTTLMs = 400; c.Limits.WaitForLeaderMs = 5000 }
	a, b := remoteEnv(t, p, short), remoteEnv(t, p, short)
	stuck, release := make(chan struct{}), make(chan struct{})
	a.Hooks.Frozen = func() bool { return true }                       // "a" has stopped: it renews nothing
	a.Hooks.BeforeLeaf = func(*graph.Node) { close(stuck); <-release } // and hangs while owning the computation
	lateDone := make(chan *Response, 1)
	go func() {
		r, _ := a.askWith(a.user, AskRequest{Query: qAlpha})
		lateDone <- r
	}()
	<-stuck
	start := time.Now()
	r, err := b.askWith(b.user, AskRequest{Query: qAlpha})
	took := time.Since(start)
	if err != nil || r.Cache.Computed != 1 || amount(t, r, "amount") != 10000 {
		t.Fatalf("takeover failed: %+v %v", r, err)
	}
	if took < 300*time.Millisecond || took > 3*time.Second {
		t.Errorf("takeover took %v; expected roughly the lease time", took)
	}
	t.Logf("EVIDENCE takeover after owner failure: %v (lease 400 ms)", took.Round(time.Millisecond))
	close(release) // the stuck owner wakes up and tries to publish
	late := <-lateDone
	if late == nil || late.Nodes[0].Stored == nil || *late.Nodes[0].Stored {
		t.Errorf("the expired owner's result was stored: %+v", late)
	}
	if got := a.Metrics.PublishRefused.Values()[`reason="lease_lost"`]; got != 1 {
		t.Errorf("lease_lost refusals = %d, want 1", got)
	}
}

// Results and invalidations made by one server are seen by the other.
func TestRemoteStoreSharedAcrossServers(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	a, b := remoteEnv(t, p, nil), remoteEnv(t, p, nil)
	a.ask(qA)
	r := b.ask(qB)
	if r.Cache.Reused != 1 || r.Work.LeafExecutions != 1 {
		t.Fatalf("server b did not reuse server a's result: %+v", r.Cache)
	}
	if c := a.ask(qC); c.Cache.Status != "full" {
		t.Fatalf("server a did not reuse server b's result: %+v", c.Cache)
	}
	b.ask(qA) // b now holds local copies
	a.setPrice("seoul", "alpha", 120)
	if r := b.ask(qA); amount(t, r, "total") != 32000 {
		t.Errorf("server b served a result from before server a's price change: %v", r.Data)
	}
	// Explanations are available from either server.
	if _, err := a.Explain(context.Background(), a.user, "demo", r.RequestID); err != nil {
		time.Sleep(300 * time.Millisecond) // traces are shared asynchronously
		if _, err := a.Explain(context.Background(), a.user, "demo", r.RequestID); err != nil {
			t.Errorf("server a cannot explain server b's request: %v", err)
		}
	}
}

// Store outage: questions that depend on versioned sources are refused, the
// process stays alive, and it recovers without serving anything unverified.
func TestStoreOutageIsDegradedNotWrong(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	e := remoteEnv(t, p, nil)
	e.ask(qAlpha)
	p.stop()
	_, err := e.askWith(e.user, AskRequest{Query: qAlpha})
	if err == nil || err.Status != 503 || !err.Retryable {
		t.Fatalf("with the store down, a source-dependent answer must be refused: %v", err)
	}
	if _, bad := e.Degraded()["store"]; !bad {
		t.Error("the outage was not reported as degraded")
	}
	p.start()
	if r := e.ask(qAlpha); r.Cache.Status != "full" || amount(t, r, "amount") != 10000 {
		t.Errorf("after recovery: %+v", r.Cache)
	}
	if len(e.Degraded()) != 0 {
		t.Error("still degraded after recovery")
	}
}

// T14 (restore part): a backup taken before an invalidation is restored. The
// invalidated result must not come back; a new generation guarantees it.
func TestT14RestoreDoesNotResurrectInvalidatedEntries(t *testing.T) {
	dir := t.TempDir()
	p := startStore(t, dir, 0)
	e := remoteEnv(t, p, nil)
	e.ask(qAlpha)
	e.ask(qBeta)
	// Take a consistent backup: rewrite the append-only file, wait, copy the directory.
	backup := t.TempDir()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", p.port))
	if err != nil {
		t.Fatal(err)
	}
	conn.Write(resp.AppendCommand(nil, "BGREWRITEAOF"))
	if v, err := resp.ReadValue(bufio.NewReader(conn), 1<<16); err != nil || v.Kind == resp.Error {
		t.Fatalf("the store refused to rewrite its append-only file: %v %v", v, err)
	}
	conn.Close()
	time.Sleep(1500 * time.Millisecond)
	if err := exec.Command("cp", "-a", filepath.Join(dir, "appendonlydir"), backup).Run(); err != nil {
		t.Fatal(err)
	}
	// After the backup, the Alpha price changes: its old result is invalid from here on.
	e.setPrice("seoul", "alpha", 120)
	if r := e.ask(qAlpha); amount(t, r, "amount") != 12000 {
		t.Fatal("setup")
	}
	e.Store.Close()
	p.stop()

	// Restore the older backup into a fresh volume and start on it.
	started := time.Now()
	restored := t.TempDir()
	if err := exec.Command("cp", "-a", filepath.Join(backup, "appendonlydir"), restored).Run(); err != nil {
		t.Fatal(err)
	}
	p2 := startStore(t, restored, 0)
	t.Logf("EVIDENCE restore time (copy + replay of a small data set): %v", time.Since(started).Round(time.Millisecond))

	// The restored data set knows nothing about the price change. Reading it
	// as is would bring the 10,000 result back:
	naive := remoteEnv(t, p2, nil)
	if r := naive.ask(qAlpha); amount(t, r, "amount") != 10000 {
		t.Fatalf("expected the restored (stale) state to show the hazard, got %v", r.Data)
	}
	// The documented procedure after a restore: start a new permission
	// generation, then re-apply source changes made since the backup.
	safe := remoteEnv(t, p2, func(c *config.Config) { c.Auth.PolicyEpoch = 2 })
	safe.setPrice("seoul", "alpha", 120)
	r := safe.ask(qAlpha)
	if r.Cache.Reused != 0 || amount(t, r, "amount") != 12000 {
		t.Errorf("a result invalidated before the restore was re-exposed: %+v %v", r.Cache, r.Data)
	}
	if r := safe.ask(qBeta); r.Cache.Reused != 0 {
		t.Errorf("the new generation must start empty: %+v", r.Cache)
	}
}

// A computation that takes longer than the lease keeps its ownership by
// renewing it, so its result is still stored.
func TestLeaseIsRenewedDuringALongComputation(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	e := remoteEnv(t, p, func(c *config.Config) { c.Storage.LeaseTTLMs = 300 })
	e.Hooks.BeforeLeaf = func(*graph.Node) { time.Sleep(900 * time.Millisecond) }
	r := e.ask(qAlpha)
	if r.Nodes[0].Stored == nil || !*r.Nodes[0].Stored {
		t.Fatalf("the result of a computation longer than the lease was not stored: %+v", r.Nodes[0])
	}
	if n := e.Metrics.PublishRefused.Values()[`reason="lease_lost"`]; n != 0 {
		t.Errorf("lease lost %d times", n)
	}
}

// A namespace at its budget on the remote store keeps caching: the least
// valuable entries make room for new ones.
func TestRemoteStoreMakesRoomWithinItsBudget(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	e := remoteEnv(t, p, func(c *config.Config) { c.Storage.MaxNamespaceBytes = 2500 })
	stored := 0
	for i := 1; i <= 12; i++ {
		r := e.ask(fmt.Sprintf("서울에서 Beta %d대를 100시간 쓰면 얼마야?", i))
		if amount(t, r, "amount") != int64(i)*20000 {
			t.Fatal("wrong amount under a tight budget")
		}
		if r.Nodes[0].Stored != nil && *r.Nodes[0].Stored {
			stored++
		}
		sc, _ := e.scopeOf(e.user, "demo")
		if b, _, _ := e.Store.Usage(context.Background(), sc.id); b > 2500 {
			t.Fatalf("byte budget exceeded: %d", b)
		}
	}
	if stored != 12 {
		t.Errorf("only %d of 12 results were stored; a full namespace should evict, not stop caching", stored)
	}
	if r := e.ask("서울에서 Beta 12대를 100시간 쓰면 얼마야?"); r.Cache.Status != "full" {
		t.Errorf("the most recent entry was not kept: %+v", r.Cache)
	}
	var out strings.Builder
	e.Metrics.Write(&out)
	if !strings.Contains(out.String(), `splicecache_entries_removed_total{cause="evicted_on_write"}`) || strings.Contains(out.String(), `cause="evicted_on_write"} 0`) {
		t.Errorf("entries removed to make room are not counted")
	}
}

// I: the sequence scenario against a real store server.
func TestScenarioSequencesOnRemoteStore(t *testing.T) {
	p := startStore(t, t.TempDir(), 0)
	e := remoteEnv(t, p, nil)
	f := &failures{t: t, name: "I remote sequences"}
	runSequence(t, e, f, rand.New(rand.NewSource(909)), scenarioCount(500), false)
	f.done()
}
