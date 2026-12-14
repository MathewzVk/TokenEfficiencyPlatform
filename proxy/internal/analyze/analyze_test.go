package analyze

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tep-proxy/internal/capture"
	"tep-proxy/internal/synth"
)

func near(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.6f, want %.6f (+-%g)", name, got, want, tol)
	}
}

func j(v any) []byte { b, _ := json.Marshal(v); return b }

// ---------- parsing and categorization ----------

func TestAnthropicCategorizationAndToolNameResolution(t *testing.T) {
	body := j(map[string]any{
		"model": "m", "system": "S", "tools": []any{map[string]any{"name": "Bash"}},
		"messages": []any{
			map[string]any{"role": "user", "content": "hello"},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "text", "text": "ok"},
				map[string]any{"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": "ls"}},
				map[string]any{"type": "thinking", "thinking": "hmm"}}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "a\nb\nc"},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": "AAAA"}}}},
		}})
	r, err := ParseRequest("/v1/messages", body)
	if err != nil {
		t.Fatal(err)
	}
	got := map[Category]int{}
	for _, it := range r.Items {
		got[it.Cat]++
	}
	want := map[Category]int{CatTools: 1, CatSystem: 1, CatUser: 1, CatAssistant: 2, CatToolResults: 1, CatOther: 2}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("categories %v, want %v", got, want)
	}
	for _, it := range r.Items {
		if it.Cat == CatToolResults && (it.ToolName != "Bash" || it.Lines != 3 || it.Bytes != 5) {
			t.Fatalf("tool result details wrong: %+v", it)
		}
		if it.Cat == CatOther && it.Chars > 0 && it.Unsized {
			t.Fatalf("unsized items must have no chars: %+v", it)
		}
	}
}

func TestOpenAIChatAndResponsesCategorization(t *testing.T) {
	chat := j(map[string]any{"model": "m", "tools": []any{map[string]any{"type": "function"}}, "messages": []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "c1", "function": map[string]any{"name": "grep", "arguments": "{}"}}}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "x\ny"}}})
	r, err := ParseRequest("/v1/chat/completions", chat)
	if err != nil {
		t.Fatal(err)
	}
	var tr *Item
	cats := map[Category]int{}
	for i, it := range r.Items {
		cats[it.Cat]++
		if it.Cat == CatToolResults {
			tr = &r.Items[i]
		}
	}
	if tr == nil || tr.ToolName != "grep" || tr.Lines != 2 || cats[CatSystem] != 1 || cats[CatTools] != 1 || cats[CatAssistant] != 1 {
		t.Fatalf("chat: %v %+v", cats, tr)
	}

	resp := j(map[string]any{"model": "m", "instructions": "be brief", "input": []any{
		map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "hello"}}},
		map[string]any{"type": "function_call", "name": "sh", "arguments": "{}", "call_id": "k1"},
		map[string]any{"type": "function_call_output", "call_id": "k1", "output": "l1\nl2\nl3"}}})
	r2, err := ParseRequest("/v1/responses", resp)
	if err != nil {
		t.Fatal(err)
	}
	cats = map[Category]int{}
	for _, it := range r2.Items {
		cats[it.Cat]++
		if it.Cat == CatToolResults && (it.ToolName != "sh" || it.Lines != 3) {
			t.Fatalf("responses tool output: %+v", it)
		}
	}
	if cats[CatSystem] != 1 || cats[CatUser] != 1 || cats[CatAssistant] != 1 || cats[CatToolResults] != 1 {
		t.Fatalf("responses: %v", cats)
	}
	if _, err := ParseRequest("/v1/other", []byte(`{}`)); err == nil {
		t.Fatal("unsupported paths must error")
	}
}

func TestCommonPrefixSplitsRepeatedFromNew(t *testing.T) {
	a := []Item{{Hash: "1"}, {Hash: "2"}, {Hash: "3"}}
	b := []Item{{Hash: "1"}, {Hash: "2"}, {Hash: "x"}, {Hash: "y"}}
	if CommonPrefix(a, b) != 2 || CommonPrefix(nil, b) != 0 || CommonPrefix(a, a) != 3 {
		t.Fatal("prefix wrong")
	}
}

// ---------- fixture with hand-computed numbers ----------

func rec(t *testing.T, dir string, at time.Time, body []byte, in, read, create int) {
	t.Helper()
	resp := j(map[string]any{"model": "claude-test", "content": []any{}, "usage": map[string]any{
		"input_tokens": in, "cache_read_input_tokens": read, "cache_creation_input_tokens": create, "output_tokens": 10}})
	r := capture.Record{CapturedAt: at, Provider: "anthropic", Method: "POST", Path: "/v1/messages", Status: 200,
		ResponseHeaders: map[string]string{"content-type": "application/json"}}
	r.SetBodies(body, resp)
	if _, err := capture.WriteRecord(dir, r); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	dir   string
	trLen int
}

func bigLog(lines, width int) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		b.WriteString(strings.Repeat("x", width-1) + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// Two requests: #1 = system(100) + user(100); #2 adds assistant(100) + a big tool_result. Coefficients are forced to
// 1 token per char (no intercept), so estimated tokens equal characters and every figure can be computed by hand.
func buildFixture(t *testing.T, trText string, extraReRead bool) (fixture, Params) {
	dir := t.TempDir()
	sys := strings.Repeat("s", 100)
	user := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": strings.Repeat("u", 100)}}}
	asst := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": strings.Repeat("a", 100)}}}
	res := map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": trText}}}
	base := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	mk := func(msgs ...any) []byte {
		return j(map[string]any{"model": "claude-test", "system": sys, "messages": msgs})
	}

	rec(t, dir, base, mk(user), 0, 0, 200)
	T2 := 100 + 100 + 100 + len(trText)
	rec(t, dir, base.Add(time.Minute), mk(user, asst, res), 0, 200, T2-200)
	if extraReRead {
		asst2 := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": strings.Repeat("b", 100)}}}
		user2 := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": strings.Repeat("c", 100)}}}
		T3 := T2 + 200
		rec(t, dir, base.Add(2*time.Minute), mk(user, asst, res, asst2, user2), 0, T2, T3-T2)
	}
	p := DefaultParams()
	for _, k := range Categories {
		p.Coeffs.Tok[k] = 1
	}
	w := 12.5
	p.Prices = Prices{"anthropic/claude-test": {In: 10, Read: 1, Out: 0, Write: &w}}
	return fixture{dir: dir, trLen: len(trText)}, p
}

func compute(t *testing.T, f fixture, p Params) Result {
	recs, skipped, err := Load(f.dir)
	if err != nil || len(skipped) != 0 || len(recs) == 0 {
		t.Fatalf("load: %v %v", err, skipped)
	}
	return Compute(GroupSessions(recs), p)
}

func TestMetricsMatchHandComputedValues(t *testing.T) {
	text := bigLog(300, 40) // 300 lines, ~12 KB: above both thresholds
	f, p := buildFixture(t, text, false)
	res := compute(t, f, p)
	if len(res.Sessions) != 1 {
		t.Fatalf("expected one session, got %d", len(res.Sessions))
	}
	L := float64(f.trLen)
	T2 := 300 + L
	// request 1: 200 tokens all written to cache: cost 200*12.5. request 2: read 200 at 1, create T2-200 at 12.5.
	cost1 := 200 * 12.5
	cost2 := 200*1 + (T2-200)*12.5
	total := cost1 + cost2
	newTR := L * 12.5 // the new tool_result is written to the cache at the write rate
	m := res.Sessions[0]
	near(t, "input cost", m.InputCost, total/1e6, 1e-12)
	near(t, "a", m.A, newTR/total, 1e-9)
	near(t, "b", m.B, 1, 1e-9)
	near(t, "a*b", m.AB, newTR/total, 1e-9)
	near(t, "c (repeated history at the read price)", m.C, 200.0/total, 1e-9)
	near(t, "d (cache hit rate)", m.D, 200/(200+T2), 1e-9)
	if m.ApproxRequests != 2 {
		t.Errorf("both requests have cache-creation tokens so both are approximate, got %d", m.ApproxRequests)
	}
	// per-session figures are still computed, but a 2-request session is excluded from the verdict
	if res.Verdict != "insufficient" || !m.Excluded || res.ExcludedSessions != 1 || res.ExcludedRequests != 2 {
		t.Errorf("verdict %q excluded=%v (%d sessions, %d requests)", res.Verdict, m.Excluded, res.ExcludedSessions, res.ExcludedRequests)
	}
}

func TestExtendedCeilingCountsLaterReReadsOfAboveThresholdBlocks(t *testing.T) {
	f, p := buildFixture(t, bigLog(300, 40), true)
	res := compute(t, f, p)
	m := res.Sessions[0]
	if m.ExtraReReadCost <= 0 || m.Extended <= m.AB {
		t.Fatalf("the block is re-read in request 3, so the extended ceiling must exceed a*b: %+v", m)
	}
	// the verdict figure itself must not include re-reads
	near(t, "verdict figure excludes re-reads", m.AB, m.NewAboveCost/m.InputCost, 1e-12)
}

func TestNoPricesGivesNoVerdictAndSaysWhy(t *testing.T) {
	f, p := buildFixture(t, bigLog(300, 40), false)
	p.Prices = nil
	res := compute(t, f, p)
	if res.Verdict != "none" || !strings.Contains(res.VerdictDetail, "--prices") || res.Unpriced != 2 {
		t.Fatalf("%q unpriced=%d", res.VerdictDetail, res.Unpriced)
	}
}

func TestVerdictRuleConstantsAreFixed(t *testing.T) {
	// Revised once, before any real data was analysed (see metrics.go). They must not change after seeing results.
	if VerdictThreshold != 0.10 || LeaveLargestOutThreshold != 0.05 || MinSessionRequests != 5 || MinEligibleSessions != 3 {
		t.Fatalf("verdict rule changed: primary %v, leave-largest-out %v, min requests %d, min sessions %d",
			VerdictThreshold, LeaveLargestOutThreshold, MinSessionRequests, MinEligibleSessions)
	}
}

func TestRequestsWithoutCompleteUsageAreExcludedAndCounted(t *testing.T) {
	f, p := buildFixture(t, bigLog(300, 40), false)
	// add a request whose response has no usage
	r := capture.Record{CapturedAt: time.Date(2025, 3, 1, 1, 0, 0, 0, time.UTC), Provider: "anthropic", Path: "/v1/messages", Status: 200}
	r.SetBodies(j(map[string]any{"model": "claude-test", "system": strings.Repeat("s", 100), "messages": []any{map[string]any{"role": "user", "content": "q"}}}), []byte(`{"model":"claude-test"}`))
	if _, err := capture.WriteRecord(f.dir, r); err != nil {
		t.Fatal(err)
	}
	res := compute(t, f, p)
	if res.UsageMissing != 1 || res.Requests != 3 {
		t.Fatalf("requests=%d usageMissing=%d", res.Requests, res.UsageMissing)
	}
}

func TestSessionsAreSeparatedByTheirFirstMessage(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	mk := func(first string) []byte {
		return j(map[string]any{"model": "claude-test", "system": "S", "messages": []any{map[string]any{"role": "user", "content": first}}})
	}
	rec(t, dir, base, mk("task one"), 5, 0, 0)
	rec(t, dir, base.Add(time.Second), mk("task two"), 5, 0, 0)
	rec(t, dir, base.Add(2*time.Second), mk("task one"), 5, 0, 0)
	recs, _, _ := Load(dir)
	s := GroupSessions(recs)
	if len(s) != 2 || len(s[0].Recs) != 2 || len(s[1].Recs) != 1 {
		t.Fatalf("grouping wrong: %d sessions", len(s))
	}
}

func TestTruncatedRequestsAreSkippedWithAReason(t *testing.T) {
	dir := t.TempDir()
	r := capture.Record{CapturedAt: time.Now().UTC(), Provider: "anthropic", Path: "/v1/messages", Status: 200, RequestTruncated: true}
	r.SetBodies([]byte(`{"model":"m"`), []byte(`{}`))
	if _, err := capture.WriteRecord(dir, r); err != nil {
		t.Fatal(err)
	}
	recs, skipped, _ := Load(dir)
	if len(recs) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0], "truncated") {
		t.Fatalf("%v %v", recs, skipped)
	}
}

func TestJSONOutputIsValidEvenWithNoData(t *testing.T) {
	var out bytes.Buffer
	if err := JSON(&out, Compute(nil, DefaultParams()), Extras{}); err != nil || !json.Valid(out.Bytes()) {
		t.Fatalf("invalid JSON: %v %s", err, out.String())
	}
}

// ---------- calibration on synthetic data with a known truth ----------

func synthSessions(t *testing.T) []*Session {
	dir := filepath.Join(t.TempDir(), "synth")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := synth.Generate(dir, synth.DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	recs, skipped, err := Load(dir)
	if err != nil || len(skipped) != 0 {
		t.Fatalf("%v %v", err, skipped)
	}
	return GroupSessions(recs)
}

func TestCalibrationRecoversTheHiddenRatiosAndBeatsCharsOverFour(t *testing.T) {
	sessions := synthSessions(t)
	if len(sessions) != 6 {
		t.Fatalf("expected 6 synthetic sessions, got %d", len(sessions))
	}
	var flat []Sample
	for _, s := range Samples(sessions) {
		flat = append(flat, s...)
	}
	c := Fit(flat)
	if !c.Calibrated {
		t.Fatal("should be calibrated")
	}
	// Well-identified categories are recovered closely. Assistant text is NOT: its size grows linearly with the turn
	// count, so it cannot be cleanly separated from the per-request constant (a documented limit), and is only checked loosely.
	for cat, truth := range map[Category]float64{CatSystem: 0.24, CatTools: 0.31, CatToolResults: 0.33} {
		near(t, "ratio "+string(cat), c.Tok[cat], truth, 0.03)
	}
	near(t, "ratio assistant_history (weakly identifiable)", c.Tok[CatAssistant], 0.27, 0.15)
	ev := Evaluate(Samples(sessions))
	if ev.Method != "leave-one-session-out" {
		t.Fatalf("method %q", ev.Method)
	}
	if ev.MedianRelErr > 0.05 || ev.P95RelErr > 0.20 {
		t.Errorf("out-of-sample error too high: median %.3f p95 %.3f", ev.MedianRelErr, ev.P95RelErr)
	}
	if ev.MedianRelErr >= ev.BaselineMedian {
		t.Errorf("calibrated (%.3f) should beat chars/4 (%.3f)", ev.MedianRelErr, ev.BaselineMedian)
	}
}

func TestFewSamplesFallBackToTheUncalibratedDefaultAndSayItIsInSample(t *testing.T) {
	few := []Sample{{Chars: map[Category]float64{CatUser: 1000}, T: 250}}
	c := Fit(few)
	if c.Calibrated || c.Tok[CatUser] != DefaultTokensPerChar {
		t.Fatalf("%+v", c)
	}
	if ev := Evaluate([][]Sample{few}); !strings.Contains(ev.Method, "in-sample") {
		t.Fatalf("method %q", ev.Method)
	}
	if ev := Evaluate(nil); ev.Method != "none" || ev.N != 0 {
		t.Fatalf("%+v", ev)
	}
}

func TestSyntheticSessionsProduceAFullReportWithCalibrationError(t *testing.T) {
	sessions := synthSessions(t)
	var flat []Sample
	for _, s := range Samples(sessions) {
		flat = append(flat, s...)
	}
	p := DefaultParams()
	p.Coeffs = Fit(flat)
	w := 3.75
	p.Prices = Prices{"anthropic/claude-synth": {In: 3, Read: 0.3, Out: 15, Write: &w}} // SYNTHETIC test prices
	res := Compute(sessions, p)
	if res.Verdict == "none" || len(res.Sessions) != 6 {
		t.Fatalf("verdict %q sessions %d", res.Verdict, len(res.Sessions))
	}
	var out bytes.Buffer
	Render(&out, res, Extras{})
	for _, want := range []string{"leave-one-session-out", "median", "p95", "tool_results", "which ones drive the result"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report missing %q", want)
		}
	}
}

// ---------- ground truth plumbing (no network here) ----------

func TestGroundTruthBodyKeepsOnlyCountableFields(t *testing.T) {
	b, err := GTBody(j(map[string]any{"model": "m", "max_tokens": 1, "stream": true, "temperature": 0.5, "system": "s",
		"messages": []any{}, "tools": []any{}, "metadata": map[string]any{"user_id": "u"}}))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, banned := range []string{"max_tokens", "stream", "temperature", "metadata"} {
		if _, ok := m[banned]; ok {
			t.Errorf("%s must not be sent", banned)
		}
	}
	for _, k := range GTFields {
		if k != "tool_choice" {
			if _, ok := m[k]; !ok {
				t.Errorf("%s should be kept", k)
			}
		}
	}
	if _, err := GTBody([]byte(`{"messages":[]}`)); err == nil {
		t.Fatal("a request without a model cannot be counted")
	}
}
