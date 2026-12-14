package analyze

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"tep-proxy/internal/capture"
	"tep-proxy/internal/usage"
)

// Recording is a loaded capture file with its parsed request and the usage the provider reported.
type Recording struct {
	File    string
	Rec     capture.Record
	Req     *Request
	ReqBody []byte
	Usage   usage.Result
	UsageOK bool // the provider reported complete usage (otherwise the request is excluded from token/cost maths)
	At      time.Time
}

// Load reads every recording under dir. Files that cannot be parsed are returned in skipped with the reason.
func Load(dir string) (recs []*Recording, skipped []string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, err
	}
	werr := filepath.Walk(abs, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(abs, path)
		if !capture.IsCaptureFile(rel) {
			return nil
		}
		r, perr := loadOne(path)
		if perr != nil {
			skipped = append(skipped, fmt.Sprintf("%s: %v", rel, perr))
			return nil
		}
		recs = append(recs, r)
		return nil
	})
	if werr != nil {
		return nil, nil, werr
	}
	sort.SliceStable(recs, func(i, j int) bool {
		if !recs[i].At.Equal(recs[j].At) {
			return recs[i].At.Before(recs[j].At)
		}
		return recs[i].File < recs[j].File
	})
	return recs, skipped, nil
}

func decodeBody(text, b64 string) ([]byte, error) {
	if b64 != "" {
		return base64.StdEncoding.DecodeString(b64)
	}
	return []byte(text), nil
}

func loadOne(path string) (*Recording, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rec capture.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("not a recording: %w", err)
	}
	if rec.Format != capture.FormatVersion {
		return nil, fmt.Errorf("unsupported recording format %d", rec.Format)
	}
	reqBody, err := decodeBody(rec.RequestBody, rec.RequestBodyB64)
	if err != nil {
		return nil, err
	}
	if rec.RequestTruncated {
		return nil, fmt.Errorf("request body was truncated at capture time")
	}
	req, err := ParseRequest(rec.Path, reqBody)
	if err != nil {
		return nil, err
	}
	r := &Recording{File: path, Rec: rec, Req: req, ReqBody: reqBody, At: rec.CapturedAt}
	respBody, err := decodeBody(rec.ResponseBody, rec.ResponseBodyB64)
	if err == nil && len(respBody) > 0 && !rec.ResponseTruncated {
		p := usage.OpenAI
		if req.Provider == "anthropic" {
			p = usage.Anthropic
		}
		if rec.Stream || strings.Contains(strings.ToLower(rec.ResponseHeaders["content-type"]), "event-stream") {
			r.Usage = usage.ParseSSE(p, strings.NewReader(string(respBody)))
		} else {
			r.Usage = usage.ParseJSON(p, strings.NewReader(string(respBody)))
		}
		r.UsageOK = r.Usage.Complete && r.Usage.Input > 0
	}
	return r, nil
}

// Session is a conversation: requests sharing the same tools, system prompt and first message, in capture order.
type Session struct {
	ID   string
	Recs []*Recording
}

func sessionKey(r *Request) string {
	h := sha256.New()
	h.Write([]byte(r.Provider + "/" + r.API))
	for _, it := range r.Items {
		h.Write([]byte(it.Hash))
		if it.Cat != CatTools && it.Cat != CatSystem {
			break // the first message ends the identity of the conversation
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:10]
}

// GroupSessions groups recordings into conversations (a heuristic: see the known limits in the report).
func GroupSessions(recs []*Recording) []*Session {
	by := map[string]*Session{}
	var order []string
	for _, r := range recs {
		k := sessionKey(r.Req)
		s, ok := by[k]
		if !ok {
			s = &Session{ID: k}
			by[k] = s
			order = append(order, k)
		}
		s.Recs = append(s.Recs, r)
	}
	out := make([]*Session, 0, len(order))
	for _, k := range order {
		out = append(out, by[k])
	}
	return out
}

// CommonPrefix returns how many leading items of b are identical to a. Items before it are "repeated" history.
func CommonPrefix(a, b []Item) int {
	n := 0
	for n < len(a) && n < len(b) && a[n].Hash == b[n].Hash {
		n++
	}
	return n
}

func charsByCategory(r *Request) map[Category]float64 {
	m := map[Category]float64{}
	for _, it := range r.Items {
		m[it.Cat] += float64(it.Chars)
	}
	return m
}

// Samples returns, per session, the calibration samples (requests with complete reported usage).
func Samples(sessions []*Session) [][]Sample {
	var out [][]Sample
	for _, s := range sessions {
		var ss []Sample
		for _, r := range s.Recs {
			if r.UsageOK {
				ss = append(ss, Sample{Chars: charsByCategory(r.Req), T: float64(r.Usage.Input)})
			}
		}
		if len(ss) > 0 {
			out = append(out, ss)
		}
	}
	return out
}
