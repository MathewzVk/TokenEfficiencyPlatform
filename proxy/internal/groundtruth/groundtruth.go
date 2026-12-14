// Package groundtruth is the ONLY place that talks to a provider from the analysis tooling: it calls Anthropic's token
// counting endpoint (POST /v1/messages/count_tokens, free, subject to per-tier requests-per-minute limits, documented at
// https://platform.claude.com/docs/en/build-with-claude/token-counting). It is reachable only when the user passes
// --ground-truth=count-tokens and confirms what will be sent. The API key comes from the environment, never a flag.
package groundtruth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	DefaultEndpoint = "https://api.anthropic.com/v1/messages/count_tokens"
	APIVersion      = "2023-06-01"
	// minInterval keeps well under the lowest documented limit (5,000 requests per minute on the Start tier).
	minInterval = 100 * time.Millisecond
)

type Client struct {
	Endpoint string
	apiKey   string
	HTTP     *http.Client
	last     time.Time
}

func New(apiKey string) *Client {
	return &Client{Endpoint: DefaultEndpoint, apiKey: apiKey, HTTP: &http.Client{Timeout: 60 * time.Second}}
}

// CountTokens returns the exact input token count for a count_tokens request body.
func (c *Client) CountTokens(ctx context.Context, body []byte) (int, error) {
	if wait := minInterval - time.Since(c.last); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	c.last = time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-api-key", c.apiKey)
	req.Header.Set("anthropic-version", APIVersion)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, errors.New("request failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("count_tokens returned status %d", resp.StatusCode)
	}
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return 0, err
	}
	return out.InputTokens, nil
}
