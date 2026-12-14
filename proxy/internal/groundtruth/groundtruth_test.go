package groundtruth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCountTokensSendsTheDocumentedRequestAndParsesTheCount(t *testing.T) {
	var gotPath, gotKey, gotVersion, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotPath, gotKey, gotVersion, gotBody = r.URL.Path+" "+r.Method, r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"), string(b)
		_, _ = io.WriteString(w, `{"input_tokens":14}`)
	}))
	defer srv.Close()
	c := New("sk-ant-test-key")
	c.Endpoint = srv.URL + "/v1/messages/count_tokens"
	n, err := c.CountTokens(context.Background(), []byte(`{"model":"m"}`))
	if err != nil || n != 14 {
		t.Fatalf("%d %v", n, err)
	}
	if gotPath != "/v1/messages/count_tokens POST" || gotKey != "sk-ant-test-key" || gotVersion != APIVersion || gotBody != `{"model":"m"}` {
		t.Fatalf("%q %q %q %q", gotPath, gotKey, gotVersion, gotBody)
	}
}

func TestErrorsNeverContainTheKeyAndCallsAreSpaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":"server tools are not supported"}`)
	}))
	defer srv.Close()
	c := New("sk-ant-secret-key")
	c.Endpoint = srv.URL
	start := time.Now()
	for i := 0; i < 3; i++ {
		_, err := c.CountTokens(context.Background(), []byte(`{}`))
		if err == nil || strings.Contains(err.Error(), "sk-ant-secret-key") {
			t.Fatalf("error must exist and not leak the key: %v", err)
		}
	}
	if time.Since(start) < 2*minInterval {
		t.Fatalf("calls must be spaced by at least %v", minInterval)
	}
}
