package proxy

import (
	"compress/gzip"
	"io"
	"strconv"
	"sync"
	"time"
)

// tee wraps a response body. Read returns the provider's bytes untouched; a copy of each chunk is handed to a
// bounded channel with a non-blocking send, so a slow parser can never delay or block the client's stream.
type tee struct {
	src io.ReadCloser
	ch  chan []byte

	mu       sync.Mutex
	closed   bool
	overflow bool
	clean    bool
	first    time.Time
	end      time.Time
	done     chan struct{}
}

func newTee(src io.ReadCloser) *tee {
	return &tee{src: src, ch: make(chan []byte, 1024), done: make(chan struct{})}
}

func (t *tee) Read(p []byte) (int, error) {
	n, err := t.src.Read(p)
	if n > 0 {
		cp := make([]byte, n)
		copy(cp, p[:n])
		t.mu.Lock()
		if t.first.IsZero() {
			t.first = time.Now()
		}
		if !t.closed {
			select {
			case t.ch <- cp:
			default:
				t.overflow = true
			}
		}
		t.mu.Unlock()
	}
	if err != nil {
		t.finish(err == io.EOF)
	}
	return n, err
}

func (t *tee) Close() error {
	t.finish(false)
	return t.src.Close()
}

func (t *tee) finish(clean bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed, t.clean, t.end = true, clean, time.Now()
	close(t.ch)
	close(t.done)
}

// wait blocks until the body ended and reports when, and whether it ended with a clean EOF.
func (t *tee) wait() (time.Time, bool) {
	<-t.done
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.end, t.clean
}

func (t *tee) overflowed() bool { t.mu.Lock(); defer t.mu.Unlock(); return t.overflow }
func (t *tee) firstByte() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.first
}

type chanReader struct {
	ch  chan []byte
	buf []byte
}

func (c *chanReader) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		b, ok := <-c.ch
		if !ok {
			return 0, io.EOF
		}
		c.buf = b
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func newGzip(r io.Reader) (io.Reader, error) { return gzip.NewReader(r) }

// captureBuf keeps the first captureLimit bytes of the request body in memory only (used for the model name
// when the response does not carry it). It is never written to disk or logged.
type captureBuf struct{ b []byte }

func (c *captureBuf) Write(p []byte) (int, error) {
	if room := captureLimit - len(c.b); room > 0 {
		if len(p) > room {
			c.b = append(c.b, p[:room]...)
		} else {
			c.b = append(c.b, p...)
		}
	}
	return len(p), nil
}

func (c *captureBuf) bytes() []byte { return c.b }

type teeReadCloser struct {
	io.Reader
	c io.Closer
}

func (t *teeReadCloser) Close() error { return t.c.Close() }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// limitedBuf collects up to max bytes and notes if more was written.
type limitedBuf struct {
	buf       []byte
	max       int
	truncated bool
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	if room := l.max - len(l.buf); room >= len(p) {
		l.buf = append(l.buf, p...)
	} else {
		if room > 0 {
			l.buf = append(l.buf, p[:room]...)
		}
		l.truncated = true
	}
	return len(p), nil
}
