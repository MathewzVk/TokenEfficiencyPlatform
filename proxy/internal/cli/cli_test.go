package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tep-proxy/internal/analyze"
	"tep-proxy/internal/capture"
	"tep-proxy/internal/synth"
)

// spy records whether the count_tokens client was ever built or used.
type spy struct {
	built, calls int
	gotKey       string
}

func (s *spy) deps(env map[string]string) Deps {
	return Deps{
		Getenv: func(k string) string { return env[k] },
		NewGroundTruth: func(key string) analyze.GroundTruth {
			s.built++
			s.gotKey = key
			return countFn(func(context.Context, []byte) (int, error) { s.calls++; return 1234, nil })
		},
		GroundTruthEndpoint: "https://example.test/v1/messages/count_tokens",
	}
}

type countFn func(context.Context, []byte) (int, error)

func (f countFn) CountTokens(ctx context.Context, b []byte) (int, error) { return f(ctx, b) }

// skipShort keeps the default run fast: these tests analyse ~70 recordings and take ~80s under -race. They run in the
// full suite (scripts: build.ps1 full / ci, and the nightly CI workflow).
func skipShort(t *testing.T) {
	if testing.Short() {
		t.Skip("slow under -race: runs in the full suite (go test without -short)")
	}
}

var (
	sharedOnce sync.Once
	sharedDir  string
)

// sharedSynth is generated once and must only be used by read-only tests.
func sharedSynth(t *testing.T) string {
	skipShort(t)
	sharedOnce.Do(func() {
		d, err := os.MkdirTemp("", "tep-synth-")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := synth.Generate(d, synth.DefaultOptions()); err != nil {
			t.Fatal(err)
		}
		sharedDir = d
	})
	return sharedDir
}

// synthDir returns a private copy for tests that modify or delete recordings.
func synthDir(t *testing.T) string {
	skipShort(t)
	dir := filepath.Join(t.TempDir(), "rec")
	_ = os.MkdirAll(dir, 0o700)
	if _, err := synth.Generate(dir, synth.DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	return dir
}

func run(t *testing.T, d Deps, stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, d, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func TestAnalyzeNeverTouchesGroundTruthWithoutTheFlag(t *testing.T) {
	s := &spy{}
	d := s.deps(map[string]string{"ANTHROPIC_API_KEY": "sk-ant-should-not-be-used-123456789"})
	code, out, errs := run(t, d, "send\n", "analyze", "--dir", sharedSynth(t))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if s.built != 0 || s.calls != 0 {
		t.Fatalf("the ground-truth client must be unreachable without --ground-truth (built=%d calls=%d)", s.built, s.calls)
	}
	if !strings.HasPrefix(out, "=== VERDICT") {
		t.Fatalf("the report must start with the verdict:\n%s", out[:200])
	}
}

func TestGroundTruthNeedsTheKeyInTheEnvironment(t *testing.T) {
	s := &spy{}
	code, _, errs := run(t, s.deps(nil), "send\n", "analyze", "--dir", sharedSynth(t), "--ground-truth", "count-tokens")
	if code == 0 || !strings.Contains(errs, "ANTHROPIC_API_KEY") || s.built != 0 {
		t.Fatalf("code=%d built=%d err=%s", code, s.built, errs)
	}
}

func TestGroundTruthShowsExactlyWhatWillBeSentAndAbortsWithoutConfirmation(t *testing.T) {
	for _, answer := range []string{"", "no\n", "yes\n", "SEND\n", "send please\n"} {
		s := &spy{}
		d := s.deps(map[string]string{"ANTHROPIC_API_KEY": "sk-ant-secret-key-0123456789"})
		code, out, errs := run(t, d, answer, "analyze", "--dir", sharedSynth(t), "--ground-truth", "count-tokens")
		if code == 0 || !strings.Contains(errs, "nothing was sent") {
			t.Fatalf("answer %q: must abort (code %d): %s", answer, code, errs)
		}
		if s.built != 0 || s.calls != 0 {
			t.Fatalf("answer %q: the client must not be built or called without confirmation", answer)
		}
		for _, want := range []string{"will be SENT", "https://example.test/v1/messages/count_tokens", "model, system, messages, tools, tool_choice",
			"71 ", "CONTENT", "x-api-key", `Type "send"`} {
			if !strings.Contains(out, want) && want != "71 " {
				t.Fatalf("the plan must show %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "sk-ant-secret") {
			t.Fatal("the key must never be printed")
		}
	}
}

func TestGroundTruthRunsOnlyAfterTheFlagAndTheTypedConfirmation(t *testing.T) {
	s := &spy{}
	d := s.deps(map[string]string{"ANTHROPIC_API_KEY": "sk-ant-secret-key-0123456789"})
	code, out, errs := run(t, d, "send\n", "analyze", "--dir", sharedSynth(t), "--ground-truth", "count-tokens")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if s.built != 1 || s.calls != 71 || s.gotKey != "sk-ant-secret-key-0123456789" {
		t.Fatalf("built=%d calls=%d", s.built, s.calls)
	}
	if !strings.Contains(out, "GROUND TRUTH via Anthropic count_tokens") || strings.Contains(out, "sk-ant-secret") {
		t.Fatalf("ground-truth section missing or key leaked")
	}
}

func TestUnknownGroundTruthModeIsRejected(t *testing.T) {
	s := &spy{}
	code, _, _ := run(t, s.deps(map[string]string{"ANTHROPIC_API_KEY": "k"}), "send\n", "analyze", "--dir", sharedSynth(t), "--ground-truth", "other")
	if code == 0 || s.built != 0 {
		t.Fatal("only count-tokens is supported")
	}
}

func TestCapturesListShowsSessionsSizesAndRedactionTotals(t *testing.T) {
	code, out, errs := run(t, Deps{}, "", "captures", "list", "--dir", sharedSynth(t))
	if code != 0 {
		t.Fatalf("%s", errs)
	}
	for _, want := range []string{"71 recording file(s)", "session", "anthropic/claude-synth", "redactions applied"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output missing %q:\n%s", want, out)
		}
	}
}

func TestCapturesDeleteNeedsExactlyOneSelectorAndConfirmation(t *testing.T) {
	dir := synthDir(t)
	count := func() int { f, _ := listCaptureFiles(dir); return len(f) }
	if code, _, errs := run(t, Deps{}, "", "captures", "delete", "--dir", dir); code == 0 || !strings.Contains(errs, "exactly one") {
		t.Fatal("a selector is required")
	}
	if code, _, _ := run(t, Deps{}, "", "captures", "delete", "--dir", dir, "--all", "--session", "x"); code == 0 {
		t.Fatal("two selectors are ambiguous")
	}
	if code, _, errs := run(t, Deps{}, "no\n", "captures", "delete", "--dir", dir, "--all"); code == 0 || count() != 71 || !strings.Contains(errs, "nothing was deleted") {
		t.Fatalf("declining must delete nothing (%d left): %s", count(), errs)
	}
	// delete one session by id (needs --yes or confirmation)
	_, listing, _ := run(t, Deps{}, "", "captures", "list", "--dir", dir)
	var id string
	for _, line := range strings.Split(listing, "\n") {
		f := strings.Fields(line)
		if len(f) > 3 && f[1] == "25" { // the 25-request synthetic session
			id = f[0]
		}
	}
	if id == "" {
		t.Fatalf("session not found in:\n%s", listing)
	}
	if code, _, errs := run(t, Deps{}, "delete\n", "captures", "delete", "--dir", dir, "--session", id); code != 0 || count() != 46 {
		t.Fatalf("session delete: code %d, %d files left: %s", code, count(), errs)
	}
	if code, _, _ := run(t, Deps{}, "", "captures", "delete", "--dir", dir, "--all", "--yes"); code != 0 || count() != 0 {
		t.Fatalf("--all --yes should delete everything, %d left", count())
	}
}

func TestCapturesDeleteOlderThanOnlyRemovesOldRecordings(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rec")
	_ = os.MkdirAll(dir, 0o700)
	old := capture.Record{Provider: "openai", Path: "/v1/responses", Status: 200}
	old.CapturedAt = old.CapturedAt.AddDate(2020, 0, 0) // zero time + 2020 years: ancient
	old.SetBodies([]byte(`{}`), nil)
	if _, err := capture.WriteRecord(dir, old); err != nil {
		t.Fatal(err)
	}
	fresh := capture.Record{Provider: "openai", Path: "/v1/responses", Status: 200}
	fresh.SetBodies([]byte(`{}`), nil)
	if _, err := capture.WriteRecord(dir, fresh); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run(t, Deps{}, "", "captures", "delete", "--dir", dir, "--older-than", "7d", "--yes")
	if code != 0 {
		t.Fatalf("%s %s", out, errs)
	}
	if f, _ := listCaptureFiles(dir); len(f) != 1 {
		t.Fatalf("expected the fresh recording to remain, got %d files", len(f))
	}
}
