package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func pct(d []time.Duration, p float64) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(float64(len(s)-1)*p)]
}

// TestOverheadBenchmark measures added latency (median, p95) in observe mode, and time-to-first-byte of an SSE stream,
// direct to a mock provider vs through the proxy (with the event emitter running). Run: TEP_BENCH=1 go test -run Overhead -v
// Loopback only: it measures the proxy's own overhead, not network or provider latency.
func TestOverheadBenchmark(t *testing.T) {
	if os.Getenv("TEP_BENCH") == "" {
		t.Skip("set TEP_BENCH=1 to run")
	}
	const n = 3000
	body := `{"model":"claude-test","max_tokens":10,"messages":[{"role":"user","content":"` + strings.Repeat("x", 2000) + `"}]}`

	plain := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, anthJSON)
	})
	h := setup(t, plain, nil)
	direct := httptest.NewServer(plain)
	defer direct.Close()

	client := &http.Client{Transport: &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 10}}
	run := func(url string) []time.Duration {
		out := make([]time.Duration, 0, n)
		for i := 0; i < n+200; i++ { // 200 warm-up
			start := time.Now()
			req, _ := http.NewRequest("POST", url+"/v1/messages", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if i >= 200 {
				out = append(out, time.Since(start))
			}
		}
		return out
	}
	// interleave in blocks to cancel drift
	d1, p1 := run(direct.URL), run(h.proxy.URL)
	d2, p2 := run(direct.URL), run(h.proxy.URL)
	d, p := append(d1, d2...), append(p1, p2...)
	t.Logf("non-streaming  direct   median=%v p95=%v", pct(d, .5), pct(d, .95))
	t.Logf("non-streaming  proxy    median=%v p95=%v", pct(p, .5), pct(p, .95))
	t.Logf("non-streaming  ADDED    median=%v p95=%v", pct(p, .5)-pct(d, .5), pct(p, .95)-pct(d, .95))

	// SSE: first chunk immediately, then a pause, then the rest.
	sse := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-test\",\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":15}}\n\n")
	})
	hs := setup(t, sse, nil)
	sdirect := httptest.NewServer(sse)
	defer sdirect.Close()
	ttfb := func(url string) []time.Duration {
		const m = 300
		out := make([]time.Duration, 0, m)
		for i := 0; i < m+20; i++ {
			start := time.Now()
			req, _ := http.NewRequest("POST", url+"/v1/messages", strings.NewReader(body))
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			one := make([]byte, 1)
			_, _ = io.ReadFull(resp.Body, one)
			first := time.Since(start)
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if i >= 20 {
				out = append(out, first)
			}
		}
		return out
	}
	sd1, sp1 := ttfb(sdirect.URL), ttfb(hs.proxy.URL)
	sd2, sp2 := ttfb(sdirect.URL), ttfb(hs.proxy.URL)
	sd, sp := append(sd1, sd2...), append(sp1, sp2...)
	t.Logf("SSE first-byte direct   median=%v p95=%v", pct(sd, .5), pct(sd, .95))
	t.Logf("SSE first-byte proxy    median=%v p95=%v", pct(sp, .5), pct(sp, .95))
	t.Logf("SSE first-byte ADDED    median=%v p95=%v", pct(sp, .5)-pct(sd, .5), pct(sp, .95)-pct(sd, .95))
}
