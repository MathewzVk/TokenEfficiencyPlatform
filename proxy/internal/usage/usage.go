// Package usage extracts provider-reported token usage from responses (plain JSON and SSE streams).
// Only counts and the model name are kept; no content is retained.
package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
)

type Provider string

const (
	OpenAI    Provider = "openai"
	Anthropic Provider = "anthropic"
)

// Result holds what the provider reported. Complete is false when the final usage was not seen
// (stream without usage, interrupted stream, unparsable body); callers must then flag usage_unavailable.
type Result struct {
	Model    string
	Complete bool
	// InputKnown / OutputKnown report what was actually observed. A stream interrupted before the final usage may
	// still have reported input counts (Anthropic message_start); unobserved counts are never estimated.
	InputKnown  bool
	OutputKnown bool

	// Total input tokens including cached and cache-creation tokens (provider-normalised).
	Input       int64
	CacheRead   int64
	CacheCreate int64 // Anthropic cache_creation_input_tokens
	Output      int64
	Reasoning   *int64
	// ServiceTier is the processing tier the provider reports for this response (Anthropic usage.service_tier:
	// standard | priority | batch; OpenAI service_tier: default | flex | priority | ...). Empty if not reported.
	ServiceTier string
	// OpenAICacheWrite is OpenAI's prompt_tokens_details.cache_write_tokens, kept separate from CacheCreate.
	OpenAICacheWrite int64
}

const maxLine = 16 << 20

// ---- Anthropic ----

type anthUsage struct {
	Input  *int64 `json:"input_tokens"`
	Read   *int64 `json:"cache_read_input_tokens"`
	Create *int64 `json:"cache_creation_input_tokens"`
	Output *int64 `json:"output_tokens"`
	Tier   string `json:"service_tier"`
}

type anthAcc struct {
	model, tier           string
	in, read, create, out *int64
	seenDelta, nonStream  bool
}

// merge folds in a usage block. Output tokens count only from the final usage (message_delta or a plain response):
// message_start carries a placeholder output_tokens that is not a real observation.
func (a *anthAcc) merge(u *anthUsage, final bool) {
	if u == nil {
		return
	}
	if u.Tier != "" {
		a.tier = u.Tier
	}
	if u.Input != nil {
		a.in = u.Input
	}
	if u.Read != nil {
		a.read = u.Read
	}
	if u.Create != nil {
		a.create = u.Create
	}
	if final && u.Output != nil {
		a.out = u.Output
	}
}

func (a *anthAcc) result() Result {
	r := Result{Model: a.model, ServiceTier: a.tier}
	var read, create int64
	if a.read != nil {
		read = *a.read
	}
	if a.create != nil {
		create = *a.create
	}
	if a.in != nil {
		// Anthropic: total input = input_tokens + cache_read_input_tokens + cache_creation_input_tokens
		r.Input, r.CacheRead, r.CacheCreate, r.InputKnown = *a.in+read+create, read, create, true
	}
	if a.out != nil {
		r.Output, r.OutputKnown = *a.out, true
	}
	r.Complete = r.InputKnown && r.OutputKnown && (a.seenDelta || a.nonStream)
	return r
}

// ---- OpenAI (Chat Completions and Responses API) ----

type oaUsage struct {
	PromptTokens     *int64 `json:"prompt_tokens"`
	CompletionTokens *int64 `json:"completion_tokens"`
	InputTokens      *int64 `json:"input_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
	PromptDetails    *struct {
		Cached     int64 `json:"cached_tokens"`
		CacheWrite int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	InputDetails *struct {
		Cached     int64 `json:"cached_tokens"`
		CacheWrite int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	CompletionDetails *struct {
		Reasoning *int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	OutputDetails *struct {
		Reasoning *int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

type oaMsg struct {
	Type     string   `json:"type"`
	Model    string   `json:"model"`
	Tier     string   `json:"service_tier"`
	Usage    *oaUsage `json:"usage"`
	Response *struct {
		Model string   `json:"model"`
		Tier  string   `json:"service_tier"`
		Usage *oaUsage `json:"usage"`
	} `json:"response"`
}

func (m oaMsg) apply(r *Result) {
	if tier := m.Tier; tier != "" {
		r.ServiceTier = tier
	} else if m.Response != nil && m.Response.Tier != "" {
		r.ServiceTier = m.Response.Tier
	}
	if r.Model == "" {
		r.Model = m.Model
		if r.Model == "" && m.Response != nil {
			r.Model = m.Response.Model
		}
	}
	u := m.Usage
	if u == nil && m.Response != nil {
		u = m.Response.Usage
	}
	if u == nil {
		return
	}
	in, out := u.PromptTokens, u.CompletionTokens
	if in == nil {
		in = u.InputTokens
	}
	if out == nil {
		out = u.OutputTokens
	}
	if in == nil || out == nil {
		return
	}
	r.Input, r.Output, r.Complete, r.InputKnown, r.OutputKnown = *in, *out, true, true, true
	if d := u.PromptDetails; d != nil {
		r.CacheRead, r.OpenAICacheWrite = d.Cached, d.CacheWrite
	} else if d := u.InputDetails; d != nil {
		r.CacheRead, r.OpenAICacheWrite = d.Cached, d.CacheWrite
	}
	if d := u.CompletionDetails; d != nil && d.Reasoning != nil {
		r.Reasoning = d.Reasoning
	} else if d := u.OutputDetails; d != nil && d.Reasoning != nil {
		r.Reasoning = d.Reasoning
	}
}

// ---- entry points ----

// ParseJSON extracts usage from a complete (non-streaming) response body.
func ParseJSON(p Provider, body io.Reader) Result {
	data, err := io.ReadAll(io.LimitReader(body, maxLine))
	if err != nil && len(data) == 0 {
		return Result{}
	}
	if p == Anthropic {
		var m struct {
			Model string     `json:"model"`
			Usage *anthUsage `json:"usage"`
		}
		if json.Unmarshal(data, &m) != nil {
			return Result{}
		}
		acc := anthAcc{model: m.Model, nonStream: true}
		acc.merge(m.Usage, true)
		return acc.result()
	}
	var m oaMsg
	if json.Unmarshal(data, &m) != nil {
		return Result{}
	}
	var r Result
	m.apply(&r)
	return r
}

// ParseSSE reads an SSE stream to its end and extracts usage. Anthropic: input usage from message_start and
// the cumulative final usage from message_delta. OpenAI: only the usage the provider chose to send.
func ParseSSE(p Provider, body io.Reader) Result {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	var (
		acc anthAcc
		oa  Result
	)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if len(data) == 0 || data[0] != '{' {
			continue
		}
		hasUsage := bytes.Contains(data, []byte(`"usage"`))
		if p == Anthropic {
			isStart := bytes.Contains(data, []byte(`"message_start"`))
			if !hasUsage && !isStart {
				continue
			}
			var m struct {
				Type    string     `json:"type"`
				Usage   *anthUsage `json:"usage"`
				Message *struct {
					Model string     `json:"model"`
					Usage *anthUsage `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			switch m.Type {
			case "message_start":
				if m.Message != nil {
					acc.model = m.Message.Model
					acc.merge(m.Message.Usage, false)
				}
			case "message_delta":
				acc.merge(m.Usage, true)
				acc.seenDelta = true
			}
			continue
		}
		if !hasUsage && oa.Model != "" {
			continue
		}
		var m oaMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		m.apply(&oa)
	}
	if p == Anthropic {
		return acc.result()
	}
	return oa
}
