package capture

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func open(t *testing.T, o Options) *Writer {
	t.Helper()
	o.Log = quiet()
	if o.Dir == "" {
		o.Dir = filepath.Join(t.TempDir(), "rec")
	}
	w, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func readAll(t *testing.T, dir string) []Record {
	t.Helper()
	var out []Record
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		rel, _ := filepath.Rel(dir, p)
		if err == nil && !fi.IsDir() && IsCaptureFile(rel) {
			b, _ := os.ReadFile(p)
			var r Record
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatalf("%s is not valid JSON: %v", rel, err)
			}
			out = append(out, r)
		}
		return nil
	})
	return out
}

func TestHeadersAreAllowlistedAndSecretsNeverKept(t *testing.T) {
	in := map[string][]string{
		"Authorization": {"Bearer sk-secret-1234567890123456789"}, "X-Api-Key": {"sk-ant-secret-1234567890123456"},
		"Cookie": {"session=abc"}, "Content-Type": {"application/json"}, "Anthropic-Version": {"2023-06-01"},
		"User-Agent": {"claude-cli/1.0"}, "X-Custom-Token": {"zzz"}, "Proxy-Authorization": {"Basic abc"},
	}
	got := FilterRequestHeaders(in)
	for k := range got {
		switch k {
		case "content-type", "anthropic-version", "user-agent":
		default:
			t.Fatalf("header %q must not be recorded", k)
		}
	}
	if len(got) != 3 {
		t.Fatalf("got %v", got)
	}
	resp := FilterResponseHeaders(map[string][]string{"Set-Cookie": {"a=b"}, "Content-Type": {"x"}, "Request-Id": {"r1"}, "X-Ratelimit-Foo": {"1"}})
	if len(resp) != 2 || resp["request-id"] != "r1" {
		t.Fatalf("got %v", resp)
	}
}

func TestRedactionCoversCommonSecretFormatsAndKeepsJSONValid(t *testing.T) {
	secrets := []string{
		"sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123", "sk-proj-abcdefghijklmnopqrstuvwxyz012345", "AKIAABCDEFGHIJKLMNOP",
		"ghp_abcdefghijklmnopqrstuvwxyz0123456789", "xoxb-1234567890-abcdefghij", "AIzaSyA-abcdefghijklmnopqrstuvwxyz01234",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmnop", "Bearer abcdefghijklmnopqrstuvwxyz0123456789",
		"-----BEGIN RSA PRIVATE KEY-----\\nMIIEabc\\n-----END RSA PRIVATE KEY-----",
	}
	doc := `{"text":"` + strings.Join(secrets, " and ") + ` plain text stays"}`
	out, n := Redact(doc)
	if n != len(secrets) {
		t.Fatalf("expected %d redactions, got %d: %s", len(secrets), n, out)
	}
	for _, s := range secrets {
		if strings.Contains(out, s[:12]) {
			t.Fatalf("secret %q survived: %s", s[:12], out)
		}
	}
	if !json.Valid([]byte(out)) || !strings.Contains(out, "plain text stays") {
		t.Fatalf("redacted output must stay valid JSON and keep ordinary text: %s", out)
	}
	if _, n := Redact("nothing secret here, sk-short"); n != 0 {
		t.Fatal("false positive")
	}
}

func TestWriterWritesLayoutRedactsRequestsAndResponsesAndCountsMatches(t *testing.T) {
	w := open(t, Options{Redact: true})
	rec := Record{Provider: "anthropic", Method: "POST", Path: "/v1/messages", Status: 200,
		RequestHeaders: map[string]string{"content-type": "application/json"}, CapturedAt: time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)}
	rec.SetBodies([]byte(`{"k":"sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123"}`), []byte(`{"echo":"AKIAABCDEFGHIJKLMNOP"}`))
	if !w.Submit(rec) {
		t.Fatal("submit failed")
	}
	w.Close()

	files, _ := filepath.Glob(filepath.Join(w.Dir(), "20250304", "*.json"))
	if len(files) != 1 || !IsCaptureFile("20250304/"+filepath.Base(files[0])) {
		t.Fatalf("expected one file under <dir>/20250304/, got %v", files)
	}
	recs := readAll(t, w.Dir())
	r := recs[0]
	if r.Format != FormatVersion || r.ID == "" || r.Redactions.Request != 1 || r.Redactions.Response != 1 {
		t.Fatalf("record metadata wrong: %+v", r)
	}
	if strings.Contains(r.RequestBody, "sk-ant") || strings.Contains(r.ResponseBody, "AKIA") {
		t.Fatalf("secrets stored: %q %q", r.RequestBody, r.ResponseBody)
	}
	if _, err := os.Stat(filepath.Join(w.Dir(), "CAPTURE_README.txt")); err != nil {
		t.Fatal("warning README missing")
	}
}

func TestRedactionCanBeDisabled(t *testing.T) {
	w := open(t, Options{Redact: false})
	rec := Record{Provider: "openai", Path: "/v1/chat/completions", Status: 200}
	rec.SetBodies([]byte(`{"k":"AKIAABCDEFGHIJKLMNOP"}`), nil)
	w.Submit(rec)
	w.Close()
	if r := readAll(t, w.Dir())[0]; !strings.Contains(r.RequestBody, "AKIA") || r.Redactions.Request != 0 {
		t.Fatalf("redaction must be off: %+v", r)
	}
}

func TestDirectoryAndFilePermissionsArePrivateOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission bits")
	}
	w := open(t, Options{})
	rec := Record{Provider: "openai", Path: "/v1/responses", Status: 200}
	rec.SetBodies([]byte(`{}`), nil)
	w.Submit(rec)
	w.Close()
	if fi, _ := os.Stat(w.Dir()); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode().Perm())
	}
	_ = filepath.Walk(w.Dir(), func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() && p != w.Dir() && fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("day dir %s is group/world accessible: %v", p, fi.Mode().Perm())
		}
		if err == nil && !fi.IsDir() && fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("file %s is group/world accessible: %v", p, fi.Mode().Perm())
		}
		return nil
	})
}

func TestRefusesToCaptureInsideAGitRepositoryUnlessAllowed(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(repo, "sub", "rec")
	if _, err := Open(Options{Dir: dir, Log: quiet()}); err == nil || !strings.Contains(err.Error(), "git repository") {
		t.Fatalf("expected a refusal, got %v", err)
	}
	w, err := Open(Options{Dir: dir, AllowInRepo: true, Log: quiet()})
	if err != nil {
		t.Fatalf("explicit override must work: %v", err)
	}
	w.Close()
}

func TestDiskCapStopsCapturingAndNeverDeletes(t *testing.T) {
	w := open(t, Options{MaxBytes: 3000})
	var written int
	for i := 0; i < 20; i++ {
		rec := Record{Provider: "openai", Path: "/v1/responses", Status: 200, CapturedAt: time.Date(2025, 1, 1, 0, 0, i, 0, time.UTC)}
		rec.SetBodies([]byte(`{"pad":"`+strings.Repeat("x", 600)+`"}`), nil)
		w.Submit(rec)
	}
	w.Close()
	written = len(readAll(t, w.Dir()))
	if written == 0 || written >= 20 {
		t.Fatalf("cap should stop capturing part-way: wrote %d of 20", written)
	}
	if w.Dropped.Load() == 0 {
		t.Fatal("dropped records must be counted")
	}
	// reopening with a tiny cap: existing recordings are untouched (nothing is ever deleted automatically)
	w2 := open(t, Options{Dir: w.Dir(), MaxBytes: 1})
	w2.Close()
	if got := len(readAll(t, w.Dir())); got != written {
		t.Fatalf("existing recordings must not be deleted: %d -> %d", written, got)
	}
}

func TestSubmitNeverBlocksWhenTheQueueIsFull(t *testing.T) {
	w := &Writer{ch: make(chan Record, 1)} // no worker draining the queue
	start := time.Now()
	for i := 0; i < 100; i++ {
		w.Submit(Record{})
	}
	if time.Since(start) > 200*time.Millisecond || w.Dropped.Load() != 99 {
		t.Fatalf("Submit blocked or miscounted: dropped=%d", w.Dropped.Load())
	}
}

func TestDeleteFilesOnlyRemovesRecordingsInsideTheDirectory(t *testing.T) {
	w := open(t, Options{})
	rec := Record{Provider: "openai", Path: "/v1/responses", Status: 200, CapturedAt: time.Date(2025, 2, 2, 0, 0, 0, 0, time.UTC)}
	rec.SetBodies([]byte(`{}`), nil)
	w.Submit(rec)
	w.Close()
	files, _ := filepath.Glob(filepath.Join(w.Dir(), "*", "*.json"))
	outside := filepath.Join(t.TempDir(), "20250101", "1-abcdefabcdef.json")
	_ = os.MkdirAll(filepath.Dir(outside), 0o700)
	_ = os.WriteFile(outside, []byte("{}"), 0o600)
	if _, err := DeleteFiles(w.Dir(), []string{outside}); err == nil {
		t.Fatal("a file outside the directory must be refused")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("the outside file must still exist")
	}
	readme := filepath.Join(w.Dir(), "CAPTURE_README.txt")
	if _, err := DeleteFiles(w.Dir(), []string{readme}); err == nil {
		t.Fatal("non-recording files must be refused")
	}
	if n, err := DeleteFiles(w.Dir(), files); err != nil || n != 1 {
		t.Fatalf("delete failed: %d %v", n, err)
	}
	if _, err := os.Stat(filepath.Dir(files[0])); !os.IsNotExist(err) {
		t.Fatal("the empty day directory should be removed")
	}
}

func TestNonUTF8BodiesAreStoredAsBase64(t *testing.T) {
	var r Record
	r.SetBodies([]byte{0xff, 0xfe, 0x00}, []byte("ok"))
	if r.RequestBodyB64 == "" || r.RequestBody != "" || r.ResponseBody != "ok" {
		t.Fatalf("%+v", r)
	}
}

func TestWindowsACLCheckRejectsBroadGroups(t *testing.T) {
	good := `C:\rec NT AUTHORITY\SYSTEM:(OI)(CI)(F)
       DESKTOP\me:(OI)(CI)(F)`
	bad := good + "\n       BUILTIN\\Users:(OI)(CI)(R)"
	if !aclLooksPrivate(good) || aclLooksPrivate(bad) || aclLooksPrivate("Everyone:(F)") {
		t.Fatal("ACL check wrong")
	}
}
