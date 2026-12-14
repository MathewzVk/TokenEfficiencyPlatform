package analyze

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"
)

// GroundTruth counts the exact input tokens of a request body. It is an interface so that the analyze package contains
// no network code: the only implementation lives in internal/groundtruth and is wired in solely when the user passes
// --ground-truth=count-tokens and confirms what will be sent.
type GroundTruth interface {
	CountTokens(ctx context.Context, body []byte) (int, error)
}

// GTFields are the only request fields sent to the token-counting endpoint (max_tokens, stream, etc. are dropped).
var GTFields = []string{"model", "system", "messages", "tools", "tool_choice"}

// GTBody reduces a recorded Anthropic request to the fields the count_tokens endpoint accepts.
func GTBody(raw []byte) ([]byte, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	keep := map[string]json.RawMessage{}
	for _, f := range GTFields {
		if v, ok := all[f]; ok {
			keep[f] = v
		}
	}
	if _, ok := keep["model"]; !ok {
		return nil, errors.New("no model in request")
	}
	return json.Marshal(keep)
}

// GTPlan describes exactly what a ground-truth run would send.
type GTPlan struct {
	Requests   int
	TotalBytes int
	Skipped    int // non-Anthropic recordings (OpenAI has no equivalent endpoint here)
	Bodies     [][]byte
	Recs       []*Recording
}

func PlanGroundTruth(recs []*Recording) GTPlan {
	var p GTPlan
	for _, r := range recs {
		if r.Req.Provider != "anthropic" {
			p.Skipped++
			continue
		}
		b, err := GTBody(r.ReqBody)
		if err != nil {
			p.Skipped++
			continue
		}
		p.Requests++
		p.TotalBytes += len(b)
		p.Bodies = append(p.Bodies, b)
		p.Recs = append(p.Recs, r)
	}
	return p
}

// GTStats compares exact counts with reported usage and with the estimator.
type GTStats struct {
	N, Failed                       int
	VsUsageMedian, VsUsageP95       float64
	VsEstimateMedian, VsEstimateP95 float64
}

// ApplyGroundTruth counts every planned request and summarises the differences.
func ApplyGroundTruth(ctx context.Context, gt GroundTruth, plan GTPlan, coeffs Coeffs) *GTStats {
	st := &GTStats{}
	var vu, ve []float64
	for i, body := range plan.Bodies {
		n, err := gt.CountTokens(ctx, body)
		if err != nil || n <= 0 {
			st.Failed++
			continue
		}
		st.N++
		r := plan.Recs[i]
		exact := float64(n)
		if r.UsageOK {
			vu = append(vu, math.Abs(exact-float64(r.Usage.Input))/exact)
		}
		est := coeffs.Predict(charsByCategory(r.Req))
		ve = append(ve, math.Abs(est-exact)/exact)
	}
	sort.Float64s(vu)
	sort.Float64s(ve)
	st.VsUsageMedian, st.VsUsageP95 = median(vu), percentile(vu, 0.95)
	st.VsEstimateMedian, st.VsEstimateP95 = median(ve), percentile(ve, 0.95)
	return st
}
