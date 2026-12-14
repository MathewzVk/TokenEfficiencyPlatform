package usage

import (
	"strings"
	"testing"
)

// Regression: an OpenAI stream that completes normally but never sends a usage chunk (include_usage not requested)
// must not produce any counts. Nothing may be invented.
func TestOpenAIStreamCompletesWithoutUsageChunkInventsNoCounts(t *testing.T) {
	s := `data: {"id":"c","model":"gpt-test","choices":[{"index":0,"delta":{"content":"hello"}}]}

data: {"id":"c","model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`
	r := ParseSSE(OpenAI, strings.NewReader(s))
	if r.Complete || r.InputKnown || r.OutputKnown || r.Input != 0 || r.Output != 0 || r.CacheRead != 0 || r.Reasoning != nil {
		t.Fatalf("no usage was reported, so no counts may be invented: %+v", r)
	}
	if r.Model != "gpt-test" {
		t.Fatalf("the model name is still known: %+v", r)
	}
}

// Regression: Anthropic message_start carries a placeholder output_tokens (1). When the final message_delta has no
// usage, that placeholder must not be reported as the output count. (See also TestAnthropicDeltaWithoutUsageIsNotComplete
// and TestAnthropicInterruptedStreamKeepsObservedInputAndLeavesOutputUnobserved.)
func TestAnthropicPlaceholderOutputTokensAreNeverReportedAsFinal(t *testing.T) {
	s := `data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":25,"output_tokens":1}}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

data: {"type":"message_stop"}

`
	r := ParseSSE(Anthropic, strings.NewReader(s))
	if r.OutputKnown || r.Output != 0 || r.Complete {
		t.Fatalf("placeholder output tokens leaked: %+v", r)
	}
	if !r.InputKnown || r.Input != 25 {
		t.Fatalf("input from message_start is a real observation: %+v", r)
	}
}

func TestServiceTierIsCapturedFromBothProviders(t *testing.T) {
	anth := ParseJSON(Anthropic, strings.NewReader(`{"model":"m","usage":{"input_tokens":1,"output_tokens":2,"service_tier":"priority"}}`))
	if anth.ServiceTier != "priority" {
		t.Fatalf("anthropic non-streaming tier: %+v", anth)
	}
	start := `data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":1,"output_tokens":1,"service_tier":"standard"}}}

data: {"type":"message_delta","delta":{},"usage":{"output_tokens":5}}

`
	if r := ParseSSE(Anthropic, strings.NewReader(start)); r.ServiceTier != "standard" || !r.Complete {
		t.Fatalf("anthropic streaming tier: %+v", r)
	}
	chat := `data: {"id":"c","model":"gpt","service_tier":"flex","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4}}

`
	if r := ParseSSE(OpenAI, strings.NewReader(chat)); r.ServiceTier != "flex" {
		t.Fatalf("openai chat tier: %+v", r)
	}
	if r := ParseJSON(OpenAI, strings.NewReader(`{"model":"gpt","service_tier":"default","usage":{"prompt_tokens":1,"completion_tokens":1}}`)); r.ServiceTier != "default" {
		t.Fatalf("openai non-streaming tier: %+v", r)
	}
	resp := `data: {"type":"response.completed","response":{"model":"gpt","service_tier":"priority","usage":{"input_tokens":1,"output_tokens":1}}}

`
	if r := ParseSSE(OpenAI, strings.NewReader(resp)); r.ServiceTier != "priority" {
		t.Fatalf("openai responses tier: %+v", r)
	}
	if r := ParseJSON(OpenAI, strings.NewReader(`{"model":"gpt","usage":{"prompt_tokens":1,"completion_tokens":1}}`)); r.ServiceTier != "" {
		t.Fatalf("absent tier must stay empty: %+v", r)
	}
}
