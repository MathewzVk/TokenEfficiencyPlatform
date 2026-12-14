package analyze

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
)

func pct(v float64) string {
	if math.IsNaN(v) {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", v*100)
}

// CalibrationWarnP95 is the p95 request-level error above which the report warns that category shares are unreliable.
const CalibrationWarnP95 = 0.20

// Extras are report inputs that are not part of the metric computation.
type Extras struct {
	Skipped     []string // recordings that could not be parsed
	GroundTruth *GTStats
	Dir         string
}

var alternatives = []string{
	"Raise the cache hit rate (metric d): check that the client keeps the prompt prefix stable and sets cache breakpoints; every miss re-bills the whole prefix.",
	"Trim tool schemas (the tool_schemas row): large MCP/tool definitions are re-sent on every request.",
	"Route trivial steps to a cheaper model (titles, summaries, simple edits).",
	"Re-run on more or longer sessions before deciding: a verdict from a handful of sessions is weak evidence.",
}

var knownLimits = []string{
	"Token counts per category are ESTIMATES (characters x a per-category factor fitted on THESE recordings). Totals per request are the provider-reported usage; the split across items is by estimated weight. See the calibration error above.",
	"The calibration error figures quoted during development (median 1.8%, p95 15%) came from 6 SYNTHETIC sessions with a known truth. Real recordings will differ; only the error measured on your sessions (above) counts.",
	"Calibration needs variety: categories whose size barely changes between requests (for example a fixed tool set) are not separable from the per-request constant, and assistant text (which grows with turn count) is only weakly identifiable. Per-category factors can be off even when total-request error is small.",
	"Images and documents are not sized: they are counted under 'other' with zero estimated weight, so their real token cost is spread across the other items.",
	"Sessions are grouped heuristically (same tools, system prompt and first message). Sub-agents or resumed/compacted conversations may be split or merged oddly.",
	"'Repeated' means identical to the start of the previous request in the same session; a re-ordered or edited history counts as new.",
	"Input cost uses the price CSV you supplied. Cache-write tokens are priced at the write rate when given, otherwise at the input rate. The write retention tier (5m/1h) is unknown in M4a, so any request with cache-creation tokens is APPROXIMATE (approximate_cost).",
	"Requests with incomplete or missing provider usage (interrupted streams, no usage chunk) are excluded from token and cost maths and counted.",
	"Only 2xx responses to tracked endpoints are captured. Error responses and retries are invisible to this analysis.",
	"The OpenAI request layout (which part of the prompt is the cacheable prefix) is assumed to be tools, then messages.",
}

// Render writes the report. A placeholder-price banner (if any) comes first, then the verdict.
func Render(w io.Writer, res Result, ex Extras) {
	p := func(f string, a ...any) { fmt.Fprintf(w, f+"\n", a...) }
	if len(res.Params.PlaceholderReasons) > 0 {
		p("################################################################################")
		p("#  PLACEHOLDER PRICES: results are not meaningful.                              ")
		for _, r := range res.Params.PlaceholderReasons {
			p("#    - %s", r)
		}
		p("################################################################################")
		p("")
	}
	p("=== VERDICT (rule fixed before any real data was analysed) ===")
	p("%s", res.VerdictDetail)
	calWarn := calibrationWarning(res)
	if calWarn != "" {
		p("CALIBRATION WARNING: %s (details below)", calWarn)
	}
	if res.Verdict == "worthwhile" || res.Verdict == "not_justified" {
		p("")
		p("Rule: sessions with at least %d requests only; primary = pooled cost-weighted (a x b); worthwhile only if primary >= %s AND largest-session-removed >= %s.",
			MinSessionRequests, pct(VerdictThreshold), pct(LeaveLargestOutThreshold))
		p("  primary, pooled over %d session(s) .................. %s", res.Usable, pct(res.PrimaryAB))
		p("  leave-largest-out (without session %s) ...... %s", res.LargestSessionID, pct(res.LeaveLargestOutAB))
		p("  median across the %d session(s) (context only) ...... %s", res.Usable, pct(res.MedianAB))
		p("Ceiling: removing 100%% of the above-threshold new tool_result content would save at most %s of input cost (pooled).", pct(res.PrimaryAB))
		p("Extended ceiling, also counting the later re-reads of those blocks in following turns: %s pooled, %s median. The verdict uses only the first figure.", pct(res.Pooled.Extended), pct(res.MedianExtended))
	}
	if res.Verdict == "not_justified" {
		p("")
		p("Alternatives that may matter more on these sessions:")
		for _, a := range alternatives {
			p("  - %s", a)
		}
	}
	if res.Pooled.ApproxRequests > 0 {
		p("NOTE approximate_cost: %d of %d priced request(s) in the verdict contain cache-creation tokens, so their cost is approximate (the cache-write TTL is unknown).", res.Pooled.ApproxRequests, res.Pooled.Priced)
	}

	p("")
	p("=== SESSIONS (which ones drive the result) ===")
	p("  total %d session(s) / %d request(s); %d session(s) with %d request(s) excluded (< %d requests); %d session(s) in the verdict.",
		len(res.Sessions), res.Requests, res.ExcludedSessions, res.ExcludedRequests, MinSessionRequests, res.Usable)
	p("  requests without complete provider usage (excluded from the maths): %d; without a price: %d.", res.UsageMissing, res.Unpriced)
	p("  %-12s %5s %6s %-9s %12s %8s %8s %8s %8s %8s %8s", "session", "reqs", "priced", "in verdict", "input cost", "cost %", "a", "b", "a*b", "c", "d")
	for _, m := range res.Sessions {
		state := "yes"
		switch {
		case m.Excluded:
			state = "excluded"
		case m.Priced == 0 || m.InputCost == 0:
			state = "no prices"
		}
		share := 0.0
		if res.PooledAll.InputCost > 0 {
			share = m.InputCost / res.PooledAll.InputCost
		}
		p("  %-12s %5d %6d %-9s %12.6f %8s %8s %8s %8s %8s %8s", m.ID, m.Requests, m.Priced, state, m.InputCost, pct(share), pct(m.A), pct(m.B), pct(m.AB), pct(m.C), pct(m.D))
	}

	p("")
	p("=== METRICS over the sessions in the verdict (input cost only) ===")
	p("  a. share of total input cost from NEW tool_result content ........ pooled %s   median %s", pct(res.Pooled.A), pct(res.MedianA))
	p("  b. of (a), share in blocks above the thresholds (>=%d lines and >=%d bytes) ... pooled %s   median %s", res.Params.MinLines, res.Params.MinBytes, pct(res.Pooled.B), pct(res.MedianB))
	p("     a x b ......................................................... pooled %s   median %s", pct(res.Pooled.AB), pct(res.MedianAB))
	p("  c. share of input cost from repeated history (cache-read price) .. pooled %s   median %s", pct(res.Pooled.C), pct(res.MedianC))
	p("  d. cache hit rate (cache-read tokens / input tokens) ............. pooled %s   median %s", pct(res.Pooled.D), pct(res.MedianD))

	p("")
	p("=== WHERE INPUT TOKENS AND COST GO (all priced requests; tokens = provider total attributed by estimated weight) ===")
	var totT, totC float64
	for _, c := range res.Matrix {
		totT += c.New.Tokens + c.Repeated.Tokens
		totC += c.New.Cost + c.Repeated.Cost
	}
	p("  %-18s %10s %10s | %10s %10s", "category", "new tok", "repeat tok", "new cost", "repeat cost")
	for _, k := range sortedMatrixKeys(res.Matrix) {
		c := res.Matrix[k]
		p("  %-18s %10s %10s | %10s %10s", k, share(c.New.Tokens, totT), share(c.Repeated.Tokens, totT), share(c.New.Cost, totC), share(c.Repeated.Cost, totC))
	}

	p("")
	p("=== TOKEN ESTIMATE CALIBRATION (measured on THESE recordings, against provider-reported input tokens) ===")
	cal := res.Calibration
	if cal.N == 0 {
		p("  no requests with complete usage: estimates are uncalibrated (chars/4).")
	} else {
		fit := "uncalibrated default (chars/4): fewer than 8 requests with usage"
		if res.Params.Coeffs.Calibrated {
			fit = fmt.Sprintf("fitted on %d requests", res.Params.Coeffs.Samples)
		}
		p("  coefficients: %s; per-request constant %.1f tokens", fit, res.Params.Coeffs.Intercept)
		for _, k := range Categories {
			p("    %-18s %.3f tokens/char", k, res.Params.Coeffs.Tok[k])
		}
		p("  error (%s, n=%d): median %s, p95 %s, aggregate bias %+.1f%%", cal.Method, cal.N, pct(cal.MedianRelErr), pct(cal.P95RelErr), cal.Bias*100)
		p("  baseline chars/4 rule: median %s, p95 %s", pct(cal.BaselineMedian), pct(cal.BaselineP95))
	}
	if calWarn != "" {
		p("  WARNING: %s", calWarn)
	}
	if ex.GroundTruth != nil {
		gt := ex.GroundTruth
		p("")
		p("=== GROUND TRUTH via Anthropic count_tokens (opt-in) ===")
		p("  requests counted: %d, failed/unsupported: %d", gt.N, gt.Failed)
		if gt.N > 0 {
			p("  exact count vs provider-reported usage: median %s, p95 %s", pct(gt.VsUsageMedian), pct(gt.VsUsageP95))
			p("  exact count vs this estimator:          median %s, p95 %s", pct(gt.VsEstimateMedian), pct(gt.VsEstimateP95))
		}
		p("  (the endpoint itself says counts are estimates and may differ slightly from billing)")
	}

	p("")
	p("=== KNOWN LIMITS ===")
	for _, l := range knownLimits {
		p("  - %s", l)
	}
	if len(ex.Skipped) > 0 {
		p("")
		p("=== %d RECORDING(S) COULD NOT BE PARSED ===", len(ex.Skipped))
		for _, s := range ex.Skipped {
			p("  - %s", s)
		}
	}
}

// calibrationWarning explains when the per-category shares should not be trusted; empty if the calibration is acceptable.
func calibrationWarning(res Result) string {
	cal := res.Calibration
	switch {
	case cal.N == 0:
		return "no request had complete provider usage, so token estimates are uncalibrated (chars/4)"
	case !res.Params.Coeffs.Calibrated:
		return "fewer than 8 requests with usage: the estimator is the uncalibrated chars/4 rule"
	case cal.P95RelErr > CalibrationWarnP95:
		return fmt.Sprintf("p95 per-request error is %s, above %s: per-category token and cost shares (and so the verdict figures) are unreliable on these sessions", pct(cal.P95RelErr), pct(CalibrationWarnP95))
	case strings.HasPrefix(cal.Method, "in-sample"):
		return "fewer than 3 sessions with usage, so the error above is in-sample and optimistic"
	}
	return ""
}

func share(v, tot float64) string {
	if tot == 0 {
		return "n/a"
	}
	return pct(v / tot)
}

// nz maps NaN (not representable in JSON) to 0.
func nz(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return v
}

// JSON is a machine-readable form of the result.
func JSON(w io.Writer, res Result, ex Extras) error {
	type out struct {
		Verdict, Detail                  string
		PlaceholderPrices                []string
		Thresholds                       map[string]float64
		Primary, LeaveLargestOut         float64
		LargestSession                   string
		Medians                          map[string]float64
		Pooled                           SessionMetrics
		Sessions                         []SessionMetrics
		ExcludedSessions, ExcludedReqs   int
		Matrix                           map[string]any
		Calibration                      ErrorStats
		CalibrationWarning               string
		Requests, UsageMissing, Unpriced int
		Skipped                          []string
	}
	m := map[string]any{}
	for k, c := range res.Matrix {
		m[strings.ToLower(string(k))] = c
	}
	cal := res.Calibration
	cal.MedianRelErr, cal.P95RelErr, cal.BaselineMedian, cal.BaselineP95 = nz(cal.MedianRelErr), nz(cal.P95RelErr), nz(cal.BaselineMedian), nz(cal.BaselineP95)
	o := out{res.Verdict, res.VerdictDetail, res.Params.PlaceholderReasons,
		map[string]float64{"primary": VerdictThreshold, "leave_largest_out": LeaveLargestOutThreshold, "min_session_requests": MinSessionRequests, "min_sessions": MinEligibleSessions},
		nz(res.PrimaryAB), nz(res.LeaveLargestOutAB), res.LargestSessionID,
		map[string]float64{"a": nz(res.MedianA), "b": nz(res.MedianB), "ab": nz(res.MedianAB), "c": nz(res.MedianC), "d": nz(res.MedianD), "extended": nz(res.MedianExtended)},
		res.Pooled, res.Sessions, res.ExcludedSessions, res.ExcludedRequests, m, cal, calibrationWarning(res),
		res.Requests, res.UsageMissing, res.Unpriced, ex.Skipped}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(o)
}
