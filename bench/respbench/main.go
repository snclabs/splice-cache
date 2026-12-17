// Command respbench measures how fast a running server answers a repeated
// question over its RESP2 listener: every result behind the answer is already
// stored, so each request is a lookup that the server re-validates.
//
// It prints one Markdown table row per combination of connections and
// pipeline depth: throughput, and latency per round trip.
//
//	go run ./bench/respbench -addr 127.0.0.1:7411 -token-file <token file>
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/snclabs/splice-cache/internal/resp"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7411", "RESP2 listener address")
	tokenFile := flag.String("token-file", "", "file holding a token (not needed against a local demo server)")
	question := flag.String("question", "서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?", "question to repeat")
	total := flag.Int("n", 400000, "requests per run")
	runs := flag.Int("runs", 5, "runs per row; the median is reported")
	command := flag.String("command", "", "send this space-separated command instead of SPLICE.ASK with the question")
	matrix := flag.String("matrix", "1x1,10x1,50x1,50x16,200x1,200x16,400x1,400x16", "connections x pipeline depth, comma separated")
	flag.Parse()

	token := ""
	if *tokenFile != "" {
		raw, err := os.ReadFile(*tokenFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "respbench:", err)
			os.Exit(2)
		}
		var rt struct{ Token string }
		if json.Unmarshal(raw, &rt) == nil && rt.Token != "" {
			token = rt.Token
		} else {
			token = strings.TrimSpace(string(raw))
		}
	}
	request := resp.AppendCommand(nil, "SPLICE.ASK", *question)
	if *command != "" {
		parts := strings.Fields(*command)
		args := make([]any, len(parts))
		for i, part := range parts {
			args[i] = part
		}
		request = resp.AppendCommand(nil, args...)
	}
	// Warm up: the first ask computes, the second assembles, later ones are lookups.
	size := 0
	for i := 0; i < 3; i++ {
		c, rd, err := dial(*addr, token)
		if err != nil {
			fmt.Fprintln(os.Stderr, "respbench:", err)
			os.Exit(4)
		}
		c.Write(request)
		v, err := resp.ReadValue(rd, 1<<20)
		if err != nil || v.Kind == resp.Error {
			fmt.Fprintln(os.Stderr, "respbench: the question was not answered:", v.String(), err)
			os.Exit(6)
		}
		size = len(v.Str)
		c.Close()
	}
	fmt.Printf("Reply size %d bytes; %d requests per run; median of %d runs.\n\n", size, *total, *runs)
	fmt.Println("| Connections | Pipeline | Requests/s | p50 (ms) | p95 (ms) | p99 (ms) |")
	fmt.Println("|---:|---:|---:|---:|---:|---:|")
	for _, cell := range strings.Split(*matrix, ",") {
		var conns, depth int
		if _, err := fmt.Sscanf(cell, "%dx%d", &conns, &depth); err != nil || conns < 1 || depth < 1 {
			fmt.Fprintln(os.Stderr, "respbench: bad matrix cell", cell)
			os.Exit(2)
		}
		type outcome struct {
			rps           float64
			p50, p95, p99 time.Duration
		}
		var results []outcome
		for r := 0; r < *runs; r++ {
			rps, lat, err := run(*addr, token, request, conns, depth, *total)
			if err != nil {
				fmt.Fprintln(os.Stderr, "respbench:", err)
				os.Exit(4)
			}
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			at := func(p int) time.Duration { return lat[(len(lat)-1)*p/100] }
			results = append(results, outcome{rps, at(50), at(95), at(99)})
		}
		sort.Slice(results, func(i, j int) bool { return results[i].rps < results[j].rps })
		m := results[len(results)/2]
		ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
		fmt.Printf("| %d | %d | %.0f | %.3f | %.3f | %.3f |\n", conns, depth, m.rps, ms(m.p50), ms(m.p95), ms(m.p99))
	}
}

func dial(addr, token string) (net.Conn, *bufio.Reader, error) {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, nil, err
	}
	rd := bufio.NewReaderSize(c, 64*1024)
	if token != "" {
		c.Write(resp.AppendCommand(nil, "AUTH", token))
		if v, err := resp.ReadValue(rd, 1<<20); err != nil || v.Kind == resp.Error {
			c.Close()
			return nil, nil, fmt.Errorf("authentication failed: %s %v", v.String(), err)
		}
	}
	return c, rd, nil
}

// run drives conns connections, each sending batches of depth requests and
// reading their replies, until total requests were answered.
func run(addr, token string, request []byte, conns, depth, total int) (float64, []time.Duration, error) {
	batch := append([]byte(nil), request...)
	one := len(batch)
	for i := 1; i < depth; i++ {
		batch = append(batch, batch[:one]...)
	}
	var left atomic.Int64
	left.Store(int64(total))
	var mu sync.Mutex
	var all []time.Duration
	var firstErr error
	var wg sync.WaitGroup
	ready := make(chan struct{})
	for i := 0; i < conns; i++ {
		c, rd, err := dial(addr, token)
		if err != nil {
			return 0, nil, err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			lat := make([]time.Duration, 0, total/conns/depth+1)
			<-ready
			for left.Add(-int64(depth)) >= 0 {
				t0 := time.Now()
				if _, err := c.Write(batch); err != nil {
					mu.Lock()
					firstErr = err
					mu.Unlock()
					return
				}
				for k := 0; k < depth; k++ {
					v, err := resp.ReadValue(rd, 1<<20)
					if err != nil || v.Kind == resp.Error {
						mu.Lock()
						firstErr = fmt.Errorf("bad reply: %s %v", v.String(), err)
						mu.Unlock()
						return
					}
				}
				lat = append(lat, time.Since(t0))
			}
			mu.Lock()
			all = append(all, lat...)
			mu.Unlock()
		}()
	}
	start := time.Now()
	close(ready)
	wg.Wait()
	elapsed := time.Since(start)
	if firstErr != nil {
		return 0, nil, firstErr
	}
	if len(all) == 0 {
		return 0, nil, fmt.Errorf("no request completed")
	}
	return float64(len(all)*depth) / elapsed.Seconds(), all, nil
}
