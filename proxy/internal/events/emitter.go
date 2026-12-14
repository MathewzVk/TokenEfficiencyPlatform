// Package events defines the usage event and an asynchronous, bounded, retrying batch emitter.
// The emitter never blocks the request path: when its in-memory queue is full, events are dropped and counted.
package events

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Event mirrors the server's POST /v1/events schema. Cost fields are computed by the server and never sent.
type Event struct {
	EventID           string            `json:"event_id"`
	Model             string            `json:"model"`
	Provider          string            `json:"provider"`
	TokensOriginal    *int64            `json:"tokens_original,omitempty"`
	TokensSent        *int64            `json:"tokens_sent,omitempty"`
	CachedTokens      *int64            `json:"cached_tokens,omitempty"`
	CacheCreation     *int64            `json:"cache_creation_tokens,omitempty"`
	OutputTokens      *int64            `json:"output_tokens,omitempty"`
	ReasoningTokens   *int64            `json:"reasoning_tokens,omitempty"`
	UsageUnavailable  bool              `json:"usage_unavailable,omitempty"`
	StreamInterrupted bool              `json:"stream_interrupted,omitempty"`
	LatencyMs         int64             `json:"latency_ms"`
	Source            string            `json:"source"`
	UserID            string            `json:"user_id"`
	ProjectID         *int64            `json:"project_id,omitempty"`
	Tags              map[string]string `json:"tags"`
	TechniqueApplied  *string           `json:"technique_applied,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
}

func NewID() string {
	var b [16]byte
	_, _ = cryptorand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type Options struct {
	ServerURL     string
	APIKey        string
	BatchSize     int
	FlushInterval time.Duration
	QueueSize     int
	RetryMax      int
	RetryBase     time.Duration
	RetryCap      time.Duration
	Client        *http.Client
	Log           *slog.Logger
}

type Emitter struct {
	o         Options
	ch        chan Event
	wg        sync.WaitGroup
	stop      chan struct{}
	closeOnce sync.Once
	Dropped   atomic.Int64
	Sent      atomic.Int64
	Failed    atomic.Int64
}

func NewEmitter(o Options) *Emitter {
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 10 * time.Second}
	}
	if o.RetryCap == 0 {
		o.RetryCap = 30 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	e := &Emitter{o: o, ch: make(chan Event, o.QueueSize), stop: make(chan struct{})}
	e.wg.Add(1)
	go e.run()
	return e
}

// Emit enqueues without ever blocking. It returns false if the event was dropped because the queue is full.
func (e *Emitter) Emit(ev Event) bool {
	select {
	case e.ch <- ev:
		return true
	default:
		e.Dropped.Add(1)
		return false
	}
}

// Close flushes what is queued (with retries) until ctx expires, then stops.
func (e *Emitter) Close(ctx context.Context) {
	e.closeOnce.Do(func() { close(e.stop) })
	done := make(chan struct{})
	go func() { e.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (e *Emitter) run() {
	defer e.wg.Done()
	batch := make([]Event, 0, e.o.BatchSize)
	tick := time.NewTicker(e.o.FlushInterval)
	defer tick.Stop()
	flush := func() {
		if len(batch) > 0 {
			e.deliver(batch)
			batch = batch[:0]
		}
	}
	for {
		select {
		case ev := <-e.ch:
			batch = append(batch, ev)
			if len(batch) >= e.o.BatchSize {
				flush()
			}
		case <-tick.C:
			flush()
		case <-e.stop:
			for {
				select {
				case ev := <-e.ch:
					batch = append(batch, ev)
					if len(batch) >= e.o.BatchSize {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

type ingestResponse struct {
	Accepted int `json:"accepted"`
	Failed   int `json:"failed"`
	Results  []struct {
		Index int    `json:"index"`
		Error string `json:"error"`
	} `json:"results"`
}

// deliver posts one batch, retrying network errors, 429 and 5xx with exponential backoff and jitter.
// event_id makes retries idempotent on the server. Never logs the API key or event content.
func (e *Emitter) deliver(batch []Event) {
	body, err := json.Marshal(map[string]any{"events": batch})
	if err != nil {
		e.Failed.Add(int64(len(batch)))
		return
	}
	backoff := e.o.RetryBase
	for attempt := 0; ; attempt++ {
		retry, perr := e.post(body, len(batch))
		if perr == nil {
			return
		}
		if !retry || attempt >= e.o.RetryMax {
			e.Failed.Add(int64(len(batch)))
			e.o.Log.Warn("dropping event batch", "events", len(batch), "reason", perr.Error())
			return
		}
		sleep := backoff/2 + time.Duration(rand.Int64N(int64(backoff/2)+1))
		select {
		case <-time.After(sleep):
		case <-e.stop:
			// Shutting down: one last quick attempt cadence, but do not wait out long backoffs.
			if attempt >= 1 {
				e.Failed.Add(int64(len(batch)))
				return
			}
		}
		if backoff *= 2; backoff > e.o.RetryCap {
			backoff = e.o.RetryCap
		}
	}
}

func (e *Emitter) post(body []byte, n int) (retry bool, err error) {
	req, err := http.NewRequest(http.MethodPost, e.o.ServerURL+"/v1/events", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.o.APIKey)
	resp, err := e.o.Client.Do(req)
	if err != nil {
		return true, fmt.Errorf("network error")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == 200 || resp.StatusCode == 207:
		var r ingestResponse
		if json.Unmarshal(raw, &r) == nil && r.Failed > 0 {
			// Per-event rejections are permanent; log counts and reasons only (reasons contain no values).
			e.o.Log.Warn("server rejected some events", "failed", r.Failed, "accepted", r.Accepted)
			for _, x := range r.Results {
				if x.Error != "" {
					e.o.Log.Debug("event rejected", "index", x.Index, "reason", x.Error)
				}
			}
		}
		e.Sent.Add(int64(n))
		return false, nil
	case resp.StatusCode == 429 || resp.StatusCode >= 500:
		return true, fmt.Errorf("server status %d", resp.StatusCode)
	default:
		return false, fmt.Errorf("server status %d", resp.StatusCode)
	}
}
