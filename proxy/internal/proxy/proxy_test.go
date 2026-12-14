package proxy

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tep-proxy/internal/config"
	"tep-proxy/internal/events"
)

// ---------- mock TEP server ----------

type tepMock struct {
	srv    *httptest.Server
	addr   string
	mu     sync.Mutex
	events map[string]map[string]any
}

func newTEP(t *testing.T, addr string) *tepMock {
	t.Helper()
	m := &tepMock{events: map[string]map[string]any{}}
	l, err := net.Listen("tcp", firstNonEmpty(addr, "127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	m.addr = l.Addr().String()
	m.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Events []map[string]any `json:"events"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		for _, e := range body.Events {
			m.events[e["event_id"].(string)] = e
		}
		m.mu.Unlock()
		_, _ = w.Write([]byte(`{"accepted":1,"failed":0,"results":[]}`))
	}))
	m.srv.Listener.Close()
	m.srv.Listener = l
	m.srv.Start()
	return m
}

func (m *tepMock) all() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []map[string]any
	for _, e := range m.events {
		out = append(out, e)
	}
	return out
}

func (m *tepMock) waitFor(t *testing.T, n int) []map[string]any {
	t.Helper()
	for i := 0; i < 500; i++ {
		if got := m.all(); len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected %d events, got %d", n, len(m.all()))
	return nil
}

// ---------- harness ----------

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type harness struct {
	proxy *httptest.Server
	tep   *tepMock
	logs  *lockedBuf
	em    *events.Emitter
}

func setup(t *testing.T, upstream http.Handler, mutate func(*config.Config)) *harness {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	tep := newTEP(t, "")
	t.Cleanup(func() { tep.srv.Close() })
	return setupWith(t, up.URL, tep, mutate)
}

func setupWith(t *testing.T, upstreamURL string, tep *tepMock, mutate func(*config.Config)) *harness {
	cfg := config.Defaults()
	cfg.OpenAIUpstream, cfg.AnthropicUpstream = upstreamURL, upstreamURL
	cfg.ServerURL, cfg.APIKey = tep.srv.URL, "tep_TESTKEY_SECRET"
	cfg.UserID, cfg.Source = "cfg-user", "cfg-source"
	if mutate != nil {
		mutate(&cfg)
	}
	logs := &lockedBuf{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	em := events.NewEmitter(events.Options{ServerURL: tep.srv.URL, APIKey: cfg.APIKey, BatchSize: 1, FlushInterval: 20 * time.Millisecond,
		QueueSize: 1000, RetryMax: 200, RetryBase: 10 * time.Millisecond, RetryCap: 50 * time.Millisecond, Log: log})
	p, err := New(cfg, em, log)
	if err != nil {
		t.Fatal(err)
	}
	ps := httptest.NewServer(p)
	t.Cleanup(ps.Close)
	return &harness{proxy: ps, tep: tep, logs: logs, em: em}
}

// rawClient does not add or decode Accept-Encoding / Content-Encoding, so it sees exact wire bytes.
var rawClient = &http.Client{Transport: &http.Transport{DisableCompression: true}}

const anthJSON = `{"id":"msg_1","type":"message","model":"claude-test","content":[{"type":"text","text":"RESPONSE-CONTENT"}],"usage":{"input_tokens":10,"cache_read_input_tokens":5,"cache_creation_input_tokens":2,"output_tokens":7}}`

func anthUpstream(t *testing.T, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Custom-Provider-Header", "keep-me")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, body)
	})
}

func post(t *testing.T, url, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := rawClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func ival(e map[string]any, k string) float64 {
	v, ok := e[k].(float64)
	if !ok {
		return -1
	}
	return v
}

// ---------- tests ----------

func TestPassThroughNonStreamingAnthropicAndEvent(t *testing.T) {
	var gotBody, gotKey string
	var gotHdr http.Header
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody, gotKey, gotHdr = string(b), r.Header.Get("X-Api-Key"), r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Custom-Provider-Header", "keep-me")
		_, _ = io.WriteString(w, anthJSON)
	}), nil)

	reqBody := `{"model":"claude-test","max_tokens":10,"messages":[{"role":"user","content":"PROMPT-CONTENT"}]}`
	resp := post(t, h.proxy.URL+"/v1/messages", reqBody, map[string]string{
		"X-Api-Key": "sk-ant-CLIENTKEY", "Anthropic-Version": "2023-06-01",
		"X-TEP-User": "bob", "X-TEP-Source": "claude-code", "X-TEP-Project": "7", "X-TEP-Tag-Team": "core",
	})
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)

	if string(got) != anthJSON || resp.StatusCode != 200 || resp.Header.Get("X-Custom-Provider-Header") != "keep-me" {
		t.Fatalf("response not passed through: %d %q %v", resp.StatusCode, got, resp.Header)
	}
	if gotBody != reqBody || gotKey != "sk-ant-CLIENTKEY" {
		t.Fatalf("request not forwarded untouched: body=%q key=%q", gotBody, gotKey)
	}
	for k := range gotHdr {
		if strings.HasPrefix(strings.ToLower(k), "x-tep-") {
			t.Fatalf("X-TEP header leaked to provider: %s", k)
		}
	}

	e := h.tep.waitFor(t, 1)[0]
	if e["provider"] != "anthropic" || e["model"] != "claude-test" || e["user_id"] != "bob" || e["source"] != "claude-code" || ival(e, "project_id") != 7 {
		t.Fatalf("identity wrong: %v", e)
	}
	// total input = 10 + 5 + 2; original == sent in observe mode
	if ival(e, "tokens_sent") != 17 || ival(e, "tokens_original") != 17 || ival(e, "cached_tokens") != 5 || ival(e, "cache_creation_tokens") != 2 || ival(e, "output_tokens") != 7 {
		t.Fatalf("counts wrong: %v", e)
	}
	if tags := e["tags"].(map[string]any); tags["team"] != "core" || tags["status"] != "200" {
		t.Fatalf("tags wrong: %v", tags)
	}
	if _, has := e["technique_applied"]; has {
		t.Fatal("observe mode must not set technique_applied")
	}
	for k := range e {
		if strings.HasPrefix(k, "cost_") {
			t.Fatalf("proxy must not send cost fields: %s", k)
		}
	}
}

func TestUpstreamErrorsPassThroughUnchangedAndEmitNothing(t *testing.T) {
	const errBody = `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "17")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, errBody)
	}), nil)
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"m"}`, nil)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 429 || string(b) != errBody || resp.Header.Get("Retry-After") != "17" {
		t.Fatalf("error response altered: %d %q %v", resp.StatusCode, b, resp.Header)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(h.tep.all()); n != 0 {
		t.Fatalf("no event expected for non-2xx, got %d", n)
	}
}

func TestOpenAIStreamWithoutUsageIsFlaggedAndRequestIsNotModified(t *testing.T) {
	var gotBody string
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c\",\"model\":\"gpt-test\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	}), nil)
	reqBody := `{"model":"gpt-test","stream":true,"messages":[]}`
	resp := post(t, h.proxy.URL+"/v1/chat/completions", reqBody, map[string]string{"Authorization": "Bearer sk-CLIENT"})
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if gotBody != reqBody || strings.Contains(gotBody, "stream_options") {
		t.Fatalf("request modified: %q", gotBody)
	}
	e := h.tep.waitFor(t, 1)[0]
	if e["usage_unavailable"] != true || e["model"] != "gpt-test" {
		t.Fatalf("expected usage_unavailable event: %v", e)
	}
	if _, has := e["tokens_sent"]; has {
		t.Fatalf("must not guess counts: %v", e)
	}
	if e["tags"].(map[string]any)["usage_unavailable_reason"] != "not_reported" {
		t.Fatalf("reason missing: %v", e["tags"])
	}
}

type sseCase struct {
	name, path, ctype string
	first, second     string
	check             func(t *testing.T, e map[string]any)
}

func TestSSEChunksAreForwardedWithoutBuffering(t *testing.T) {
	cases := []sseCase{
		{
			name: "anthropic", path: "/v1/messages",
			first:  "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-test\",\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n",
			second: "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":15}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			check: func(t *testing.T, e map[string]any) {
				if ival(e, "tokens_sent") != 25 || ival(e, "output_tokens") != 15 || e["model"] != "claude-test" {
					t.Fatalf("got %v", e)
				}
			},
		},
		{
			name: "openai", path: "/v1/chat/completions",
			first:  "data: {\"id\":\"c\",\"model\":\"gpt-test\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n",
			second: "data: {\"id\":\"c\",\"model\":\"gpt-test\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":40,\"prompt_tokens_details\":{\"cached_tokens\":64},\"completion_tokens_details\":{\"reasoning_tokens\":12}}}\n\ndata: [DONE]\n\n",
			check: func(t *testing.T, e map[string]any) {
				if ival(e, "tokens_sent") != 100 || ival(e, "cached_tokens") != 64 || ival(e, "output_tokens") != 40 || ival(e, "reasoning_tokens") != 12 {
					t.Fatalf("got %v", e)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			release := make(chan struct{})
			h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				_, _ = io.WriteString(w, c.first)
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-time.After(5 * time.Second):
				}
				_, _ = io.WriteString(w, c.second)
			}), nil)

			resp := post(t, h.proxy.URL+c.path, `{"model":"x","stream":true}`, map[string]string{"Anthropic-Version": "2023-06-01"})
			defer resp.Body.Close()
			buf := make([]byte, len(c.first))
			got := make(chan error, 1)
			go func() { _, err := io.ReadFull(resp.Body, buf); got <- err }()
			select {
			case err := <-got:
				if err != nil || string(buf) != c.first {
					t.Fatalf("first chunk wrong: %v %q", err, buf)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("first SSE chunk was buffered by the proxy until the stream ended")
			}
			close(release)
			rest, _ := io.ReadAll(resp.Body)
			if string(rest) != c.second {
				t.Fatalf("rest altered: %q", rest)
			}
			c.check(t, h.tep.waitFor(t, 1)[0])
		})
	}
}

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

func TestGzipResponsePassesThroughByteForByteAndUsageIsStillRead(t *testing.T) {
	wire := gz(anthJSON)
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("client Accept-Encoding not forwarded as-is: %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(wire)
	}), nil)
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, map[string]string{"Accept-Encoding": "gzip"})
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("Content-Encoding") != "gzip" || !bytes.Equal(got, wire) {
		t.Fatalf("gzip response altered: enc=%q equal=%v", resp.Header.Get("Content-Encoding"), bytes.Equal(got, wire))
	}
	e := h.tep.waitFor(t, 1)[0]
	if ival(e, "tokens_sent") != 17 || ival(e, "output_tokens") != 7 {
		t.Fatalf("usage not read from gzip body: %v", e)
	}
}

func TestUnsupportedEncodingForwardsUntouchedAndFlagsUsageUnavailable(t *testing.T) {
	wire := []byte("\x00\x01brotli-ish-bytes")
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "br")
		_, _ = w.Write(wire)
	}), nil)
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, nil)
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(got, wire) || resp.Header.Get("Content-Encoding") != "br" {
		t.Fatal("br response altered")
	}
	e := h.tep.waitFor(t, 1)[0]
	if e["usage_unavailable"] != true || e["tags"].(map[string]any)["usage_unavailable_reason"] != "unsupported_encoding" {
		t.Fatalf("got %v", e)
	}
}

func TestFailOpenWhenTEPServerIsKilledThenEventsAreDeliveredAfterRestart(t *testing.T) {
	up := httptest.NewServer(anthUpstream(t, anthJSON))
	defer up.Close()
	tep := newTEP(t, "")
	addr := tep.addr
	h := setupWith(t, up.URL, tep, nil)

	tep.srv.Close() // kill the TEP server
	const n = 5
	for i := 0; i < n; i++ {
		resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, nil)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(b) != anthJSON || resp.Header.Get("X-Custom-Provider-Header") != "keep-me" {
			t.Fatalf("request %d not forwarded untouched with TEP down: %d %q", i, resp.StatusCode, b)
		}
	}
	time.Sleep(150 * time.Millisecond) // let the emitter hit failures and back off

	tep2 := newTEP(t, addr) // restart on the same address
	defer tep2.srv.Close()
	if got := tep2.waitFor(t, n); len(got) != n {
		t.Fatalf("expected %d queued events delivered after restart, got %d", n, len(got))
	}
}

func TestUpstreamDownReturns502NotPanic(t *testing.T) {
	tep := newTEP(t, "")
	defer tep.srv.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	h := setupWith(t, url, tep, nil)
	resp := post(t, h.proxy.URL+"/v1/messages", `{}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestLogsNeverContainBodiesAuthHeadersOrKeys(t *testing.T) {
	h := setup(t, anthUpstream(t, anthJSON), nil)
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test","messages":[{"role":"user","content":"PROMPT-CONTENT"}]}`,
		map[string]string{"Authorization": "Bearer sk-CLIENT-SECRET", "X-Api-Key": "sk-ant-CLIENT-SECRET", "X-TEP-User": "bob"})
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	h.tep.waitFor(t, 1)
	logs := h.logs.String()
	for _, secret := range []string{"PROMPT-CONTENT", "RESPONSE-CONTENT", "sk-CLIENT-SECRET", "sk-ant-CLIENT-SECRET", "tep_TESTKEY_SECRET"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log leaks %q:\n%s", secret, logs)
		}
	}
}

func TestEmissionDisabledStillForwards(t *testing.T) {
	up := httptest.NewServer(anthUpstream(t, anthJSON))
	defer up.Close()
	cfg := config.Defaults()
	cfg.OpenAIUpstream, cfg.AnthropicUpstream, cfg.EmitEvents = up.URL, up.URL, false
	p, err := New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ps := httptest.NewServer(p)
	defer ps.Close()
	resp := post(t, ps.URL+"/v1/messages", `{}`, nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != anthJSON {
		t.Fatal("not forwarded")
	}
}

func TestIdentityResolutionOrderAndHashMode(t *testing.T) {
	cfg := config.Defaults()
	cfg.UserID, cfg.Source, cfg.ProjectID = "cfg-user", "cfg-src", 3
	p, _ := New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	h := http.Header{}
	id := p.identityFrom(h)
	if id.user != "cfg-user" || id.source != "cfg-src" || id.project == nil || *id.project != 3 {
		t.Fatalf("config fallback wrong: %+v", id)
	}
	h.Set("X-TEP-User", "hdr-user")
	h.Set("X-TEP-Source", "hdr-src")
	h.Set("X-TEP-Project", "9")
	h.Set("X-TEP-Tag-Ticket", "ABC-1")
	h.Set("X-TEP-Tag-", "ignored")
	id = p.identityFrom(h)
	if id.user != "hdr-user" || id.source != "hdr-src" || *id.project != 9 || id.tags["ticket"] != "ABC-1" || len(id.tags) != 1 {
		t.Fatalf("header precedence wrong: %+v", id)
	}

	cfg.UserID = ""
	p, _ = New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if got := p.identityFrom(http.Header{}).user; got == "" || got != cfg.ResolveUserID() {
		t.Fatalf("OS username fallback wrong: %q", got)
	}

	cfg.UserID, cfg.UserIDMode = "alice", "hash"
	p, _ = New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sum := sha256.Sum256([]byte("alice"))
	if got := p.identityFrom(http.Header{}).user; got != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash mode wrong: %q", got)
	}
	sum = sha256.Sum256([]byte("hdr-user"))
	hh := http.Header{}
	hh.Set("X-TEP-User", "hdr-user")
	if got := p.identityFrom(hh).user; got != hex.EncodeToString(sum[:]) {
		t.Fatalf("header user must be hashed too: %q", got)
	}
}

func TestNonTrackedPathsPassThroughWithoutEvents(t *testing.T) {
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	}), nil)
	resp, err := rawClient.Get(h.proxy.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != `{"data":[]}` {
		t.Fatalf("got %q", b)
	}
	time.Sleep(100 * time.Millisecond)
	if len(h.tep.all()) != 0 {
		t.Fatal("no events expected for untracked path")
	}
}
