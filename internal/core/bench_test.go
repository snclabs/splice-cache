package core

import (
	"context"
	"testing"
)

// The lookup path: a repeated question whose every result is already stored.
func benchHit(b *testing.B, q string, parallel bool) {
	e := newEnv(&testing.T{}, nil, nil, nil)
	req := &AskRequest{Query: q, Namespace: "demo"}
	ctx := context.Background()
	if _, err := e.Ask(ctx, e.user, req, "bench", nil); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	if !parallel {
		for i := 0; i < b.N; i++ {
			if r, err := e.Ask(ctx, e.user, req, "bench", nil); err != nil || r.Cache.Status != "full" {
				b.Fatal("not a full hit")
			}
		}
		return
	}
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if r, err := e.Ask(ctx, e.user, req, "bench", nil); err != nil || r.Cache.Status != "full" {
				b.Fatal("not a full hit")
			}
		}
	})
}

func BenchmarkHitOneResult(b *testing.B) {
	benchHit(b, "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?", false)
}
func BenchmarkHitTwoResultsCombined(b *testing.B) { benchHit(b, qC, false) }
func BenchmarkHitOneResultParallel(b *testing.B) {
	benchHit(b, "서울에서 Alpha 한 대를 100시간 쓰면 얼마야?", true)
}
