package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"tep-proxy/internal/config"
)

func sseHandler(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	})
}

// Regression (Anthropic placeholder output_tokens): message_start reports output_tokens=1 as a placeholder. If the stream
// completes but the final message_delta carries no usage, the event must be usage_unavailable with no counts at all; the
// placeholder 1 must never appear as output_tokens.
func TestAnthropicStreamWithoutFinalUsageDoesNotReportPlaceholderOutputTokens(t *testing.T) {
	body := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-test\",\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	h := setup(t, sseHandler(body), nil)
	drain(post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test","stream":true}`, nil))
	e := h.tep.waitFor(t, 1)[0]
	if e["usage_unavailable"] != true || e["tags"].(map[string]any)["usage_unavailable_reason"] != "not_reported" {
		t.Fatalf("expected usage_unavailable (not_reported): %v", e)
	}
	for _, k := range []string{"output_tokens", "tokens_sent", "tokens_original", "stream_interrupted"} {
		if _, has := e[k]; has {
			t.Fatalf("%s must be absent: %v", k, e)
		}
	}
}

// Regression (OpenAI, no usage chunk): the stream completes normally but the provider sent no usage because the client
// did not ask for it. The proxy must not add stream_options, must flag usage_unavailable, and must invent no counts.
func TestOpenAIStreamCompletesWithoutUsageChunkIsUsageUnavailableWithNoInventedCounts(t *testing.T) {
	var gotBody string
	body := "data: {\"id\":\"c\",\"model\":\"gpt-test\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"id\":\"c\",\"model\":\"gpt-test\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}), nil)
	req := `{"model":"gpt-test","stream":true,"messages":[]}`
	drain(post(t, h.proxy.URL+"/v1/chat/completions", req, nil))
	if gotBody != req {
		t.Fatalf("request must be forwarded untouched, got %q", gotBody)
	}
	e := h.tep.waitFor(t, 1)[0]
	if e["usage_unavailable"] != true || e["tags"].(map[string]any)["usage_unavailable_reason"] != "not_reported" {
		t.Fatalf("expected usage_unavailable (not_reported): %v", e)
	}
	for _, k := range []string{"tokens_sent", "tokens_original", "cached_tokens", "output_tokens", "reasoning_tokens", "stream_interrupted"} {
		if _, has := e[k]; has {
			t.Fatalf("%s must be absent, no counts may be invented: %v", k, e)
		}
	}
}

func TestServiceTierIsEmittedAsAReservedTag(t *testing.T) {
	h := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","model":"claude-test","usage":{"input_tokens":10,"output_tokens":5,"service_tier":"priority"}}`)
	}), nil)
	// a client-supplied tag with the same name must not override what the provider reported
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, map[string]string{"X-TEP-Tag-Service-Tier": "standard"})
	warn := resp.Header.Get("X-TEP-Warning")
	drain(resp)
	e := h.tep.waitFor(t, 1)[0]
	if tags := e["tags"].(map[string]any); tags["service_tier"] != "priority" {
		t.Fatalf("service_tier tag wrong: %v", tags)
	}
	if !strings.Contains(warn, "reserved_tag_dropped:service_tier") {
		t.Fatalf("expected a reserved-tag warning, got %q", warn)
	}
}

func TestWarningHeaderCanBeDisabledButTagRulesStillApply(t *testing.T) {
	h := setup(t, anthUpstream(t, anthJSON), func(c *config.Config) { c.WarningHeader = false })
	resp := post(t, h.proxy.URL+"/v1/messages", `{"model":"claude-test"}`, map[string]string{"X-TEP-Tag-Status": "pwned", "X-TEP-Tag-Feature": "x"})
	if w := resp.Header.Get("X-TEP-Warning"); w != "" {
		t.Fatalf("warning header must be off, got %q", w)
	}
	drain(resp)
	tags := h.tep.waitFor(t, 1)[0]["tags"].(map[string]any)
	if tags["status"] != "200" || tags["feature"] != "x" {
		t.Fatalf("tag rules must still apply: %v", tags)
	}
}
