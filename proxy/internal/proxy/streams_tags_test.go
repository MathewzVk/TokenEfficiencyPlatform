package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"tep-proxy/internal/config"
)

// truncatedSSE sends one chunk and then drops the connection before the declared length, so the proxy's upstream
// read fails mid-stream.
func truncatedSSE(first string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "100000")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
	})
}

const anthStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-test\",\"usage\":{\"input_tokens\":25,\"cache_read_input_tokens\":100,\"cache_creation_input_tokens\":50,\"output_tokens\":1}}}\n\n"

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, resp.Body) // the client sees the broken stream too; errors are expected
	resp.Body.Close()
}

func TestInterruptedAnthropicStreamRecordsObservedInputOnly(t *testing.T) {
	h := setup(t, truncatedSSE(anthStart), nil)
	drain(post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test","stream":true}`, nil))
	e := h.tep.waitFor(t, 1)[0]
	if e["stream_interrupted"] != true {
		t.Fatalf("expected stream_interrupted: %v", e)
	}
	if _, has := e["usage_unavailable"]; has {
		t.Fatalf("interrupted must not be flagged usage_unavailable: %v", e)
	}
	if ival(e, "tokens_sent") != 175 || ival(e, "tokens_original") != 175 || ival(e, "cached_tokens") != 100 || ival(e, "cache_creation_tokens") != 50 {
		t.Fatalf("observed input counts missing: %v", e)
	}
	if _, has := e["output_tokens"]; has {
		t.Fatalf("unobserved output must be absent, never estimated: %v", e)
	}
}

func TestInterruptedOpenAIStreamHasNoCountsAndIsNotUsageUnavailable(t *testing.T) {
	chunk := "data: {\"id\":\"c\",\"model\":\"gpt-test\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n"
	h := setup(t, truncatedSSE(chunk), nil)
	drain(post(t, h.proxy.URL+"/v1/chat/completions", `{"model":"gpt-test","stream":true,"stream_options":{"include_usage":true}}`, nil))
	e := h.tep.waitFor(t, 1)[0]
	if e["stream_interrupted"] != true || e["model"] != "gpt-test" {
		t.Fatalf("got %v", e)
	}
	for _, k := range []string{"usage_unavailable", "tokens_sent", "tokens_original", "output_tokens"} {
		if _, has := e[k]; has {
			t.Fatalf("%s must be absent: %v", k, e)
		}
	}
}

func TestCompleteUsageIsKeptEvenIfConnectionEndsAbruptlyAfterwards(t *testing.T) {
	final := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-test\",\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":15}}\n\n"
	h := setup(t, truncatedSSE(final), nil)
	drain(post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test","stream":true}`, nil))
	e := h.tep.waitFor(t, 1)[0]
	if _, has := e["stream_interrupted"]; has || ival(e, "tokens_sent") != 25 || ival(e, "output_tokens") != 15 {
		t.Fatalf("final usage was observed, event must be complete: %v", e)
	}
}

func TestTagHeadersAreNormalizedReservedKeysProtectedAndWarningsReported(t *testing.T) {
	h := setup(t, anthUpstream(t, anthJSON), nil)
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, map[string]string{
		"X-TEP-Tag-Customer-Id": "cust_42",
		"X-TEP-Tag-Feature":     "email-summary",
		"X-TEP-Tag-Status":      "pwned", // reserved: dropped
		"X-TEP-Tag-Ua":          "pwned", // reserved: dropped
		"X-TEP-Tag-Team-Name":   "a",
		"X-TEP-Tag-Team_Name":   "b", // same key after normalization
		"User-Agent":            "my-agent/1.2 (test)",
	})
	warn := resp.Header.Get("X-TEP-Warning")
	drain(resp)
	for _, want := range []string{"reserved_tag_dropped:status", "reserved_tag_dropped:ua", "duplicate_tag_key:team_name"} {
		if !strings.Contains(warn, want) {
			t.Fatalf("warning %q missing %q", warn, want)
		}
	}
	if strings.Contains(warn, "pwned") {
		t.Fatalf("warning must not echo values: %q", warn)
	}
	tags := h.tep.waitFor(t, 1)[0]["tags"].(map[string]any)
	if tags["customer_id"] != "cust_42" || tags["feature"] != "email-summary" {
		t.Fatalf("normalization wrong: %v", tags)
	}
	if tags["status"] != "200" || tags["ua"] != "my-agent/1.2 (test)" {
		t.Fatalf("reserved keys were overridden: %v", tags)
	}
	// deterministic: the header name that sorts last ("team_name" after "team-name") wins
	if tags["team_name"] != "b" {
		t.Fatalf("duplicate resolution wrong: %v", tags)
	}
}

func TestNoWarningHeaderWhenTagsAreClean(t *testing.T) {
	h := setup(t, anthUpstream(t, anthJSON), nil)
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, map[string]string{"X-TEP-Tag-Feature": "x"})
	w := resp.Header.Get("X-TEP-Warning")
	drain(resp)
	if w != "" {
		t.Fatalf("unexpected warning %q", w)
	}
	h.tep.waitFor(t, 1)
}

func TestUserAgentIsStoredAsTagOnlyTruncatedAndNeverInfersSource(t *testing.T) {
	h := setup(t, anthUpstream(t, anthJSON), func(c *config.Config) { c.Source = "unknown" })
	long := "claude-cli/9.9 " + strings.Repeat("x", 400)
	drain(post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, map[string]string{"User-Agent": long}))
	e := h.tep.waitFor(t, 1)[0]
	ua := e["tags"].(map[string]any)["ua"].(string)
	if len(ua) != 200 || !strings.HasPrefix(ua, "claude-cli/9.9") {
		t.Fatalf("ua tag wrong (len %d)", len(ua))
	}
	if e["source"] != "unknown" {
		t.Fatalf("source must never be inferred from User-Agent: %v", e["source"])
	}
}

func TestCleanUAStripsControlCharacters(t *testing.T) {
	if got := cleanUA("a\x00b\r\nc\x7fd"); got != "abcd" {
		t.Fatalf("got %q", got)
	}
}
