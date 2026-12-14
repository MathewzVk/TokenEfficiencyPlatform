// Package synth generates SYNTHETIC recorded sessions (clearly labelled) for demos and tests of the analyze command.
// The "provider-reported" usage is computed from known per-category token ratios plus noise, so calibration can be
// checked against a known truth. This is fake data: it says nothing about real sessions.
package synth

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"time"

	"tep-proxy/internal/capture"
)

// TrueRatio are the hidden tokens-per-character ratios used to fabricate usage. They deliberately differ from 0.25.
var TrueRatio = map[string]float64{"system": 0.24, "tools": 0.31, "user": 0.25, "assistant": 0.27, "tool_result": 0.33}

const framing = 12 // fabricated constant tokens per request

// Options control generation.
type Options struct {
	Seed     int64
	Base     time.Time
	Sessions []int // number of requests in each synthetic session
}

func DefaultOptions() Options {
	return Options{Seed: 42, Base: time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC), Sessions: []int{1, 3, 8, 14, 20, 25}}
}

var words = strings.Fields("the quick build failed because module resolution error warning deprecated function returned value " +
	"expected actual assertion passed running tests compile linking binary cache restore install package version lock file")

func prose(rng *rand.Rand, chars int) string {
	var b strings.Builder
	for b.Len() < chars {
		b.WriteString(words[rng.Intn(len(words))])
		b.WriteByte(' ')
	}
	return b.String()[:chars]
}

func logOutput(rng *rand.Rand, lines int, withError bool) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		switch {
		case withError && i == lines/2:
			fmt.Fprintf(&b, "ERROR: test %d failed: expected 3 got 4\n", i)
		case i%97 == 0:
			fmt.Fprintf(&b, "WARNING: deprecated call at step %d\n", i)
		default:
			fmt.Fprintf(&b, "[%05d] %s %s ok\n", i, words[rng.Intn(len(words))], words[rng.Intn(len(words))])
		}
	}
	return b.String()
}

type block = map[string]any

func mustRaw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Generate writes the sessions under dir and returns how many recordings were written.
func Generate(dir string, o Options) (int, error) {
	rng := rand.New(rand.NewSource(o.Seed))
	var allTools []json.RawMessage
	for i := 0; i < 24; i++ {
		allTools = append(allTools, mustRaw(block{"name": fmt.Sprintf("tool_%d", i), "description": prose(rng, 300+rng.Intn(400)),
			"input_schema": block{"type": "object", "properties": block{"arg": block{"type": "string", "description": prose(rng, 200+rng.Intn(300))}}}}))
	}
	sizes := []int{20, 60, 150, 400, 1200, 3000}
	count := 0
	for si, n := range o.Sessions {
		// Each session exposes a different number of tools (as different clients/configs do). With a constant tool set the
		// tool-schema tokens could not be told apart from the per-request constant, which is a real limit of the method.
		// Tool count and system-prompt size are varied independently (not monotonically) across sessions, otherwise they are
		// collinear and cannot be separated by the fit.
		toolCounts := []int{12, 5, 18, 8, 22, 14}
		sysChars := []int{4500, 9000, 3000, 7000, 5000, 11000}
		tools := allTools[:toolCounts[si%len(toolCounts)]]
		system := fmt.Sprintf("SYNTHETIC session %d. %s", si, prose(rng, sysChars[si%len(sysChars)]))
		task := mustRaw(block{"role": "user", "content": []block{{"type": "text", "text": fmt.Sprintf("Task %d: %s", si, prose(rng, 300))}}})
		type turn struct{ assistant, result json.RawMessage }
		var turns []turn
		for k := 1; k < n; k++ {
			id := fmt.Sprintf("toolu_%d_%d", si, k)
			a := mustRaw(block{"role": "assistant", "content": []block{
				{"type": "text", "text": prose(rng, 200+rng.Intn(400))},
				{"type": "tool_use", "id": id, "name": "Bash", "input": block{"command": "make test " + prose(rng, 30)}}}})
			out := logOutput(rng, sizes[rng.Intn(len(sizes))], rng.Intn(3) == 0)
			u := mustRaw(block{"role": "user", "content": []block{{"type": "tool_result", "tool_use_id": id, "content": out}}})
			turns = append(turns, turn{a, u})
		}
		cacheOff := si == 3
		prevTotal := 0.0
		for k := 1; k <= n; k++ {
			msgs := []json.RawMessage{task}
			for _, t := range turns[:k-1] {
				msgs = append(msgs, t.assistant, t.result)
			}
			body, _ := json.Marshal(block{"model": "claude-synth", "max_tokens": 1024, "system": system, "tools": tools, "messages": msgs})

			// fabricate provider usage from the hidden ratios
			chars := map[string]float64{"system": float64(len(system))}
			for _, t := range tools {
				chars["tools"] += float64(len(t))
			}
			var parsed struct {
				Messages []struct {
					Role    string `json:"role"`
					Content []struct {
						Type, Text, Name string
						Input            json.RawMessage
						Content          string
					} `json:"content"`
				} `json:"messages"`
			}
			_ = json.Unmarshal(body, &parsed)
			for _, m := range parsed.Messages {
				for _, c := range m.Content {
					switch c.Type {
					case "text":
						if m.Role == "assistant" {
							chars["assistant"] += float64(len(c.Text))
						} else {
							chars["user"] += float64(len(c.Text))
						}
					case "tool_use":
						chars["assistant"] += float64(len(c.Name) + len(c.Input))
					case "tool_result":
						chars["tool_result"] += float64(len(c.Content))
					}
				}
			}
			tf := float64(framing)
			for k2, v := range chars {
				tf += TrueRatio[k2] * v
			}
			tf *= 1 + (rng.Float64()-0.5)*0.06 // +-3% noise
			total := int(math.Round(tf))

			read, create, input := 0, total-3, 3
			if cacheOff {
				read, create, input = 0, 0, total
			} else if k > 1 {
				read = int(math.Min(prevTotal, float64(total-3)))
				create = total - 3 - read
			}
			prevTotal = float64(total)
			resp, _ := json.Marshal(block{"id": "msg_synth", "type": "message", "model": "claude-synth", "content": []block{},
				"usage": block{"input_tokens": input, "cache_read_input_tokens": read, "cache_creation_input_tokens": create, "output_tokens": 150}})
			rec := capture.Record{
				CapturedAt: o.Base.Add(time.Duration(si)*time.Hour + time.Duration(k)*30*time.Second),
				Provider:   "anthropic", Method: "POST", Path: "/v1/messages",
				RequestHeaders: map[string]string{"content-type": "application/json", "anthropic-version": "2023-06-01"},
				Status:         200, ResponseHeaders: map[string]string{"content-type": "application/json"},
				LatencyMs: 1200, Source: "synthetic", Tags: map[string]string{"synthetic": "true"},
			}
			rec.SetBodies(body, resp)
			if _, err := capture.WriteRecord(dir, rec); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, nil
}
