package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/snclabs/splice-cache/internal/storetest"
)

func TestSlotOf(t *testing.T) {
	cases := map[string]int{"123456789": 12739, "foo": 12182, "{user1000}.following": slotOf("user1000"), "a{}b": slotOf("a{}b")}
	for key, want := range cases {
		if got := slotOf(key); got != want {
			t.Errorf("slotOf(%q) = %d, want %d", key, got, want)
		}
	}
	if slotOf("sc:v1:{abc}:entry:1") != slotOf("sc:v1:{abc}:epoch") {
		t.Error("keys of one scope must share a slot")
	}
}

func clusterStore(t *testing.T, addrs []string) *Remote {
	r, err := NewRemote(RemoteOptions{URL: "resp://" + addrs[0] + "/0", Prefix: "sc:test", Timeout: 2 * time.Second, MaxEntry: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// The store contract holds on a cluster, and the scopes really spread over
// its nodes.
func TestStoreContractOnCluster(t *testing.T) {
	addrs := storetest.StartCluster(t)
	r := clusterStore(t, addrs)
	runContract(t, r)
	if !r.c.isCluster() {
		t.Fatal("the client did not recognise the cluster")
	}
	ctx := context.Background()
	for i := 0; i < 40; i++ {
		e := entry(key(i), time.Minute, 1)
		e.Sources = nil
		if refused, err := r.Publish(ctx, fmt.Sprintf("scope-%d", i), e, Cond{Epoch: 1}); err != nil || refused != "" {
			t.Fatalf("publish on the cluster: %q %v", refused, err)
		}
	}
	used := 0
	for _, a := range addrs {
		if n, _ := storetest.Command(t, a, "DBSIZE").AsInt(); n > 0 {
			used++
		}
	}
	if used != len(addrs) {
		t.Errorf("scopes landed on %d of %d nodes", used, len(addrs))
	}
	for i := 0; i < 40; i++ {
		if got, err := r.Get(ctx, fmt.Sprintf("scope-%d", i), []string{key(i)}); err != nil || got[0] == nil {
			t.Fatalf("read back from the cluster: %v", err)
		}
	}
	scopes, err := r.Scopes(ctx)
	if err != nil || len(scopes) < 40 {
		t.Errorf("scopes listed: %d %v", len(scopes), err)
	}
}

// A slot table that is out of date is corrected by the cluster's redirection.
func TestClusterRedirectionIsFollowed(t *testing.T) {
	addrs := storetest.StartCluster(t)
	r := clusterStore(t, addrs)
	ctx := context.Background()
	if err := r.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.View(ctx, "moved", nil); err != nil {
		t.Fatal(err)
	}
	slot := slotOf("sc:test:{moved}:")
	r.c.topoMu.Lock()
	right := r.c.slotOwner[slot]
	for _, a := range addrs {
		if a != right {
			r.c.slotOwner[slot] = a // point the slot at the wrong node
			break
		}
	}
	r.c.topoMu.Unlock()
	if _, err := r.BumpEpoch(ctx, "moved"); err != nil {
		t.Fatalf("a stale slot table was not corrected: %v", err)
	}
	r.c.topoMu.RLock()
	fixed := r.c.slotOwner[slot]
	r.c.topoMu.RUnlock()
	if fixed != right {
		t.Errorf("slot owner %s, want %s", fixed, right)
	}
}
