package analyze

import (
	"math"
	"sort"
)

// DefaultTokensPerChar is the uncalibrated rule of thumb (about 4 characters per token). It is only a fallback.
const DefaultTokensPerChar = 0.25

// minSamplesToFit is the fewest recorded requests needed before coefficients are fitted instead of defaulted.
const minSamplesToFit = 8

// Coeffs map characters to estimated tokens per category, plus a per-request constant (message framing).
type Coeffs struct {
	Tok        map[Category]float64
	Intercept  float64
	Calibrated bool
	Samples    int
}

func DefaultCoeffs() Coeffs {
	c := Coeffs{Tok: map[Category]float64{}}
	for _, k := range Categories {
		c.Tok[k] = DefaultTokensPerChar
	}
	return c
}

func (c Coeffs) Predict(chars map[Category]float64) float64 {
	t := c.Intercept
	for _, k := range Categories {
		t += c.Tok[k] * chars[k]
	}
	return t
}

// Sample is one request: characters per category and the provider-reported total input tokens.
type Sample struct {
	Chars map[Category]float64
	T     float64
}

// Fit solves a non-negative least squares problem, T ~ sum(tok_k * chars_k) + intercept, by cyclic coordinate descent
// (deterministic, no dependencies). With fewer than minSamplesToFit samples it returns the uncalibrated default.
func Fit(samples []Sample) Coeffs {
	if len(samples) < minSamplesToFit {
		c := DefaultCoeffs()
		c.Samples = len(samples)
		return c
	}
	nc := len(Categories) + 1
	cols := make([][]float64, nc)
	scale := make([]float64, nc)
	y := make([]float64, len(samples))
	for j := range cols {
		cols[j] = make([]float64, len(samples))
	}
	for i, s := range samples {
		y[i] = s.T
		for j, k := range Categories {
			cols[j][i] = s.Chars[k]
		}
		cols[nc-1][i] = 1
	}
	for j := range cols {
		for _, v := range cols[j] {
			scale[j] = math.Max(scale[j], math.Abs(v))
		}
		if scale[j] == 0 {
			scale[j] = 1
		}
		for i := range cols[j] {
			cols[j][i] /= scale[j]
		}
	}
	a := make([]float64, nc)
	resid := append([]float64(nil), y...)
	for sweep := 0; sweep < 20000; sweep++ {
		maxChange := 0.0
		for j := 0; j < nc; j++ {
			var num, den float64
			for i := range y {
				num += cols[j][i] * (resid[i] + cols[j][i]*a[j])
				den += cols[j][i] * cols[j][i]
			}
			if den == 0 {
				continue
			}
			next := math.Max(0, num/den)
			if d := next - a[j]; d != 0 {
				for i := range y {
					resid[i] -= cols[j][i] * d
				}
				maxChange = math.Max(maxChange, math.Abs(d)/math.Max(1, math.Abs(next)))
				a[j] = next
			}
		}
		if maxChange < 1e-12 {
			break
		}
	}
	c := Coeffs{Tok: map[Category]float64{}, Calibrated: true, Samples: len(samples)}
	for j, k := range Categories {
		c.Tok[k] = a[j] / scale[j]
	}
	c.Intercept = a[nc-1] / scale[nc-1]
	// A category that never appeared in the data cannot be fitted: keep the default instead of 0.
	for _, k := range Categories {
		seen := false
		for _, s := range samples {
			if s.Chars[k] > 0 {
				seen = true
				break
			}
		}
		if !seen || c.Tok[k] == 0 {
			c.Tok[k] = DefaultTokensPerChar
		}
	}
	return c
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return math.NaN()
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	return sorted[idx]
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// ErrorStats describes how far estimated request totals are from provider-reported totals.
type ErrorStats struct {
	Method         string // leave-one-session-out | in-sample (optimistic) | none
	N              int
	MedianRelErr   float64 // |estimate - reported| / reported, per request
	P95RelErr      float64
	Bias           float64 // sum(estimate)/sum(reported) - 1
	BaselineMedian float64 // the same with the uncalibrated chars/4 rule
	BaselineP95    float64
}

// Evaluate measures the estimator against reported usage. With three or more sessions it is leave-one-session-out
// (fit on the other sessions, predict this one) so the error is out-of-sample; otherwise it is in-sample and labelled so.
func Evaluate(bySession [][]Sample) ErrorStats {
	var all []Sample
	for _, s := range bySession {
		all = append(all, s...)
	}
	st := ErrorStats{Method: "none", N: len(all)}
	if len(all) == 0 {
		return st
	}
	var rel, base []float64
	var sumEst, sumRep float64
	predictWith := func(c Coeffs, s Sample) {
		est := c.Predict(s.Chars)
		rel = append(rel, math.Abs(est-s.T)/s.T)
		sumEst += est
		sumRep += s.T
	}
	d := DefaultCoeffs()
	for _, s := range all {
		base = append(base, math.Abs(d.Predict(s.Chars)-s.T)/s.T)
	}
	if len(bySession) >= 3 {
		st.Method = "leave-one-session-out"
		for i, held := range bySession {
			var train []Sample
			for j, s := range bySession {
				if j != i {
					train = append(train, s...)
				}
			}
			c := Fit(train)
			for _, s := range held {
				predictWith(c, s)
			}
		}
	} else {
		st.Method = "in-sample (optimistic: fewer than 3 sessions)"
		c := Fit(all)
		for _, s := range all {
			predictWith(c, s)
		}
	}
	sort.Float64s(rel)
	sort.Float64s(base)
	st.MedianRelErr, st.P95RelErr = median(rel), percentile(rel, 0.95)
	st.BaselineMedian, st.BaselineP95 = median(base), percentile(base, 0.95)
	st.Bias = sumEst/sumRep - 1
	return st
}
