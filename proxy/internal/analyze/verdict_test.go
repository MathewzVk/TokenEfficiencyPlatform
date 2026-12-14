package analyze

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type sessSpec struct {
	name     string
	requests int
	lines    int // lines per tool_result block (width 40: 300 lines is about 12 KB, above the default thresholds)
}

// buildSessions writes one session per spec: a fixed first message, then every turn adds an assistant message and a
// tool_result. Coefficients are forced to 1 token/char so costs are easy to reason about.
func buildSessions(t *testing.T, specs []sessSpec) (string, Params) {
	dir := t.TempDir()
	base := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	for si, sp := range specs {
		sys := (sp.name + strings.Repeat("s", 100))[:100]
		user := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": strings.Repeat("u", 100)}}}
		msgs := []any{user}
		prev := 0
		for k := 1; k <= sp.requests; k++ {
			if k > 1 {
				id := fmt.Sprintf("t%d_%d", si, k)
				msgs = append(msgs,
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": strings.Repeat("a", 100)}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": bigLog(sp.lines, 40) + id}}})
			}
			body := j(map[string]any{"model": "claude-test", "system": sys, "messages": msgs})
			total := len(sys) + 100
			for _, m := range msgs[1:] {
				total += len(j(m)) // only relative sizes matter for these tests
			}
			rec(t, dir, base.Add(time.Duration(si)*time.Hour+time.Duration(k)*time.Minute), body, 0, prev, total-prev)
			prev = total
		}
	}
	p := DefaultParams()
	for _, k := range Categories {
		p.Coeffs.Tok[k] = 1
	}
	w := 12.5
	p.Prices = Prices{"anthropic/claude-test": {In: 10, Read: 1, Out: 0, Write: &w}}
	return dir, p
}

func runSpecs(t *testing.T, specs []sessSpec) Result {
	dir, p := buildSessions(t, specs)
	recs, skipped, err := Load(dir)
	if err != nil || len(skipped) != 0 {
		t.Fatalf("%v %v", err, skipped)
	}
	return Compute(GroupSessions(recs), p)
}

func reportLines(res Result) []string {
	var out bytes.Buffer
	Render(&out, res, Extras{})
	return strings.Split(out.String(), "\n")
}

func TestWorthwhileWhenPooledAndLeaveLargestOutBothClearTheBar(t *testing.T) {
	res := runSpecs(t, []sessSpec{{"a", 6, 300}, {"b", 6, 300}, {"c", 6, 300}, {"d", 6, 300}})
	if res.Verdict != "worthwhile" || res.Usable != 4 {
		t.Fatalf("%q usable=%d: %s", res.Verdict, res.Usable, res.VerdictDetail)
	}
	if res.PrimaryAB < VerdictThreshold || res.LeaveLargestOutAB < LeaveLargestOutThreshold {
		t.Fatalf("primary %.3f, leave-largest-out %.3f", res.PrimaryAB, res.LeaveLargestOutAB)
	}
	if res.Pooled.AB != res.PrimaryAB {
		t.Fatal("the primary metric is the pooled cost-weighted a x b")
	}
}

func TestNotJustifiedWhenToolResultsAreBelowTheThresholds(t *testing.T) {
	res := runSpecs(t, []sessSpec{{"a", 6, 30}, {"b", 6, 30}, {"c", 6, 30}})
	if res.Verdict != "not_justified" || res.PrimaryAB != 0 {
		t.Fatalf("%q primary %.3f", res.Verdict, res.PrimaryAB)
	}
	lines := reportLines(res)
	if !strings.HasPrefix(lines[0], "=== VERDICT") || !strings.Contains(lines[1], "SAVER NOT JUSTIFIED") {
		t.Fatalf("the verdict must come first:\n%s", strings.Join(lines[:4], "\n"))
	}
	text := strings.Join(lines, "\n")
	for _, want := range []string{"cache hit rate", "tool schemas", "cheaper model", "Alternatives", "KNOWN LIMITS", "CALIBRATION", "approximate_cost", "SESSIONS"} {
		if !strings.Contains(text, want) {
			t.Errorf("report is missing %q", want)
		}
	}
}

func TestOneHugeSessionCannotCarryTheVerdictAlone(t *testing.T) {
	res := runSpecs(t, []sessSpec{{"huge", 8, 3000}, {"small1", 6, 30}, {"small2", 6, 30}})
	if res.PrimaryAB < VerdictThreshold {
		t.Fatalf("the huge session should push the pooled figure over 10%%, got %.3f", res.PrimaryAB)
	}
	if res.LeaveLargestOutAB >= LeaveLargestOutThreshold {
		t.Fatalf("without the huge session nothing is above threshold, got %.3f", res.LeaveLargestOutAB)
	}
	if res.Verdict != "not_justified" || !strings.Contains(res.VerdictDetail, "largest session") {
		t.Fatalf("%q: %s", res.Verdict, res.VerdictDetail)
	}
	largest := ""
	for _, m := range res.Sessions {
		if m.Requests == 8 {
			largest = m.ID
		}
	}
	if res.LargestSessionID != largest {
		t.Fatalf("largest session %q, want %q", res.LargestSessionID, largest)
	}
}

func TestFewerThanThreeEligibleSessionsGivesInsufficientDataAndNoVerdict(t *testing.T) {
	res := runSpecs(t, []sessSpec{{"a", 6, 300}, {"b", 6, 300}, {"short", 3, 300}})
	if res.Verdict != "insufficient" || !strings.Contains(res.VerdictDetail, "NO VERDICT") || !strings.Contains(res.VerdictDetail, "INSUFFICIENT DATA") {
		t.Fatalf("%q: %s", res.Verdict, res.VerdictDetail)
	}
	if res.ExcludedSessions != 1 || res.ExcludedRequests != 3 || res.Usable != 2 {
		t.Fatalf("excluded %d sessions / %d requests, usable %d", res.ExcludedSessions, res.ExcludedRequests, res.Usable)
	}
	text := strings.Join(reportLines(res), "\n")
	if strings.Contains(text, "SAVER WORTHWHILE") || strings.Contains(text, "SAVER NOT JUSTIFIED") {
		t.Fatal("no verdict may be printed")
	}
}

func TestSessionsWithFiveRequestsAreEligibleAndFourAreExcluded(t *testing.T) {
	res := runSpecs(t, []sessSpec{{"five", 5, 300}, {"four", 4, 300}, {"six", 6, 300}, {"seven", 7, 300}})
	if res.ExcludedSessions != 1 || res.ExcludedRequests != 4 || res.Eligible != 3 || res.Usable != 3 {
		t.Fatalf("excluded %d/%d eligible %d usable %d", res.ExcludedSessions, res.ExcludedRequests, res.Eligible, res.Usable)
	}
}

func TestPerSessionTableShowsWhichSessionsAreInTheVerdict(t *testing.T) {
	res := runSpecs(t, []sessSpec{{"a", 6, 300}, {"b", 6, 300}, {"c", 6, 300}, {"tiny", 2, 300}})
	text := strings.Join(reportLines(res), "\n")
	for _, want := range []string{"in verdict", "excluded", "cost %", "1 session(s) with 2 request(s) excluded", "leave-largest-out", "median across"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

// ---------- placeholder prices and calibration warnings ----------

func writeFile(t *testing.T, name, content string) string {
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlaceholderPriceFilesAreDetectedAndNeverUsedAsRealPrices(t *testing.T) {
	template := writeFile(t, "analyze-prices.template.csv", PricesHeader+"\nREPLACE_ME_provider,REPLACE_ME_model,0,0,0,\n")
	prices, reasons, err := LoadPrices(template)
	if err != nil || len(prices) != 0 || len(reasons) < 2 {
		t.Fatalf("template: prices=%v reasons=%v err=%v", prices, reasons, err)
	}
	named := writeFile(t, "my-example-prices.csv", PricesHeader+"\nanthropic,m,3,0.3,15,3.75\n")
	if _, r, _ := LoadPrices(named); len(r) == 0 {
		t.Fatal("an 'example' file name must trigger the banner")
	}
	zeros := writeFile(t, "prices.csv", PricesHeader+"\nanthropic,m,0,0,0,\n")
	if _, r, _ := LoadPrices(zeros); len(r) == 0 {
		t.Fatal("all-zero rows must trigger the banner")
	}
	marked := writeFile(t, "prices.csv", "# SYNTHETIC test prices\n"+PricesHeader+"\nanthropic,m,3,0.3,15,3.75\n")
	if _, r, _ := LoadPrices(marked); len(r) == 0 {
		t.Fatal("a SYNTHETIC comment must trigger the banner")
	}
	real := writeFile(t, "my-prices.csv", "# from the official pricing pages on 2026-11-20\n"+PricesHeader+"\nanthropic,m,3,0.3,15,3.75\n")
	if p, r, err := LoadPrices(real); err != nil || len(r) != 0 || len(p) != 1 {
		t.Fatalf("real prices must not trigger the banner: %v %v %v", p, r, err)
	}
}

func TestPlaceholderBannerIsPrintedLoudlyBeforeTheVerdict(t *testing.T) {
	res := Compute(nil, DefaultParams())
	res.Params.PlaceholderReasons = []string{"the price file is named \"analyze-prices.template.csv\""}
	var out bytes.Buffer
	Render(&out, res, Extras{})
	text := out.String()
	b, v := strings.Index(text, "PLACEHOLDER PRICES: results are not meaningful."), strings.Index(text, "=== VERDICT")
	if b < 0 || v < 0 || b > v {
		t.Fatalf("banner must precede the verdict:\n%s", text)
	}
	var js bytes.Buffer
	if err := JSON(&js, res, Extras{}); err != nil || !strings.Contains(js.String(), "analyze-prices.template.csv") {
		t.Fatalf("JSON must carry the placeholder reasons: %v", err)
	}
}

func TestCalibrationWarningAppearsWhenP95ErrorExceedsTwentyPercent(t *testing.T) {
	res := Compute(nil, DefaultParams())
	res.Params.Coeffs.Calibrated = true
	res.Calibration = ErrorStats{Method: "leave-one-session-out", N: 50, MedianRelErr: 0.05, P95RelErr: 0.25}
	var out bytes.Buffer
	Render(&out, res, Extras{})
	if !strings.Contains(out.String(), "CALIBRATION WARNING") || !strings.Contains(out.String(), "25.0%") {
		t.Fatalf("expected a calibration warning:\n%s", out.String())
	}
	res.Calibration.P95RelErr = 0.15
	out.Reset()
	Render(&out, res, Extras{})
	if strings.Contains(out.String(), "CALIBRATION WARNING") {
		t.Fatal("no warning at 15%")
	}
}

func TestReportAlwaysStatesThatTheDevelopmentCalibrationWasSynthetic(t *testing.T) {
	var out bytes.Buffer
	Render(&out, Compute(nil, DefaultParams()), Extras{})
	for _, want := range []string{"6 SYNTHETIC sessions", "Real recordings will differ", "measured on THESE recordings", "Error responses and retries are invisible"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("limits must say %q", want)
		}
	}
}
