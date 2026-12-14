package proxy

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"encoding/json"

	"tep-proxy/internal/capture"
	"tep-proxy/internal/config"
	"tep-proxy/internal/events"
)

func captureProxy(t *testing.T, upstream http.Handler, redact bool) (*httptest.Server, *capture.Writer, string) {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	cfg := config.Defaults()
	cfg.OpenAIUpstream, cfg.AnthropicUpstream, cfg.EmitEvents = up.URL, up.URL, false
	cfg.Source = "cap-source"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := filepath.Join(t.TempDir(), "rec")
	w, err := capture.Open(capture.Options{Dir: dir, Redact: redact, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(cfg, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	// emission is off (nil sink) so tracked paths need a sink: use a discarding one
	p.sink = discardSink{}
	p.WithCapture(w)
	ps := httptest.NewServer(p)
	t.Cleanup(ps.Close)
	return ps, w, dir
}

type discardSink struct{}

func (discardSink) Emit(events.Event) bool { return true }

func recordings(t *testing.T, w *capture.Writer, dir string) []capture.Record {
	t.Helper()
	w.Close()
	var out []capture.Record
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		rel, _ := filepath.Rel(dir, p)
		if err == nil && !fi.IsDir() && capture.IsCaptureFile(rel) {
			b, _ := os.ReadFile(p)
			var r capture.Record
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return nil
	})
	return out
}

func waitRecords(t *testing.T, w *capture.Writer, n int64) {
	for i := 0; i < 300 && w.Written.Load() < n; i++ {
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCaptureRecordsDecodedResponseWithoutHeadersSecretsAndRedactsBothDirections(t *testing.T) {
	respJSON := `{"model":"claude-test","content":[{"type":"text","text":"your key AKIAABCDEFGHIJKLMNOP"}],"usage":{"input_tokens":10,"output_tokens":5}}`
	gzipped := gz(respJSON)
	var forwarded string
	ps, w, dir := captureProxy(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		forwarded = string(b)
		rw.Header().Set("Content-Type", "application/json")
		rw.Header().Set("Content-Encoding", "gzip")
		rw.Header().Set("Request-Id", "req_123")
		_, _ = rw.Write(gzipped)
	}), true)

	reqBody := `{"model":"claude-test","messages":[{"role":"user","content":"token sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123 please"}]}`
	resp := post(t, ps.URL+"/v1/messages", reqBody, map[string]string{
		"Authorization": "Bearer sk-live-should-never-be-stored-12345678", "X-Api-Key": "sk-ant-never-store-1234567890123456",
		"Anthropic-Version": "2023-06-01", "Accept-Encoding": "gzip", "User-Agent": "my-cli/2.0", "X-TEP-User": "dana"})
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if forwarded != reqBody || string(got) != string(gzipped) {
		t.Fatal("capture must not alter what is forwarded or returned")
	}
	waitRecords(t, w, 1)
	recs := recordings(t, w, dir)
	if len(recs) != 1 {
		t.Fatalf("expected 1 recording, got %d", len(recs))
	}
	r := recs[0]
	if r.Path != "/v1/messages" || r.Provider != "anthropic" || r.Status != 200 || r.User != "dana" || r.Source != "cap-source" {
		t.Fatalf("metadata wrong: %+v", r)
	}
	if !strings.Contains(r.ResponseBody, `"model":"claude-test"`) || strings.Contains(r.ResponseBody, "AKIA") {
		t.Fatalf("response must be stored decoded (not gzip) and redacted: %q", r.ResponseBody)
	}
	if strings.Contains(r.RequestBody, "sk-ant-api03") || r.Redactions.Request != 1 || r.Redactions.Response != 1 {
		t.Fatalf("redaction wrong: %+v / %q", r.Redactions, r.RequestBody)
	}
	all, _ := json.Marshal(r)
	for _, secret := range []string{"sk-live-should-never", "never-store", "Bearer"} {
		if strings.Contains(string(all), secret) {
			t.Fatalf("recording contains %q:\n%s", secret, all)
		}
	}
	if r.RequestHeaders["user-agent"] != "my-cli/2.0" || len(r.RequestHeaders) != 3 || r.ResponseHeaders["request-id"] != "req_123" {
		t.Fatalf("header allowlist wrong: %v %v", r.RequestHeaders, r.ResponseHeaders)
	}
}

func TestCaptureRecordsStreamingResponsesAsRawSSE(t *testing.T) {
	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-test\",\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":15}}\n\n"
	ps, w, dir := captureProxy(t, sseHandler(sse), true)
	drain(post(t, ps.URL+"/v1/messages", `{"model":"claude-test","stream":true}`, nil))
	waitRecords(t, w, 1)
	r := recordings(t, w, dir)[0]
	if !r.Stream || r.ResponseBody != sse {
		t.Fatalf("stream=%v body=%q", r.Stream, r.ResponseBody)
	}
}

func TestUntrackedPathsAndCaptureOffRecordNothing(t *testing.T) {
	ps, w, dir := captureProxy(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(rw, `{"data":[]}`) }), true)
	resp, _ := rawClient.Get(ps.URL + "/v1/models")
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	if n := len(recordings(t, w, dir)); n != 0 {
		t.Fatalf("untracked paths must not be recorded, got %d", n)
	}
	// capture off: a proxy without a Capturer never creates anything
	h := setup(t, anthUpstream(t, anthJSON), nil)
	drain(post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, nil))
	h.tep.waitFor(t, 1)
}

func TestCaptureIsConfigurableOnlyByTheCommandLineFlag(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	base := map[string]string{"TEP_API_KEY": "k", "TEP_SERVER_URL": "http://s"}
	cfg, err := config.Load(nil, env(map[string]string{"TEP_API_KEY": "k", "TEP_SERVER_URL": "http://s", "TEP_CAPTURE": "/tmp/x", "TEP_CAPTURE_DIR": "/tmp/y"}))
	if err != nil || cfg.CaptureDir != "" {
		t.Fatalf("environment variables must not enable capture: %v %q", err, cfg.CaptureDir)
	}
	yaml := filepath.Join(t.TempDir(), "c.yaml")
	_ = os.WriteFile(yaml, []byte("capture_dir: /tmp/z\n"), 0o600)
	if _, err := config.Load([]string{"--config=" + yaml}, env(base)); err == nil {
		t.Fatal("capture must not be settable from YAML")
	}
	cfg, err = config.Load([]string{"--capture=/tmp/rec", "--capture-max-mb=10", "--capture-redact=false"}, env(base))
	if err != nil || cfg.CaptureDir != "/tmp/rec" || cfg.CaptureMaxMB != 10 || cfg.CaptureRedact {
		t.Fatalf("flags: %v %+v", err, cfg)
	}
	cfg, _ = config.Load(nil, env(base))
	if cfg.CaptureDir != "" || cfg.CaptureMaxMB != 500 || !cfg.CaptureRedact {
		t.Fatalf("defaults: capture off, 500 MB cap, redaction on: %+v", cfg)
	}
}
