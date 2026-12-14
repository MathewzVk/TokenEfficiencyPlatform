// Package proxy is an OpenAI/Anthropic-compatible pass-through reverse proxy (observe mode).
// It never modifies requests or responses, never logs content, headers or keys, and emits usage events
// asynchronously from a copy of the response bytes. Failures in event handling cannot affect forwarding.
package proxy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"tep-proxy/internal/capture"
	"tep-proxy/internal/config"
	"tep-proxy/internal/events"
	"tep-proxy/internal/usage"
)

// Sink receives events. *events.Emitter implements it; nil disables emission.
type Sink interface{ Emit(events.Event) bool }

// Capturer receives recordings when capture mode is on (--capture). It never blocks the request path.
type Capturer interface{ Submit(capture.Record) bool }

type Proxy struct {
	capture   Capturer
	cfg       config.Config
	openai    *url.URL
	anthropic *url.URL
	rp        *httputil.ReverseProxy
	sink      Sink
	log       *slog.Logger
	userID    string // config/env/OS fallback, before hash mode
}

type ctxKey struct{}

type reqInfo struct {
	start    time.Time
	parse    usage.Provider
	tracked  bool
	identity identity
	capture  *captureBuf
	ua       string
	path     string
	reqHdrs  map[string]string
}

const captureLimit = 16 << 20

func New(cfg config.Config, sink Sink, log *slog.Logger) (*Proxy, error) {
	oa, err := url.Parse(cfg.OpenAIUpstream)
	if err != nil {
		return nil, err
	}
	an, err := url.Parse(cfg.AnthropicUpstream)
	if err != nil {
		return nil, err
	}
	p := &Proxy{cfg: cfg, openai: oa, anthropic: an, sink: sink, log: log, userID: cfg.ResolveUserID()}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Do not add or strip Accept-Encoding / Content-Encoding: bytes pass through exactly as the provider sent them.
	tr.DisableCompression = true
	tr.MaxIdleConnsPerHost = 100
	p.rp = &httputil.ReverseProxy{
		Rewrite:        p.rewrite,
		ModifyResponse: p.modifyResponse,
		Transport:      tr,
		FlushInterval:  -1, // flush every write: SSE chunks are never buffered
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			p.log.Warn("upstream request failed", "method", r.Method, "path", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":"tep-proxy: upstream unreachable"}`)
		},
	}
	return p, nil
}

// WithCapture enables recording of tracked requests and their (decoded) responses.
func (p *Proxy) WithCapture(c Capturer) *Proxy {
	p.capture = c
	return p
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) { p.rp.ServeHTTP(w, r) }

func (p *Proxy) rewrite(pr *httputil.ProxyRequest) {
	target := p.openai
	if strings.HasPrefix(pr.In.URL.Path, "/v1/messages") || pr.In.Header.Get("Anthropic-Version") != "" || pr.In.Header.Get("X-Api-Key") != "" {
		target = p.anthropic
	}
	pr.SetURL(target)

	info := &reqInfo{start: time.Now(), identity: p.identityFrom(pr.In.Header), ua: cleanUA(pr.In.Header.Get("User-Agent"))}
	if pr.In.Method == http.MethodPost && p.sink != nil {
		switch pr.In.URL.Path {
		case "/v1/messages":
			info.tracked, info.parse = true, usage.Anthropic
		case "/v1/chat/completions", "/v1/responses":
			info.tracked, info.parse = true, usage.OpenAI
		}
	}
	if p.capture != nil && info.tracked {
		info.path = pr.In.URL.Path
		info.reqHdrs = capture.FilterRequestHeaders(pr.In.Header) // allowlist: never Authorization / x-api-key / cookies
	}
	// X-TEP-* headers are for the proxy only and must never reach the provider.
	for k := range pr.Out.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-tep-") {
			delete(pr.Out.Header, k)
		}
	}
	if info.tracked && pr.Out.Body != nil && pr.Out.Body != http.NoBody {
		info.capture = &captureBuf{}
		pr.Out.Body = &teeReadCloser{Reader: io.TeeReader(pr.Out.Body, info.capture), c: pr.Out.Body}
	}
	pr.Out = pr.Out.WithContext(context.WithValue(pr.Out.Context(), ctxKey{}, info))
}

func (p *Proxy) modifyResponse(resp *http.Response) error {
	info, _ := resp.Request.Context().Value(ctxKey{}).(*reqInfo)
	if info != nil && len(info.identity.warnings) > 0 && p.cfg.WarningHeader {
		// Additive only: tells the caller that some X-TEP-Tag-* headers were adjusted or dropped.
		resp.Header.Set("X-TEP-Warning", strings.Join(info.identity.warnings, "; "))
	}
	if info == nil || !info.tracked || resp.StatusCode/100 != 2 || resp.Body == nil || resp.Body == http.NoBody {
		return nil
	}
	t := newTee(resp.Body)
	resp.Body = t
	go p.consume(t, info, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Encoding"), resp.Header.Clone())
	return nil
}

func (p *Proxy) consume(t *tee, info *reqInfo, status int, contentType, encoding string, respHdr http.Header) {
	defer func() {
		if r := recover(); r != nil {
			p.log.Error("event extraction panicked; forwarding unaffected")
		}
	}()
	var (
		res    usage.Result
		reason string
	)
	stream := strings.HasPrefix(strings.ToLower(contentType), "text/event-stream")
	var rd io.Reader = &chanReader{ch: t.ch}
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "", "identity":
	case "gzip":
		zr, err := newGzip(rd)
		if err != nil {
			reason = "gzip_error"
		} else {
			rd = zr
		}
	default:
		reason = "unsupported_encoding"
	}
	var respBuf *limitedBuf
	if p.capture != nil && reason == "" {
		respBuf = &limitedBuf{max: capture.MaxResponseBytes}
		rd = io.TeeReader(rd, respBuf) // the decoded response, for the recording
	}
	if reason == "" {
		if stream {
			res = usage.ParseSSE(info.parse, rd)
		} else {
			res = usage.ParseJSON(info.parse, rd)
		}
		if respBuf != nil {
			_, _ = io.Copy(io.Discard, rd) // the parser may stop early; the recording needs the whole body
		}
	}
	end, clean := t.wait()
	if t.overflowed() {
		// The parser missed bytes, so whatever it saw cannot be trusted.
		res, reason = usage.Result{Model: res.Model}, firstNonEmpty(reason, "parse_overflow")
	}
	// usage_unavailable: the response ended normally but the provider reported no usable usage.
	// stream_interrupted: the connection broke before the final usage; only observed counts are kept.
	// If the final usage was fully observed the event is complete even if the connection ended abruptly afterwards.
	var kind outcome
	switch {
	case res.Complete && reason == "":
		kind = complete
	case !clean:
		kind = interrupted
	case reason != "":
		kind = unavailable
	default:
		kind, reason = unavailable, "not_reported"
	}
	p.emit(info, res, kind, reason, status, stream, end, t.firstByte())
	if p.capture != nil {
		p.record(info, status, stream, end, respHdr, respBuf, reason)
	}
}

// record hands a recording to the capture writer (asynchronously; dropped if its queue is full).
func (p *Proxy) record(info *reqInfo, status int, stream bool, end time.Time, respHdr http.Header, respBuf *limitedBuf, reason string) {
	rec := capture.Record{
		CapturedAt: info.start.UTC(), Provider: string(info.parse), Method: http.MethodPost, Path: info.path,
		RequestHeaders: info.reqHdrs, Status: status, ResponseHeaders: capture.FilterResponseHeaders(respHdr),
		Stream: stream, LatencyMs: end.Sub(info.start).Milliseconds(), User: info.identity.user, Source: info.identity.source,
		Tags: info.identity.tags,
	}
	var req []byte
	if info.capture != nil {
		req = info.capture.bytes()
		rec.RequestTruncated = len(req) >= captureLimit
	}
	var resp []byte
	if respBuf != nil {
		resp, rec.ResponseTruncated = respBuf.buf, respBuf.truncated
	} else {
		rec.ResponseBodyAbsent = "response body could not be decoded: " + reason
	}
	rec.SetBodies(req, resp)
	p.capture.Submit(rec)
}

type outcome int

const (
	complete outcome = iota
	unavailable
	interrupted
)

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (p *Proxy) emit(info *reqInfo, res usage.Result, kind outcome, reason string, status int, stream bool, end, first time.Time) {
	model := res.Model
	if model == "" && info.capture != nil {
		var req struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(info.capture.bytes(), &req) == nil {
			model = req.Model
		}
	}
	if model == "" {
		model = "unknown"
	}
	tags := map[string]string{}
	for k, v := range info.identity.tags {
		tags[k] = v // user tags; reserved keys were already dropped when the headers were parsed
	}
	tags["status"], tags["stream"] = itoa(int64(status)), boolStr(stream)
	if !first.IsZero() {
		tags["ttfb_ms"] = itoa(first.Sub(info.start).Milliseconds())
	}
	if info.ua != "" {
		tags["ua"] = info.ua
	}
	if res.ServiceTier != "" {
		tags["service_tier"] = res.ServiceTier // as reported by the provider; the server flags non-standard tiers
	}
	ev := events.Event{
		EventID:   events.NewID(),
		Model:     model,
		Provider:  string(info.parse),
		LatencyMs: end.Sub(info.start).Milliseconds(),
		Source:    info.identity.source,
		UserID:    info.identity.user,
		ProjectID: info.identity.project,
		Tags:      tags,
		CreatedAt: info.start.UTC(),
	}
	switch kind {
	case unavailable:
		ev.UsageUnavailable = true
		tags["usage_unavailable_reason"] = reason
	case interrupted:
		ev.StreamInterrupted = true
		p.fillObserved(&ev, res, tags, info)
	default:
		p.fillObserved(&ev, res, tags, info)
	}
	if !p.sink.Emit(ev) {
		p.log.Warn("event queue full; event dropped")
	}
}

// fillObserved sets only the counts that were actually reported. Observe mode: tokens_original == tokens_sent.
func (p *Proxy) fillObserved(ev *events.Event, res usage.Result, tags map[string]string, info *reqInfo) {
	if res.InputKnown {
		in, cached := res.Input, res.CacheRead
		ev.TokensOriginal, ev.TokensSent, ev.CachedTokens = &in, &in, &cached
		if info.parse == usage.Anthropic {
			c := res.CacheCreate
			ev.CacheCreation = &c
		}
	}
	if res.OutputKnown {
		out := res.Output
		ev.OutputTokens = &out
		ev.ReasoningTokens = res.Reasoning
	}
	if res.OpenAICacheWrite > 0 {
		tags["openai_cache_write_tokens"] = itoa(res.OpenAICacheWrite)
	}
}

func cleanUA(ua string) string {
	b := make([]rune, 0, len(ua))
	for _, r := range ua {
		if r >= 0x20 && r != 0x7f {
			b = append(b, r)
		}
		if len(b) >= 200 {
			break
		}
	}
	return strings.TrimSpace(string(b))
}
