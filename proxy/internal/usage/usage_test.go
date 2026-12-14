package usage

import (
	"strings"
	"testing"
)

func i64(r *int64) int64 {
	if r == nil {
		return -1
	}
	return *r
}

const anthStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"usage":{"input_tokens":25,"cache_read_input_tokens":100,"cache_creation_input_tokens":50,"output_tokens":1}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":15}}

event: message_stop
data: {"type":"message_stop"}

`

func TestAnthropicStreamTotalsInputFromMessageStartAndOutputFromDelta(t *testing.T) {
	r := ParseSSE(Anthropic, strings.NewReader(anthStream))
	if !r.Complete || r.Model != "claude-test" {
		t.Fatalf("incomplete or wrong model: %+v", r)
	}
	// total input = input + cache_read + cache_creation
	if r.Input != 175 || r.CacheRead != 100 || r.CacheCreate != 50 || r.Output != 15 {
		t.Fatalf("unexpected counts: %+v", r)
	}
}

func TestAnthropicDeltaCumulativeInputOverridesStart(t *testing.T) {
	s := `data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":2679,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":3}}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10682,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":510}}

`
	r := ParseSSE(Anthropic, strings.NewReader(s))
	if !r.Complete || r.Input != 10682 || r.Output != 510 {
		t.Fatalf("got %+v", r)
	}
}

func TestAnthropicMissingCacheFieldsCountAsZero(t *testing.T) {
	s := `data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":25,"output_tokens":1}}}

data: {"type":"message_delta","delta":{},"usage":{"output_tokens":15}}

`
	r := ParseSSE(Anthropic, strings.NewReader(s))
	if !r.Complete || r.Input != 25 || r.CacheRead != 0 || r.CacheCreate != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestAnthropicInterruptedStreamKeepsObservedInputAndLeavesOutputUnobserved(t *testing.T) {
	cut := anthStream[:strings.Index(anthStream, "event: message_delta")]
	r := ParseSSE(Anthropic, strings.NewReader(cut))
	if r.Complete {
		t.Fatalf("interrupted stream must not be complete: %+v", r)
	}
	// message_start's output_tokens (1) is a placeholder, not an observation: it must not be reported.
	if !r.InputKnown || r.Input != 175 || r.CacheRead != 100 || r.CacheCreate != 50 || r.OutputKnown || r.Output != 0 {
		t.Fatalf("partial observation wrong: %+v", r)
	}
}

func TestAnthropicDeltaWithoutUsageIsNotComplete(t *testing.T) {
	s := `data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":25,"output_tokens":1}}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

`
	r := ParseSSE(Anthropic, strings.NewReader(s))
	if r.Complete || r.OutputKnown {
		t.Fatalf("the placeholder output_tokens from message_start must not count as final usage: %+v", r)
	}
}

func TestAnthropicNonStreaming(t *testing.T) {
	body := `{"id":"m","type":"message","model":"claude-test","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":10,"cache_read_input_tokens":5,"cache_creation_input_tokens":2,"output_tokens":7}}`
	r := ParseJSON(Anthropic, strings.NewReader(body))
	if !r.Complete || r.Input != 17 || r.CacheRead != 5 || r.CacheCreate != 2 || r.Output != 7 || r.Model != "claude-test" {
		t.Fatalf("got %+v", r)
	}
}

func TestOpenAIChatStreamWithUsageChunk(t *testing.T) {
	s := `data: {"id":"c","model":"gpt-test","choices":[{"index":0,"delta":{"content":"hi"}}],"usage":null}

data: {"id":"c","model":"gpt-test","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":40,"total_tokens":140,"prompt_tokens_details":{"cached_tokens":64,"cache_write_tokens":8},"completion_tokens_details":{"reasoning_tokens":12}}}

data: [DONE]

`
	r := ParseSSE(OpenAI, strings.NewReader(s))
	if !r.Complete || r.Model != "gpt-test" || r.Input != 100 || r.Output != 40 || r.CacheRead != 64 || r.OpenAICacheWrite != 8 || i64(r.Reasoning) != 12 {
		t.Fatalf("got %+v", r)
	}
	if r.CacheCreate != 0 {
		t.Fatalf("OpenAI cache_write_tokens must not be mapped to cache_creation: %+v", r)
	}
}

func TestOpenAIChatStreamWithoutUsageIsIncompleteButKeepsModel(t *testing.T) {
	s := `data: {"id":"c","model":"gpt-test","choices":[{"index":0,"delta":{"content":"hi"}}]}

data: [DONE]

`
	r := ParseSSE(OpenAI, strings.NewReader(s))
	if r.Complete || r.Model != "gpt-test" {
		t.Fatalf("got %+v", r)
	}
}

func TestOpenAIResponsesStreamCompletedEvent(t *testing.T) {
	s := `event: response.created
data: {"type":"response.created","response":{"id":"r","model":"gpt-resp","usage":null}}

event: response.completed
data: {"type":"response.completed","response":{"id":"r","model":"gpt-resp","usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":20,"cache_write_tokens":0},"output_tokens":30,"output_tokens_details":{"reasoning_tokens":10},"total_tokens":80}}}

`
	r := ParseSSE(OpenAI, strings.NewReader(s))
	if !r.Complete || r.Model != "gpt-resp" || r.Input != 50 || r.CacheRead != 20 || r.Output != 30 || i64(r.Reasoning) != 10 {
		t.Fatalf("got %+v", r)
	}
}

func TestOpenAINonStreamingChatAndResponses(t *testing.T) {
	chat := `{"id":"c","model":"gpt-test","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":4}}}`
	r := ParseJSON(OpenAI, strings.NewReader(chat))
	if !r.Complete || r.Input != 11 || r.Output != 5 || r.CacheRead != 4 || r.Reasoning != nil {
		t.Fatalf("chat: %+v", r)
	}
	resp := `{"id":"r","model":"gpt-resp","usage":{"input_tokens":9,"output_tokens":3,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}`
	r = ParseJSON(OpenAI, strings.NewReader(resp))
	if !r.Complete || r.Input != 9 || r.Output != 3 || i64(r.Reasoning) != 0 {
		t.Fatalf("responses: %+v", r)
	}
}

func TestGarbageAndMissingUsageAreIncomplete(t *testing.T) {
	for _, p := range []Provider{OpenAI, Anthropic} {
		if r := ParseJSON(p, strings.NewReader("not json")); r.Complete {
			t.Fatalf("%s garbage complete", p)
		}
		if r := ParseJSON(p, strings.NewReader(`{"model":"m"}`)); r.Complete {
			t.Fatalf("%s no usage complete", p)
		}
	}
}
