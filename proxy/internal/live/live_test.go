//go:build live

// Opt-in live smoke test against the real providers. It is NOT part of the default test run: the build tag keeps it
// out of `go test ./...`. Run it with:  .\build.ps1 live   (or ./build.sh live, or: go test -tags live -v ./internal/live)
//
// Each provider runs only if its own key is set (OPENAI_API_KEY / ANTHROPIC_API_KEY); otherwise it is skipped.
// It sends tiny prompts (max ~32 output tokens) to the models in live.config.yaml (default: the cheapest), non-streaming and streaming, through the
// proxy, and checks that the emitted event matches the usage the provider itself reported in the same response.
// Keys are read from the environment, sent only as the client's own provider key, and never printed or logged.
package live

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"tep-proxy/internal/config"
	"tep-proxy/internal/events"
	"tep-proxy/internal/proxy"
)

// liveConfig holds the model names; they live in proxy/live.config.yaml (not in this file) and can be overridden by
// LIVE_OPENAI_MODEL / LIVE_ANTHROPIC_MODEL.
type liveConfig struct {
	OpenAIModel    string `yaml:"openai_model"`
	AnthropicModel string `yaml:"anthropic_model"`
}

func loadConfig(t *testing.T) liveConfig {
	t.Helper()
	var c liveConfig
	raw, err := os.ReadFile("../../live.config.yaml") // go test runs in the package directory
	if err != nil {
		t.Fatalf("cannot read live.config.yaml: %v", err)
	}
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatalf("invalid live.config.yaml: %v", err)
	}
	if v := os.Getenv("LIVE_OPENAI_MODEL"); v != "" {
		c.OpenAIModel = v
	}
	if v := os.Getenv("LIVE_ANTHROPIC_MODEL"); v != "" {
		c.AnthropicModel = v
	}
	return c
}

type collector struct {
	mu     sync.Mutex
	events map[string]map[string]any
}

func newCollector() (*collector, *httptest.Server) {
	c := &collector{events: map[string]map[string]any{}}
	return c, httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Events []map[string]any `json:"events"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		for _, e := range body.Events {
			c.events[e["event_id"].(string)] = e
		}
		c.mu.Unlock()
		_, _ = w.Write([]byte(`{"accepted":1,"failed":0,"results":[]}`))
	}))
}

func (c *collector) one(t *testing.T) map[string]any {
	t.Helper()
	for i := 0; i < 300; i++ {
		c.mu.Lock()
		for id, e := range c.events {
			delete(c.events, id)
			c.mu.Unlock()
			return e
		}
		c.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no event emitted")
	return nil
}

func setup(t *testing.T) (*httptest.Server, *collector) {
	col, tep := newCollector()
	t.Cleanup(tep.Close)
	cfg := config.Defaults() // real upstreams: api.openai.com, api.anthropic.com
	cfg.ServerURL, cfg.APIKey, cfg.Source, cfg.UserID = tep.URL, "tep_live_test", "live-smoke", "live-test"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	em := events.NewEmitter(events.Options{ServerURL: tep.URL, APIKey: cfg.APIKey, BatchSize: 1, FlushInterval: 20 * time.Millisecond,
		QueueSize: 100, RetryMax: 3, RetryBase: 20 * time.Millisecond, Log: log})
	p, err := proxy.New(cfg, em, log)
	if err != nil {
		t.Fatal(err)
	}
	ps := httptest.NewServer(p)
	t.Cleanup(ps.Close)
	return ps, col
}

func do(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()
	client := &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func num(m map[string]any, path ...string) (float64, bool) {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return 0, false
		}
		cur = mm[p]
	}
	f, ok := cur.(float64)
	return f, ok
}

// lastDataWith returns the last SSE data object containing a non-null usage block (read independently of the proxy).
func lastDataWith(body []byte, key string) map[string]any {
	var last map[string]any
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(line[5:])), &m) == nil && m[key] != nil {
			last = m
		}
	}
	return last
}

func report(t *testing.T, name string, ev map[string]any) {
	tags, _ := ev["tags"].(map[string]any)
	t.Logf("%s: model(reported)=%v tokens_sent=%v cached=%v cache_creation=%v output=%v reasoning=%v service_tier=%v flags(usage_unavailable=%v stream_interrupted=%v)",
		name, ev["model"], ev["tokens_sent"], ev["cached_tokens"], ev["cache_creation_tokens"], ev["output_tokens"],
		ev["reasoning_tokens"], tags["service_tier"], ev["usage_unavailable"], ev["stream_interrupted"])
}

func checkCommon(t *testing.T, ev map[string]any, provider string) {
	t.Helper()
	if ev["provider"] != provider || ev["source"] != "live-smoke" || ev["user_id"] != "live-test" {
		t.Fatalf("identity wrong: %v", ev)
	}
	if ev["usage_unavailable"] == true || ev["stream_interrupted"] == true {
		t.Fatalf("usage should have been observed: %v", ev)
	}
	if ev["tokens_original"] != ev["tokens_sent"] {
		t.Fatalf("observe mode: tokens_original must equal tokens_sent: %v", ev)
	}
	if _, has := ev["technique_applied"]; has {
		t.Fatalf("observe mode must not set technique_applied: %v", ev)
	}
}

func TestLiveOpenAI(t *testing.T) {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		t.Skip("OPENAI_API_KEY not set")
	}
	model := loadConfig(t).OpenAIModel
	if model == "" {
		t.Fatal("no OpenAI model configured (live.config.yaml or LIVE_OPENAI_MODEL)")
	}
	t.Logf("OpenAI model requested: %s", model)
	ps, col := setup(t)

	call := func(stream bool) (int, []byte) {
		body := map[string]any{"model": model, "max_completion_tokens": 32,
			"messages": []map[string]string{{"role": "user", "content": "Reply with one word: hi"}}}
		if stream {
			body["stream"] = true
			body["stream_options"] = map[string]any{"include_usage": true} // set by the client; the proxy never injects it
		}
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", ps.URL+"/v1/chat/completions", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		return do(t, req)
	}

	t.Run("non-streaming", func(t *testing.T) {
		status, body := call(false)
		if status != 200 {
			t.Fatalf("provider returned %d", status)
		}
		var resp map[string]any
		_ = json.Unmarshal(body, &resp)
		ev := col.one(t)
		report(t, "openai non-streaming", ev)
		checkCommon(t, ev, "openai")
		prompt, _ := num(resp, "usage", "prompt_tokens")
		completion, _ := num(resp, "usage", "completion_tokens")
		cached, _ := num(resp, "usage", "prompt_tokens_details", "cached_tokens")
		if ev["tokens_sent"] != prompt || ev["output_tokens"] != completion || ev["cached_tokens"] != cached {
			t.Fatalf("event does not match provider usage: prompt=%v completion=%v cached=%v event=%v", prompt, completion, cached, ev)
		}
		if r, ok := num(resp, "usage", "completion_tokens_details", "reasoning_tokens"); ok && ev["reasoning_tokens"] != r {
			t.Fatalf("reasoning tokens mismatch: %v vs %v", r, ev["reasoning_tokens"])
		}
	})

	t.Run("streaming", func(t *testing.T) {
		status, body := call(true)
		if status != 200 {
			t.Fatalf("provider returned %d", status)
		}
		chunk := lastDataWith(body, "usage")
		if chunk == nil {
			t.Fatal("provider sent no usage chunk even with include_usage")
		}
		ev := col.one(t)
		report(t, "openai streaming", ev)
		checkCommon(t, ev, "openai")
		prompt, _ := num(chunk, "usage", "prompt_tokens")
		completion, _ := num(chunk, "usage", "completion_tokens")
		if ev["tokens_sent"] != prompt || ev["output_tokens"] != completion {
			t.Fatalf("event does not match streamed usage: prompt=%v completion=%v event=%v", prompt, completion, ev)
		}
	})
}

func TestLiveAnthropic(t *testing.T) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		t.Skip("ANTHROPIC_API_KEY not set")
	}
	model := loadConfig(t).AnthropicModel
	if model == "" {
		t.Fatal("no Anthropic model configured (live.config.yaml or LIVE_ANTHROPIC_MODEL)")
	}
	t.Logf("Anthropic model requested: %s", model)
	ps, col := setup(t)

	call := func(stream bool) (int, []byte) {
		body := map[string]any{"model": model, "max_tokens": 20,
			"messages": []map[string]string{{"role": "user", "content": "Reply with one word: hi"}}}
		if stream {
			body["stream"] = true
		}
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", ps.URL+"/v1/messages", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
		return do(t, req)
	}
	total := func(u map[string]any) (sent, cached, out float64) {
		in, _ := num(u, "usage", "input_tokens")
		read, _ := num(u, "usage", "cache_read_input_tokens")
		create, _ := num(u, "usage", "cache_creation_input_tokens")
		out, _ = num(u, "usage", "output_tokens")
		return in + read + create, read, out
	}

	t.Run("non-streaming", func(t *testing.T) {
		status, body := call(false)
		if status != 200 {
			t.Fatalf("provider returned %d", status)
		}
		var resp map[string]any
		_ = json.Unmarshal(body, &resp)
		ev := col.one(t)
		report(t, "anthropic non-streaming", ev)
		checkCommon(t, ev, "anthropic")
		sent, cached, out := total(resp)
		if ev["tokens_sent"] != sent || ev["cached_tokens"] != cached || ev["output_tokens"] != out {
			t.Fatalf("event does not match provider usage: %v %v %v event=%v", sent, cached, out, ev)
		}
	})

	t.Run("streaming", func(t *testing.T) {
		status, body := call(true)
		if status != 200 {
			t.Fatalf("provider returned %d", status)
		}
		start := lastDataWith(body, "message") // message_start
		delta := lastDataWith(body, "usage")   // last message_delta
		if start == nil || delta == nil {
			t.Fatal("expected message_start and message_delta in the stream")
		}
		startMsg, _ := start["message"].(map[string]any)
		in, _ := num(startMsg, "usage", "input_tokens")
		read, _ := num(startMsg, "usage", "cache_read_input_tokens")
		create, _ := num(startMsg, "usage", "cache_creation_input_tokens")
		out, _ := num(delta, "usage", "output_tokens")
		ev := col.one(t)
		report(t, "anthropic streaming", ev)
		checkCommon(t, ev, "anthropic")
		if ev["tokens_sent"] != in+read+create || ev["output_tokens"] != out {
			t.Fatalf("event does not match streamed usage: sent=%v out=%v event=%v", in+read+create, out, ev)
		}
	})
}

// Runs without any API key: checks that the model names come from live.config.yaml and prints them.
func TestLiveConfigHasModels(t *testing.T) {
	c := loadConfig(t)
	if c.OpenAIModel == "" || c.AnthropicModel == "" {
		t.Fatalf("live.config.yaml must name both models: %+v", c)
	}
	t.Logf("models configured for the live test: openai=%s anthropic=%s", c.OpenAIModel, c.AnthropicModel)
}
