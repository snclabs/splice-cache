// Command loadgen measures what partial reuse costs and saves on a running
// server, as the share of already-seen conditions in the traffic varies.
//
// For each overlap level it sends the same sequence of two-condition
// questions twice: once with the result cache bypassed (every result
// computed) and once normally. It reports successes, failures, computations
// actually run, the share of cacheable results reused, and latency.
//
//	go run ./bench/loadgen -addr 127.0.0.1:7410 -token-file <admin token or runtime file>
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type reply struct {
	Cache struct {
		Eligible, Reused, Computed int
	} `json:"cache"`
	Work struct {
		LeafExecutions int `json:"leaf_executions"`
	} `json:"work"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

type result struct {
	ok, failed, eligible, reused, executed int
	lat                                    []time.Duration
	elapsed                                time.Duration
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7410", "API address")
	tokenFile := flag.String("token-file", "", "file holding an operator or admin token (bypass needs it)")
	n := flag.Int("n", 2000, "questions per run")
	workers := flag.Int("c", 8, "concurrent clients")
	repeats := flag.Int("repeats", 5, "independent repetitions per cell")
	seed := flag.Int64("seed", 1, "seed of the question sequence")
	flag.Parse()

	token := ""
	if *tokenFile != "" {
		raw, err := os.ReadFile(*tokenFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "loadgen:", err)
			os.Exit(2)
		}
		var rt struct{ Token string }
		if json.Unmarshal(raw, &rt) == nil && rt.Token != "" {
			token = rt.Token
		} else {
			token = strings.TrimSpace(string(raw))
		}
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *workers * 2}}
	services := []string{"Alpha", "Beta", "Gamma"}

	fmt.Println("| Overlap | Cache | OK | Failed | Computations run | Results reused | Reuse rate | p50 (ms) | p95 (ms) | Requests/s |")
	fmt.Println("|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|")
	run := 0
	for _, overlap := range []int{0, 25, 50, 75, 100} {
		for _, mode := range []string{"bypass", "normal"} {
			var cells []result
			for rep := 0; rep < *repeats; rep++ {
				run++
				// Each run uses its own namespace, so it starts from an empty cache,
				// and its own stretch of never-seen conditions.
				ns := fmt.Sprintf("bench-%d-%d", time.Now().UnixNano()%1e9, run)
				rng := rand.New(rand.NewSource(*seed + int64(rep)))
				fresh := 0
				condition := func() string {
					svc := services[rng.Intn(len(services))]
					if rng.Intn(100) < overlap {
						// one of a small set of conditions that keeps coming back
						return fmt.Sprintf("%s %d대는 %d시간", svc, 1+rng.Intn(3), 100*(1+rng.Intn(4)))
					}
					fresh++
					return fmt.Sprintf("%s %d대는 %d분", svc, 1+rng.Intn(3), 1000+fresh)
				}
				questions := make([]string, *n)
				for i := range questions {
					a, b := condition(), condition()
					questions[i] = "서울에서 " + a + ", " + b + " 쓴 합계는?"
				}
				cells = append(cells, drive(client, *addr, token, ns, mode, questions, *workers))
			}
			// Report the median repetition by p95, and the spread across repetitions.
			sort.Slice(cells, func(i, j int) bool { return pct(cells[i].lat, 95) < pct(cells[j].lat, 95) })
			m := cells[len(cells)/2]
			rate := "n/a"
			if m.eligible > 0 && mode == "normal" {
				rate = fmt.Sprintf("%.1f%%", 100*float64(m.reused)/float64(m.eligible))
			}
			fmt.Printf("| %d%% | %s | %d | %d | %d | %d | %s | %.3f | %.3f (%.3f–%.3f) | %.0f |\n", overlap, mode, m.ok, m.failed, m.executed, m.reused, rate,
				ms(pct(m.lat, 50)), ms(pct(m.lat, 95)), ms(pct(cells[0].lat, 95)), ms(pct(cells[len(cells)-1].lat, 95)), float64(m.ok)/m.elapsed.Seconds())
		}
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func pct(lat []time.Duration, p int) time.Duration {
	if len(lat) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), lat...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[(len(s)-1)*p/100]
}

func drive(client *http.Client, addr, token, ns, mode string, questions []string, workers int) result {
	var mu sync.Mutex
	var res result
	next := make(chan string)
	var wg sync.WaitGroup
	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for q := range next {
				body, _ := json.Marshal(map[string]any{"query": q, "namespace": ns, "cache": mode})
				req, _ := http.NewRequest("POST", "http://"+addr+"/v1/ask", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				t0 := time.Now()
				resp, err := client.Do(req)
				var r reply
				if err == nil {
					raw, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					json.Unmarshal(raw, &r)
				}
				d := time.Since(t0)
				mu.Lock()
				if err != nil || resp.StatusCode != 200 {
					res.failed++
				} else {
					res.ok++
					res.eligible += r.Cache.Eligible
					res.reused += r.Cache.Reused
					res.executed += r.Work.LeafExecutions
					res.lat = append(res.lat, d)
				}
				mu.Unlock()
			}
		}()
	}
	for _, q := range questions {
		next <- q
	}
	close(next)
	wg.Wait()
	res.elapsed = time.Since(start)
	return res
}
