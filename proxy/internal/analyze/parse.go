// Package analyze reads recordings (internal/capture) and reports where input tokens and input cost go, offline.
// It never touches the network and must not import an HTTP client (enforced by a test). Token counts are estimates:
// they are calibrated against the provider-reported usage recorded with the same requests, and the error is reported.
package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

type Category string

const (
	CatSystem      Category = "system_prompt"
	CatTools       Category = "tool_schemas"
	CatUser        Category = "user_text"
	CatAssistant   Category = "assistant_history"
	CatToolResults Category = "tool_results"
	CatOther       Category = "other"
)

var Categories = []Category{CatSystem, CatTools, CatUser, CatAssistant, CatToolResults, CatOther}

// Item is one piece of a request in prompt order (tools, system, then messages), with the category it is counted in.
type Item struct {
	Cat       Category
	Chars     int    // characters of text-bearing content (0 for images/documents, which are not sized)
	Hash      string // SHA-256 of the item's raw JSON: identical items hash identically across requests
	ToolName  string // tool_results: the tool that produced it, when it can be resolved
	ToolUseID string
	Lines     int // tool_results: line count of the text
	Bytes     int // tool_results: byte size of the text
	IsError   bool
	Unsized   bool // image/document: present but not sized
}

type Request struct {
	Provider string // anthropic | openai
	API      string // messages | chat | responses
	Model    string
	Items    []Item
}

func hashRaw(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// textOf returns the text of a JSON value that is either a string or an array of {"text": ...} parts.
func textOf(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var out []string
		for _, p := range parts {
			if p.Text != "" {
				out = append(out, p.Text)
			}
		}
		return strings.Join(out, "\n")
	}
	return ""
}

// ParseRequest categorizes a recorded request body. api is derived from the request path.
func ParseRequest(path string, body []byte) (*Request, error) {
	switch {
	case strings.HasSuffix(path, "/v1/messages"):
		return parseAnthropic(body)
	case strings.HasSuffix(path, "/chat/completions"):
		return parseChat(body)
	case strings.HasSuffix(path, "/responses"):
		return parseResponses(body)
	}
	return nil, fmt.Errorf("unsupported path %q", path)
}

func schemaItems(tools []json.RawMessage) []Item {
	out := make([]Item, 0, len(tools))
	for _, t := range tools {
		out = append(out, Item{Cat: CatTools, Chars: len(t), Hash: hashRaw(t)})
	}
	return out
}

func parseAnthropic(body []byte) (*Request, error) {
	var req struct {
		Model    string            `json:"model"`
		System   json.RawMessage   `json:"system"`
		Tools    []json.RawMessage `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("invalid request JSON: %w", err)
	}
	r := &Request{Provider: "anthropic", API: "messages", Model: req.Model}
	r.Items = append(r.Items, schemaItems(req.Tools)...)

	if len(req.System) > 0 && string(req.System) != "null" {
		var blocks []json.RawMessage
		if json.Unmarshal(req.System, &blocks) == nil {
			for _, b := range blocks {
				r.Items = append(r.Items, Item{Cat: CatSystem, Chars: len(textOf(append(append([]byte("["), b...), ']'))), Hash: hashRaw(b)})
			}
		} else {
			r.Items = append(r.Items, Item{Cat: CatSystem, Chars: len(textOf(req.System)), Hash: hashRaw(req.System)})
		}
	}

	toolNames := map[string]string{}
	for _, m := range req.Messages {
		role := Category(CatUser)
		if m.Role == "assistant" {
			role = CatAssistant
		}
		var blocks []json.RawMessage
		if json.Unmarshal(m.Content, &blocks) != nil {
			r.Items = append(r.Items, Item{Cat: role, Chars: len(textOf(m.Content)), Hash: hashRaw([]byte(m.Role), m.Content)})
			continue
		}
		for _, b := range blocks {
			var blk struct {
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				Name      string          `json:"name"`
				ID        string          `json:"id"`
				Input     json.RawMessage `json:"input"`
				ToolUseID string          `json:"tool_use_id"`
				Content   json.RawMessage `json:"content"`
				IsError   bool            `json:"is_error"`
				Thinking  string          `json:"thinking"`
			}
			if json.Unmarshal(b, &blk) != nil {
				r.Items = append(r.Items, Item{Cat: CatOther, Hash: hashRaw(b), Unsized: true})
				continue
			}
			h := hashRaw([]byte(m.Role), b)
			switch blk.Type {
			case "text":
				r.Items = append(r.Items, Item{Cat: role, Chars: len(blk.Text), Hash: h})
			case "tool_use":
				toolNames[blk.ID] = blk.Name
				r.Items = append(r.Items, Item{Cat: CatAssistant, Chars: len(blk.Name) + len(blk.Input), Hash: h})
			case "tool_result":
				text := textOf(blk.Content)
				r.Items = append(r.Items, Item{Cat: CatToolResults, Chars: len(text), Hash: h, ToolName: toolNames[blk.ToolUseID],
					ToolUseID: blk.ToolUseID, Lines: countLines(text), Bytes: len(text), IsError: blk.IsError})
			case "thinking":
				r.Items = append(r.Items, Item{Cat: CatOther, Chars: len(blk.Thinking), Hash: h})
			default: // image, document, redacted_thinking, server tool blocks, ...
				r.Items = append(r.Items, Item{Cat: CatOther, Hash: h, Unsized: true})
			}
		}
	}
	return r, nil
}

func parseChat(body []byte) (*Request, error) {
	var req struct {
		Model    string            `json:"model"`
		Tools    []json.RawMessage `json:"tools"`
		Messages []struct {
			Role       string            `json:"role"`
			Content    json.RawMessage   `json:"content"`
			ToolCalls  []json.RawMessage `json:"tool_calls"`
			ToolCallID string            `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("invalid request JSON: %w", err)
	}
	r := &Request{Provider: "openai", API: "chat", Model: req.Model}
	r.Items = append(r.Items, schemaItems(req.Tools)...)
	toolNames := map[string]string{}
	for _, m := range req.Messages {
		h := hashRaw([]byte(m.Role), m.Content, []byte(m.ToolCallID))
		switch m.Role {
		case "system", "developer":
			r.Items = append(r.Items, Item{Cat: CatSystem, Chars: len(textOf(m.Content)), Hash: h})
		case "tool":
			text := textOf(m.Content)
			r.Items = append(r.Items, Item{Cat: CatToolResults, Chars: len(text), Hash: h, ToolName: toolNames[m.ToolCallID],
				ToolUseID: m.ToolCallID, Lines: countLines(text), Bytes: len(text)})
		case "assistant":
			chars := len(textOf(m.Content))
			for _, tc := range m.ToolCalls {
				var c struct {
					ID       string `json:"id"`
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				}
				if json.Unmarshal(tc, &c) == nil {
					toolNames[c.ID] = c.Function.Name
				}
				chars += len(tc)
			}
			tcs, _ := json.Marshal(m.ToolCalls)
			r.Items = append(r.Items, Item{Cat: CatAssistant, Chars: chars, Hash: hashRaw([]byte(m.Role), m.Content, tcs)})
		default:
			r.Items = append(r.Items, Item{Cat: CatUser, Chars: len(textOf(m.Content)), Hash: h})
		}
	}
	return r, nil
}

func parseResponses(body []byte) (*Request, error) {
	var req struct {
		Model        string            `json:"model"`
		Instructions string            `json:"instructions"`
		Tools        []json.RawMessage `json:"tools"`
		Input        json.RawMessage   `json:"input"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("invalid request JSON: %w", err)
	}
	r := &Request{Provider: "openai", API: "responses", Model: req.Model}
	r.Items = append(r.Items, schemaItems(req.Tools)...)
	if req.Instructions != "" {
		r.Items = append(r.Items, Item{Cat: CatSystem, Chars: len(req.Instructions), Hash: hashRaw([]byte(req.Instructions))})
	}
	var asString string
	if json.Unmarshal(req.Input, &asString) == nil && len(req.Input) > 0 {
		r.Items = append(r.Items, Item{Cat: CatUser, Chars: len(asString), Hash: hashRaw(req.Input)})
		return r, nil
	}
	var items []json.RawMessage
	_ = json.Unmarshal(req.Input, &items)
	toolNames := map[string]string{}
	for _, raw := range items {
		var it struct {
			Type      string          `json:"type"`
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			CallID    string          `json:"call_id"`
			Output    json.RawMessage `json:"output"`
		}
		if json.Unmarshal(raw, &it) != nil {
			r.Items = append(r.Items, Item{Cat: CatOther, Hash: hashRaw(raw), Unsized: true})
			continue
		}
		h := hashRaw(raw)
		switch {
		case it.Type == "function_call":
			toolNames[it.CallID] = it.Name
			r.Items = append(r.Items, Item{Cat: CatAssistant, Chars: len(it.Name) + len(it.Arguments), Hash: h})
		case it.Type == "function_call_output":
			text := textOf(it.Output)
			r.Items = append(r.Items, Item{Cat: CatToolResults, Chars: len(text), Hash: h, ToolName: toolNames[it.CallID],
				ToolUseID: it.CallID, Lines: countLines(text), Bytes: len(text)})
		case it.Type == "reasoning":
			r.Items = append(r.Items, Item{Cat: CatOther, Hash: h, Unsized: true})
		case it.Role == "system" || it.Role == "developer":
			r.Items = append(r.Items, Item{Cat: CatSystem, Chars: len(textOf(it.Content)), Hash: h})
		case it.Role == "assistant":
			r.Items = append(r.Items, Item{Cat: CatAssistant, Chars: len(textOf(it.Content)), Hash: h})
		default:
			r.Items = append(r.Items, Item{Cat: CatUser, Chars: len(textOf(it.Content)), Hash: h})
		}
	}
	return r, nil
}
