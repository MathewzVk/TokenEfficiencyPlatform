package events

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type collector struct {
	mu      sync.Mutex
	ids     map[string]bool
	batches []int
	auth    []string
	status  func(call int) int
	calls   atomic.Int32
}

func newCollector() *collector { return &collector{ids: map[string]bool{}} }

func (c *collector) handler(w http.ResponseWriter, r *http.Request) {
	n := int(c.calls.Add(1))
	if c.status != nil {
		if s := c.status(n); s != 200 {
			w.WriteHeader(s)
			return
		}
	}
	var body struct {
		Events []Event `json:"events"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c.mu.Lock()
	for _, e := range body.Events {
		c.ids[e.EventID] = true
	}
	c.batches = append(c.batches, len(body.Events))
	c.auth = append(c.auth, r.Header.Get("Authorization"))
	c.mu.Unlock()
	w.WriteHeader(200)
	_, _ = w.Write([]byte(`{"accepted":1,"failed":0,"results":[]}`))
}

func (c *collector) unique() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.ids) }

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func opts(url string) Options {
	return Options{ServerURL: url, APIKey: "tep_SECRETKEY", BatchSize: 3, FlushInterval: 30 * time.Millisecond,
		QueueSize: 100, RetryMax: 10, RetryBase: 5 * time.Millisecond, RetryCap: 20 * time.Millisecond}
}

func ev() Event {
	return Event{EventID: NewID(), Model: "m", Provider: "p", LatencyMs: 1, Source: "s", UserID: "u", Tags: map[string]string{}, CreatedAt: time.Now()}
}

func TestBatchesBySizeAndByInterval(t *testing.T) {
	c := newCollector()
	srv := httptest.NewServer(http.HandlerFunc(c.handler))
	defer srv.Close()
	em := NewEmitter(opts(srv.URL))
	for i := 0; i < 7; i++ {
		em.Emit(ev())
	}
	eventually(t, func() bool { return c.unique() == 7 })
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.batches {
		if n > 3 {
			t.Fatalf("batch larger than batch_size: %v", c.batches)
		}
	}
	for _, a := range c.auth {
		if a != "Bearer tep_SECRETKEY" {
			t.Fatalf("missing bearer auth: %q", a)
		}
	}
}

func TestRetriesOn5xxAndDeliversOnce(t *testing.T) {
	c := newCollector()
	c.status = func(call int) int {
		if call <= 3 {
			return 503
		}
		return 200
	}
	srv := httptest.NewServer(http.HandlerFunc(c.handler))
	defer srv.Close()
	em := NewEmitter(opts(srv.URL))
	em.Emit(ev())
	eventually(t, func() bool { return c.unique() == 1 })
	if c.calls.Load() != 4 {
		t.Fatalf("expected 3 failures + 1 success, got %d calls", c.calls.Load())
	}
	if em.Failed.Load() != 0 {
		t.Fatal("batch must not count as failed")
	}
}

func TestDoesNotRetryOnClientError(t *testing.T) {
	c := newCollector()
	c.status = func(int) int { return 401 }
	srv := httptest.NewServer(http.HandlerFunc(c.handler))
	defer srv.Close()
	em := NewEmitter(opts(srv.URL))
	em.Emit(ev())
	eventually(t, func() bool { return em.Failed.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	if c.calls.Load() != 1 {
		t.Fatalf("401 must not be retried, calls=%d", c.calls.Load())
	}
}

func TestGivesUpAfterRetryMax(t *testing.T) {
	c := newCollector()
	c.status = func(int) int { return 500 }
	srv := httptest.NewServer(http.HandlerFunc(c.handler))
	defer srv.Close()
	o := opts(srv.URL)
	o.RetryMax = 2
	em := NewEmitter(o)
	em.Emit(ev())
	eventually(t, func() bool { return em.Failed.Load() == 1 })
	if c.calls.Load() != 3 {
		t.Fatalf("expected 1 try + 2 retries, got %d", c.calls.Load())
	}
}

func TestEmitNeverBlocksAndDropsWhenQueueFull(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(200)
	}))
	defer srv.Close()
	defer close(release)
	o := opts(srv.URL)
	o.BatchSize, o.QueueSize = 1, 2
	em := NewEmitter(o)
	start := time.Now()
	for i := 0; i < 50; i++ {
		em.Emit(ev())
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("Emit blocked")
	}
	if em.Dropped.Load() < 40 {
		t.Fatalf("expected most events dropped, dropped=%d", em.Dropped.Load())
	}
}

func TestLogsNeverContainAPIKeyOrEventContent(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	c := newCollector()
	c.status = func(int) int { return 500 }
	srv := httptest.NewServer(http.HandlerFunc(c.handler))
	defer srv.Close()
	o := opts(srv.URL)
	o.RetryMax = 1
	o.Log = slog.New(slog.NewTextHandler(&lockedWriter{&buf, &mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	em := NewEmitter(o)
	e := ev()
	e.UserID = "user-should-not-appear"
	em.Emit(e)
	eventually(t, func() bool { return em.Failed.Load() == 1 })
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(buf.String(), "tep_SECRETKEY") || strings.Contains(buf.String(), "user-should-not-appear") {
		t.Fatalf("log leaks secret or content: %s", buf.String())
	}
}

type lockedWriter struct {
	b  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func TestCloseFlushesQueued(t *testing.T) {
	c := newCollector()
	srv := httptest.NewServer(http.HandlerFunc(c.handler))
	defer srv.Close()
	o := opts(srv.URL)
	o.FlushInterval = time.Hour
	o.BatchSize = 100
	em := NewEmitter(o)
	for i := 0; i < 5; i++ {
		em.Emit(ev())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	em.Close(ctx)
	if c.unique() != 5 {
		t.Fatalf("close must flush, got %d", c.unique())
	}
}

func TestEventJSONOmitsCostFieldsAndNullCounts(t *testing.T) {
	e := ev()
	e.UsageUnavailable = true
	b, _ := json.Marshal(e)
	s := string(b)
	for _, bad := range []string{"cost_", "tokens_sent", "tokens_original"} {
		if strings.Contains(s, bad) {
			t.Fatalf("unexpected %q in %s", bad, s)
		}
	}
	if !strings.Contains(s, `"usage_unavailable":true`) {
		t.Fatal("missing flag")
	}
}
