package analyze

import (
	"fmt"
	"math"
	"sort"
)

// The verdict rule. It was revised ONCE, before any real recording was analysed (the first version used a median over
// all sessions, which tiny sessions would have dominated). Do not change it after looking at real results.
//
//   - Sessions with fewer than MinSessionRequests requests are excluded (too short for cache dynamics).
//   - Primary metric: pooled, cost-weighted (a x b) over the remaining sessions, i.e. total input cost of NEW tool_result
//     content above the compression thresholds divided by total input cost.
//   - Guard: the same figure with the single largest session (by input cost) removed.
//   - "Saver worthwhile" only if primary >= VerdictThreshold AND leave-largest-out >= LeaveLargestOutThreshold.
//   - Fewer than MinEligibleSessions usable sessions after exclusion: "insufficient data", no verdict.
const (
	VerdictThreshold         = 0.10
	LeaveLargestOutThreshold = 0.05
	MinSessionRequests       = 5
	MinEligibleSessions      = 3
)

// Params configure one analysis run.
type Params struct {
	// PlaceholderReasons is non-empty when the price file looks like a template or placeholder (loud banner in the report).
	PlaceholderReasons []string
	MinLines           int // a tool_result block is "above threshold" if it has at least this many lines ...
	MinBytes           int // ... and at least this many bytes (the saver's default thresholds)
	Coeffs             Coeffs
	Prices             Prices
}

func DefaultParams() Params { return Params{MinLines: 200, MinBytes: 8192, Coeffs: DefaultCoeffs()} }

// CatCell holds tokens (provider-total attributed by estimated weight) and cost for one category in one state.
type CatCell struct{ Tokens, Cost float64 }

// SessionMetrics are the pre-registered per-session figures. All cost figures are input cost only (no output).
type SessionMetrics struct {
	ID                 string
	Requests, Priced   int
	InputCost          float64
	NewToolResultCost  float64
	NewAboveCost       float64
	RepeatedCost       float64
	ExtraReReadCost    float64 // later cache-read/input cost of blocks that were above threshold when first new
	CacheRead, TotalIn float64
	ApproxRequests     int // requests with cache-creation tokens: the write TTL is unknown, so the cost is approximate
	A, B, AB, C, D     float64
	Excluded           bool    // fewer than MinSessionRequests requests: not part of the verdict
	Extended           float64 // (NewAboveCost + ExtraReReadCost) / InputCost
}

type Matrix map[Category]struct{ New, Repeated CatCell }

// Result is the computed analysis.
type Result struct {
	Params   Params
	Sessions []SessionMetrics
	Matrix   Matrix
	Pooled   SessionMetrics

	Verdict                                                      string // "worthwhile" | "not_justified" | "insufficient" | "none"
	VerdictDetail                                                string
	PrimaryAB, LeaveLargestOutAB                                 float64
	LargestSessionID                                             string
	Eligible, Usable                                             int
	ExcludedSessions, ExcludedRequests                           int
	PooledAll                                                    SessionMetrics
	MedianA, MedianB, MedianAB, MedianC, MedianD, MedianExtended float64

	Requests, UsageMissing, Unpriced int
	Calibration                      ErrorStats
}

func clampPos(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

// Compute analyses sessions. Requests without complete reported usage, or without a price, are excluded from the
// token and cost maths and counted.
func Compute(sessions []*Session, p Params) Result {
	res := Result{Params: p, Matrix: Matrix{}}
	res.Calibration = Evaluate(Samples(sessions))
	for _, s := range sessions {
		m := SessionMetrics{ID: s.ID, Requests: len(s.Recs)}
		var prev *Request
		above := map[string]bool{}
		for _, r := range s.Recs {
			res.Requests++
			lcp := 0
			if prev != nil {
				lcp = CommonPrefix(prev.Items, r.Req.Items)
			}
			prev = r.Req
			if !r.UsageOK {
				res.UsageMissing++
				continue
			}
			price, ok := p.Prices.Lookup(r.Req.Provider, r.Req.Model)
			if !ok {
				res.Unpriced++
				continue
			}
			T := float64(r.Usage.Input)
			read, create := float64(r.Usage.CacheRead), float64(r.Usage.CacheCreate)
			uncached := clampPos(T - read - create)
			writeRate := price.writeRate()
			reqCost := (uncached*price.In + read*price.Read + create*writeRate) / 1e6

			weights := make([]float64, len(r.Req.Items))
			var W float64
			for i, it := range r.Req.Items {
				weights[i] = p.Coeffs.Tok[it.Cat] * float64(it.Chars)
				W += weights[i]
			}
			if W == 0 || reqCost == 0 {
				continue
			}
			tok := func(i int) float64 { return T * weights[i] / W }
			var repTok float64
			for i := 0; i < lcp && i < len(r.Req.Items); i++ {
				repTok += tok(i)
			}
			rateNew := price.In
			if create > 0 {
				rateNew = writeRate
				m.ApproxRequests++ // the write retention tier is unknown
			}
			readPortion := math.Min(read, repTok)
			repRate := 0.0
			if repTok > 0 {
				repRate = (readPortion*price.Read + (repTok-readPortion)*price.In) / repTok
			}

			m.Priced++
			m.InputCost += reqCost
			m.CacheRead += read
			m.TotalIn += T
			for i, it := range r.Req.Items {
				t := tok(i)
				cell := res.Matrix[it.Cat]
				if i < lcp {
					c := t * repRate / 1e6
					cell.Repeated.Tokens += t
					cell.Repeated.Cost += c
					m.RepeatedCost += c
					if above[it.Hash] {
						m.ExtraReReadCost += c
					}
				} else {
					c := t * rateNew / 1e6
					cell.New.Tokens += t
					cell.New.Cost += c
					if it.Cat == CatToolResults {
						m.NewToolResultCost += c
						if it.Lines >= p.MinLines && it.Bytes >= p.MinBytes {
							m.NewAboveCost += c
							above[it.Hash] = true
						}
					}
				}
				res.Matrix[it.Cat] = cell
			}
		}
		finish(&m)
		res.Sessions = append(res.Sessions, m)
	}

	for i := range res.Sessions {
		m := &res.Sessions[i]
		m.Excluded = m.Requests < MinSessionRequests
		if m.Excluded {
			res.ExcludedSessions++
			res.ExcludedRequests += m.Requests
		} else {
			res.Eligible++
		}
	}
	var usable []SessionMetrics
	for _, m := range res.Sessions {
		if !m.Excluded && m.Priced > 0 && m.InputCost > 0 {
			usable = append(usable, m)
		}
	}
	res.Usable = len(usable)
	res.PooledAll = pool(res.Sessions)
	res.Pooled = pool(usable)
	var as, bs, abs, cs, ds, es []float64
	for _, m := range usable {
		as, bs, abs, cs, ds, es = append(as, m.A), append(bs, m.B), append(abs, m.AB), append(cs, m.C), append(ds, m.D), append(es, m.Extended)
	}
	res.MedianA, res.MedianB, res.MedianAB = median(as), median(bs), median(abs)
	res.MedianC, res.MedianD, res.MedianExtended = median(cs), median(ds), median(es)
	res.PrimaryAB = res.Pooled.AB
	if len(usable) > 0 {
		largest := 0
		for i, m := range usable {
			if m.InputCost > usable[largest].InputCost {
				largest = i
			}
		}
		res.LargestSessionID = usable[largest].ID
		rest := append(append([]SessionMetrics{}, usable[:largest]...), usable[largest+1:]...)
		res.LeaveLargestOutAB = pool(rest).AB
	}
	excl := fmt.Sprintf("%d session(s) with %d request(s) were excluded for having fewer than %d requests.", res.ExcludedSessions, res.ExcludedRequests, MinSessionRequests)
	switch {
	case res.PooledAll.Priced == 0:
		res.Verdict = "none"
		res.VerdictDetail = "NO VERDICT: no request had both complete provider-reported usage and a price. " +
			"Provide --prices (see analyze-prices.template.csv) with prices from the providers' official pages."
	case res.Usable < MinEligibleSessions:
		res.Verdict = "insufficient"
		res.VerdictDetail = fmt.Sprintf("INSUFFICIENT DATA: only %d session(s) with at least %d priced requests remain; at least %d are needed. NO VERDICT. %s",
			res.Usable, MinSessionRequests, MinEligibleSessions, excl)
	case res.PrimaryAB >= VerdictThreshold && res.LeaveLargestOutAB >= LeaveLargestOutThreshold:
		res.Verdict = "worthwhile"
		res.VerdictDetail = fmt.Sprintf("SAVER WORTHWHILE on these sessions: the pooled share of input cost in new tool_result blocks above the compression thresholds is %s (needs >= %s) and stays %s (needs >= %s) with the largest session (%s) removed. %s",
			pct(res.PrimaryAB), pct(VerdictThreshold), pct(res.LeaveLargestOutAB), pct(LeaveLargestOutThreshold), res.LargestSessionID, excl)
	default:
		res.Verdict = "not_justified"
		why := ""
		if res.PrimaryAB < VerdictThreshold {
			why += fmt.Sprintf(" The pooled figure %s is below %s.", pct(res.PrimaryAB), pct(VerdictThreshold))
		}
		if res.LeaveLargestOutAB < LeaveLargestOutThreshold {
			why += fmt.Sprintf(" With the largest session (%s) removed it is %s, below %s.", res.LargestSessionID, pct(res.LeaveLargestOutAB), pct(LeaveLargestOutThreshold))
		}
		res.VerdictDetail = "SAVER NOT JUSTIFIED on these sessions:" + why + " " + excl
	}
	return res
}

// pool sums sessions into one SessionMetrics (cost-weighted figures).
func pool(ms []SessionMetrics) SessionMetrics {
	p := SessionMetrics{ID: "pooled"}
	for _, m := range ms {
		p.Requests += m.Requests
		p.Priced += m.Priced
		p.InputCost += m.InputCost
		p.NewToolResultCost += m.NewToolResultCost
		p.NewAboveCost += m.NewAboveCost
		p.RepeatedCost += m.RepeatedCost
		p.ExtraReReadCost += m.ExtraReReadCost
		p.CacheRead += m.CacheRead
		p.TotalIn += m.TotalIn
		p.ApproxRequests += m.ApproxRequests
	}
	finish(&p)
	return p
}

func finish(m *SessionMetrics) {
	if m.InputCost > 0 {
		m.A = m.NewToolResultCost / m.InputCost
		m.AB = m.NewAboveCost / m.InputCost
		m.C = m.RepeatedCost / m.InputCost
		m.Extended = (m.NewAboveCost + m.ExtraReReadCost) / m.InputCost
	}
	if m.NewToolResultCost > 0 {
		m.B = m.NewAboveCost / m.NewToolResultCost
	}
	if m.TotalIn > 0 {
		m.D = m.CacheRead / m.TotalIn
	}
}

func sortedMatrixKeys(m Matrix) []Category {
	keys := make([]Category, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}
