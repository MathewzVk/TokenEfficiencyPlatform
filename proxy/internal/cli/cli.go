// Package cli implements the offline subcommands: `analyze`, `captures list|delete|synth`.
// It contains no network code and does not import the ground-truth package: the optional count_tokens client is injected
// by main only, and this package calls it solely when --ground-truth=count-tokens is passed AND the user types "send"
// after being shown exactly what would be sent (enforced by tests with a spy).
package cli

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"tep-proxy/internal/analyze"
	"tep-proxy/internal/capture"
	"tep-proxy/internal/synth"
)

// Deps are the pieces main injects.
type Deps struct {
	Getenv func(string) string
	// NewGroundTruth builds the count_tokens client. It is nil-safe: it is only called after the flag and confirmation.
	NewGroundTruth      func(apiKey string) analyze.GroundTruth
	GroundTruthEndpoint string
}

func Run(args []string, d Deps, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: tep-proxy analyze|captures ...")
		return 2
	}
	var err error
	switch args[0] {
	case "analyze":
		err = runAnalyze(args[1:], d, stdin, stdout)
	case "captures":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: tep-proxy captures list|delete|synth --dir DIR")
			return 2
		}
		switch args[1] {
		case "list":
			err = runList(args[2:], stdout)
		case "delete":
			err = runDelete(args[2:], stdin, stdout)
		case "synth":
			err = runSynth(args[2:], stdout)
		default:
			err = fmt.Errorf("unknown captures command %q (list | delete | synth)", args[1])
		}
	default:
		err = fmt.Errorf("unknown command %q", args[0])
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func runAnalyze(args []string, d Deps, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "directory of recordings (required)")
	prices := fs.String("prices", "", "price CSV (provider,model,input,cached read,output,cache write per Mtok)")
	minLines := fs.Int("min-lines", 200, "a tool_result block is above threshold with at least this many lines ...")
	minBytes := fs.Int("min-bytes", 8192, "... and at least this many bytes")
	asJSON := fs.Bool("json", false, "machine-readable output")
	gt := fs.String("ground-truth", "", `"count-tokens": ask Anthropic's token counting endpoint for exact counts (opt-in, sends request content)`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return fmt.Errorf("--dir is required")
	}
	recs, skipped, err := analyze.Load(*dir)
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		return fmt.Errorf("no recordings found in %s", *dir)
	}
	sessions := analyze.GroupSessions(recs)
	var flat []analyze.Sample
	for _, s := range analyze.Samples(sessions) {
		flat = append(flat, s...)
	}
	params := analyze.DefaultParams()
	params.MinLines, params.MinBytes = *minLines, *minBytes
	params.Coeffs = analyze.Fit(flat)
	if *prices != "" {
		if params.Prices, params.PlaceholderReasons, err = analyze.LoadPrices(*prices); err != nil {
			return err
		}
	}
	res := analyze.Compute(sessions, params)
	ex := analyze.Extras{Skipped: skipped, Dir: *dir}

	if *gt != "" {
		if *gt != "count-tokens" {
			return fmt.Errorf(`--ground-truth only supports "count-tokens"`)
		}
		stats, err := groundTruth(recs, params.Coeffs, d, stdin, out)
		if err != nil {
			return err
		}
		ex.GroundTruth = stats
	}
	if *asJSON {
		return analyze.JSON(out, res, ex)
	}
	analyze.Render(out, res, ex)
	return nil
}

// groundTruth shows exactly what would be sent, asks for confirmation, and only then calls the injected client.
func groundTruth(recs []*analyze.Recording, coeffs analyze.Coeffs, d Deps, stdin io.Reader, out io.Writer) (*analyze.GTStats, error) {
	key := d.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		return nil, fmt.Errorf("--ground-truth needs ANTHROPIC_API_KEY in the environment (it is never accepted as a flag)")
	}
	if d.NewGroundTruth == nil {
		return nil, fmt.Errorf("ground truth is not available in this build")
	}
	plan := analyze.PlanGroundTruth(recs)
	if plan.Requests == 0 {
		return nil, fmt.Errorf("no Anthropic recordings to count (%d skipped)", plan.Skipped)
	}
	fmt.Fprintln(out, "GROUND TRUTH: the following will be SENT to Anthropic.")
	fmt.Fprintf(out, "  destination : %s\n", d.GroundTruthEndpoint)
	fmt.Fprintln(out, "  headers     : content-type, anthropic-version, x-api-key (the value of ANTHROPIC_API_KEY; not printed)")
	fmt.Fprintf(out, "  requests    : %d (one per recorded Anthropic request), %d KB in total\n", plan.Requests, plan.TotalBytes/1024)
	fmt.Fprintf(out, "  fields sent : %s (from each recorded request; max_tokens, stream and the rest are dropped)\n", strings.Join(analyze.GTFields, ", "))
	fmt.Fprintln(out, "  CONTENT     : the full prompts, system prompts, tool definitions and tool outputs of your recorded sessions (source code, secrets that redaction missed).")
	fmt.Fprintf(out, "  not sent    : %d non-Anthropic or unusable recording(s)\n", plan.Skipped)
	fmt.Fprintln(out, "  rate limit  : calls are spaced >= 100 ms apart; the endpoint is free but has per-tier requests-per-minute limits (docs: platform.claude.com token counting)")
	fmt.Fprint(out, `Type "send" to continue, anything else aborts and nothing is sent: `)
	line, _ := bufio.NewReader(stdin).ReadString('\n')
	if strings.TrimSpace(line) != "send" {
		return nil, fmt.Errorf("aborted: nothing was sent")
	}
	return analyze.ApplyGroundTruth(context.Background(), d.NewGroundTruth(key), plan, coeffs), nil
}

func listCaptureFiles(dir string) ([]string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	err = filepath.Walk(abs, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		if rel, _ := filepath.Rel(abs, p); capture.IsCaptureFile(rel) {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func runList(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("captures list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "directory of recordings (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return fmt.Errorf("--dir is required")
	}
	files, err := listCaptureFiles(*dir)
	if err != nil {
		return err
	}
	recs, skipped, err := analyze.Load(*dir)
	if err != nil {
		return err
	}
	var total int64
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil {
			total += fi.Size()
		}
	}
	fmt.Fprintf(out, "%d recording file(s), %.1f MB, in %s\n", len(files), float64(total)/(1<<20), *dir)
	fmt.Fprintf(out, "%-12s %5s %-20s %-20s %9s  %s\n", "session", "reqs", "first", "last", "size", "provider/model")
	redactReq, redactResp := 0, 0
	for _, s := range analyze.GroupSessions(recs) {
		var size int64
		for _, r := range s.Recs {
			if fi, err := os.Stat(r.File); err == nil {
				size += fi.Size()
			}
			redactReq += r.Rec.Redactions.Request
			redactResp += r.Rec.Redactions.Response
		}
		first, last := s.Recs[0].At, s.Recs[len(s.Recs)-1].At
		fmt.Fprintf(out, "%-12s %5d %-20s %-20s %7.1fKB  %s/%s\n", s.ID, len(s.Recs), first.Format("2006-01-02 15:04:05"),
			last.Format("2006-01-02 15:04:05"), float64(size)/1024, s.Recs[0].Req.Provider, s.Recs[0].Req.Model)
	}
	fmt.Fprintf(out, "redactions applied at capture time: %d in requests, %d in responses (best-effort; recordings are still sensitive)\n", redactReq, redactResp)
	if len(skipped) > 0 {
		fmt.Fprintf(out, "%d file(s) could not be parsed:\n", len(skipped))
		for _, s := range skipped {
			fmt.Fprintln(out, "  -", s)
		}
	}
	return nil
}

func parseAge(s string) (time.Duration, error) {
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid --older-than %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

func runDelete(args []string, stdin io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("captures delete", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "directory of recordings (required)")
	session := fs.String("session", "", "delete one session by id (see `captures list`)")
	older := fs.String("older-than", "", "delete recordings older than this (e.g. 7d, 36h)")
	all := fs.Bool("all", false, "delete every recording")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return fmt.Errorf("--dir is required")
	}
	chosen := 0
	for _, set := range []bool{*session != "", *older != "", *all} {
		if set {
			chosen++
		}
	}
	if chosen != 1 {
		return fmt.Errorf("choose exactly one of --session, --older-than, --all")
	}
	var targets []string
	switch {
	case *all:
		files, err := listCaptureFiles(*dir)
		if err != nil {
			return err
		}
		targets = files
	case *older != "":
		age, err := parseAge(*older)
		if err != nil {
			return err
		}
		files, err := listCaptureFiles(*dir)
		if err != nil {
			return err
		}
		cutoff := time.Now().Add(-age)
		for _, f := range files {
			prefix := strings.SplitN(filepath.Base(f), "-", 2)[0]
			if ms, err := strconv.ParseInt(prefix, 10, 64); err == nil && time.UnixMilli(ms).Before(cutoff) {
				targets = append(targets, f)
			}
		}
	default:
		recs, _, err := analyze.Load(*dir)
		if err != nil {
			return err
		}
		for _, s := range analyze.GroupSessions(recs) {
			if s.ID == *session {
				for _, r := range s.Recs {
					targets = append(targets, r.File)
				}
			}
		}
		if len(targets) == 0 {
			return fmt.Errorf("no session with id %q", *session)
		}
	}
	if len(targets) == 0 {
		fmt.Fprintln(out, "nothing to delete")
		return nil
	}
	fmt.Fprintf(out, "%d recording file(s) will be deleted from %s. (On SSDs and journaling file systems deletion does not guarantee the data is unrecoverable.)\n", len(targets), *dir)
	if !*yes {
		fmt.Fprint(out, `Type "delete" to continue: `)
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		if strings.TrimSpace(line) != "delete" {
			return fmt.Errorf("aborted: nothing was deleted")
		}
	}
	n, err := capture.DeleteFiles(*dir, targets)
	fmt.Fprintf(out, "deleted %d file(s)\n", n)
	return err
}

func runSynth(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("captures synth", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "directory to write SYNTHETIC sessions into (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return fmt.Errorf("--dir is required")
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	n, err := synth.Generate(*dir, synth.DefaultOptions())
	fmt.Fprintf(out, "wrote %d SYNTHETIC recordings to %s (fake data, for demos and tests only)\n", n, *dir)
	return err
}
