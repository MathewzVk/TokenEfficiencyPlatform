// Package capture records requests and responses to a local directory for offline analysis (opt-in, off by default).
//
// Recordings contain source code, secrets and model output. Nothing here talks to the network: this package (and the
// analyze package) must never import an HTTP client (enforced by a test). Header handling is an allowlist, so
// Authorization, x-api-key and cookies are never written. Redaction of known secret formats is best-effort.
package capture

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	FormatVersion = 1
	// MaxResponseBytes caps a stored response body; larger bodies are truncated and flagged.
	MaxResponseBytes = 50 << 20
	readmeName       = "CAPTURE_README.txt"
)

// Record is one captured request/response pair (the JSON file layout).
type Record struct {
	Format     int       `json:"format"`
	ID         string    `json:"id"`
	CapturedAt time.Time `json:"captured_at"`
	Provider   string    `json:"provider"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`

	RequestHeaders     map[string]string `json:"request_headers"`
	RequestBody        string            `json:"request_body,omitempty"`
	RequestBodyB64     string            `json:"request_body_b64,omitempty"`
	RequestTruncated   bool              `json:"request_truncated,omitempty"`
	Status             int               `json:"status"`
	ResponseHeaders    map[string]string `json:"response_headers"`
	ResponseBody       string            `json:"response_body,omitempty"`
	ResponseBodyB64    string            `json:"response_body_b64,omitempty"`
	ResponseTruncated  bool              `json:"response_truncated,omitempty"`
	ResponseBodyAbsent string            `json:"response_body_absent,omitempty"` // why the body was not stored

	Stream    bool              `json:"stream"`
	LatencyMs int64             `json:"latency_ms"`
	User      string            `json:"user,omitempty"`
	Source    string            `json:"source,omitempty"`
	Tags      map[string]string `json:"tags,omitempty"`

	Redactions struct {
		Request  int `json:"request"`
		Response int `json:"response"`
	} `json:"redactions"`
}

var (
	requestHeaderAllow  = []string{"content-type", "anthropic-version", "anthropic-beta", "user-agent"}
	responseHeaderAllow = []string{"content-type", "request-id", "x-request-id"}
)

func filter(h map[string][]string, allow []string) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		lk := strings.ToLower(k)
		for _, a := range allow {
			if lk == a && len(v) > 0 {
				out[lk] = strings.Join(v, ", ")
			}
		}
	}
	return out
}

// FilterRequestHeaders keeps only allowlisted request headers. Authorization, x-api-key and cookies are never kept.
func FilterRequestHeaders(h map[string][]string) map[string]string {
	return filter(h, requestHeaderAllow)
}

// FilterResponseHeaders keeps only allowlisted response headers.
func FilterResponseHeaders(h map[string][]string) map[string]string {
	return filter(h, responseHeaderAllow)
}

// SetBodies stores request and response bodies as text (base64 when not valid UTF-8).
func (r *Record) SetBodies(req, resp []byte) {
	if utf8.Valid(req) {
		r.RequestBody = string(req)
	} else {
		r.RequestBodyB64 = base64.StdEncoding.EncodeToString(req)
	}
	if resp != nil {
		if utf8.Valid(resp) {
			r.ResponseBody = string(resp)
		} else {
			r.ResponseBodyB64 = base64.StdEncoding.EncodeToString(resp)
		}
	}
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var fileNameRe = regexp.MustCompile(`^\d{8}[/\\]\d+-[0-9a-f]{12}\.json$`)

// IsCaptureFile reports whether a path relative to the capture dir looks like a recording this package wrote.
func IsCaptureFile(rel string) bool { return fileNameRe.MatchString(rel) }

type Options struct {
	Dir         string
	MaxBytes    int64 // stop capturing (never delete) once the directory reaches this size; 0 = no cap
	Redact      bool
	AllowInRepo bool
	QueueSize   int
	Log         *slog.Logger
}

type Writer struct {
	o        Options
	dir      string
	ch       chan Record
	wg       sync.WaitGroup
	size     atomic.Int64
	stopped  atomic.Bool
	Written  atomic.Int64
	Dropped  atomic.Int64
	Redacted atomic.Int64
	seq      atomic.Int64
	done     chan struct{}
}

// Open validates and prepares the capture directory, then starts the background writer.
func Open(o Options) (*Writer, error) {
	if o.Dir == "" {
		return nil, errors.New("capture directory is empty")
	}
	abs, err := filepath.Abs(o.Dir)
	if err != nil {
		return nil, err
	}
	if insideGitRepo(abs) && !o.AllowInRepo {
		return nil, fmt.Errorf("refusing to capture into %s: it is inside a git repository (recordings contain source code and secrets). "+
			"Choose another directory or pass --capture-allow-in-repo", abs)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	if err := secureDir(abs); err != nil {
		return nil, fmt.Errorf("capture directory %s is not private: %w", abs, err)
	}
	if o.QueueSize <= 0 {
		o.QueueSize = 64
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	w := &Writer{o: o, dir: abs, ch: make(chan Record, o.QueueSize), done: make(chan struct{})}
	w.size.Store(dirSize(abs))
	_ = os.WriteFile(filepath.Join(abs, readmeName), []byte(readme), 0o600)
	w.wg.Add(1)
	go w.run()
	return w, nil
}

const readme = `These files are RECORDINGS of LLM requests and responses captured by tep-proxy (--capture).
They contain source code, file contents, possibly secrets, and model output. Keep them private, never commit or share them,
and delete them when you no longer need them:  tep-proxy captures delete --dir <this directory> --all
Redaction of well-known secret formats is best-effort and does not catch everything.
Only record your own sessions or data you have explicit permission to record.
`

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

func (w *Writer) Dir() string { return w.dir }

// Submit queues a record without ever blocking the caller. It returns false if the record was dropped.
func (w *Writer) Submit(r Record) bool {
	if w.stopped.Load() {
		w.Dropped.Add(1)
		return false
	}
	select {
	case w.ch <- r:
		return true
	default:
		w.Dropped.Add(1)
		return false
	}
}

// Close writes what is queued and stops the writer.
func (w *Writer) Close() {
	close(w.ch)
	w.wg.Wait()
}

func (w *Writer) run() {
	defer w.wg.Done()
	for r := range w.ch {
		if w.stopped.Load() {
			w.Dropped.Add(1)
			continue
		}
		if err := w.write(r); err != nil {
			w.o.Log.Warn("capture write failed", "err", err.Error())
			w.Dropped.Add(1)
		}
	}
}

func (w *Writer) write(r Record) error {
	r.Format = FormatVersion
	if r.ID == "" {
		r.ID = newID()
	}
	if r.CapturedAt.IsZero() {
		r.CapturedAt = time.Now().UTC()
	}
	if w.o.Redact {
		var n1, n2 int
		r.RequestBody, n1 = Redact(r.RequestBody)
		r.ResponseBody, n2 = Redact(r.ResponseBody)
		r.Redactions.Request += n1
		r.Redactions.Response += n2
		w.Redacted.Add(int64(n1 + n2))
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if w.o.MaxBytes > 0 && w.size.Load()+int64(len(data)) > w.o.MaxBytes {
		if w.stopped.CompareAndSwap(false, true) {
			w.o.Log.Warn("capture disk cap reached: capturing stopped (nothing is deleted). Delete recordings with "+
				"`tep-proxy captures delete` or raise --capture-max-mb", "cap_mb", w.o.MaxBytes>>20)
		}
		w.Dropped.Add(1)
		return nil
	}
	day := filepath.Join(w.dir, r.CapturedAt.Format("20060102"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		return err
	}
	name := fmt.Sprintf("%d-%s.json", r.CapturedAt.UnixMilli(), r.ID)
	tmp := filepath.Join(day, "."+name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(day, name)); err != nil {
		return err
	}
	w.size.Add(int64(len(data)))
	w.Written.Add(1)
	return nil
}

// WriteRecord writes one record synchronously (used by the synthetic-session generator and tests). Redaction is not
// applied here.
func WriteRecord(dir string, r Record) (string, error) {
	r.Format = FormatVersion
	if r.ID == "" {
		r.ID = newID()
	}
	if r.CapturedAt.IsZero() {
		r.CapturedAt = time.Now().UTC()
	}
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	day := filepath.Join(dir, r.CapturedAt.Format("20060102"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(day, fmt.Sprintf("%d-%s.json", r.CapturedAt.UnixMilli(), r.ID))
	return path, os.WriteFile(path, data, 0o600)
}

// DeleteFiles removes recordings by path. Only files inside dir that match the recording name pattern are removed;
// anything else is refused. Empty day directories are removed afterwards. Returns the number of files deleted.
func DeleteFiles(dir string, paths []string) (int, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range paths {
		rel, err := filepath.Rel(abs, p)
		if err != nil || strings.HasPrefix(rel, "..") || !IsCaptureFile(rel) {
			return n, fmt.Errorf("refusing to delete %s: not a recording inside %s", p, abs)
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return n, err
		}
		n++
		day := filepath.Dir(p)
		if entries, err := os.ReadDir(day); err == nil && len(entries) == 0 {
			_ = os.Remove(day)
		}
	}
	return n, nil
}
