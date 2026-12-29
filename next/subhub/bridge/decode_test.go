package bridge

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
)

type flushWriter interface {
	io.WriteCloser
	Flush() error
}

// The headers must be usable before the first byte of the body, and every event as soon as it was sent.
func TestStreamedEncodingsAreDecodedAsTheyArrive(t *testing.T) {
	for name, tc := range map[string]struct {
		encoding string
		open     func(io.Writer) flushWriter
	}{
		"br":          {"BR", func(w io.Writer) flushWriter { return brotli.NewWriter(w) }},
		"zlib":        {"deflate", func(w io.Writer) flushWriter { return zlib.NewWriter(w) }},
		"raw deflate": {" deflate", func(w io.Writer) flushWriter { z, _ := flate.NewWriter(w, 5); return z }},
	} {
		t.Run(name, func(t *testing.T) {
			src, w := io.Pipe()
			meta := httpResponseMeta{Status: 200, Headers: [][2]string{{"Content-Encoding", tc.encoding}, {"Content-Length", "9"}, {"X-Kept", "1"}}}
			resp, err := buildUpstreamResponse(&http.Request{}, meta, src, func() {}, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.Header) != 1 || resp.ContentLength != -1 || !resp.Uncompressed {
				t.Errorf("headers = %v, length %d, uncompressed %v", resp.Header, resp.ContentLength, resp.Uncompressed)
			}
			enc := tc.open(w)
			next := make(chan string)
			defer close(next)
			go func() {
				for event := range next {
					_, _ = io.WriteString(enc, event)
					_ = enc.Flush()
				}
			}()
			for _, event := range []string{"data: 1\n\n", "data: 2\n\n"} {
				next <- event
				got := make([]byte, len(event))
				if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != event {
					t.Fatalf("read %q, %v", got, err)
				}
			}
			_ = resp.Body.Close()
			if _, err := w.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
				t.Errorf("the source is still open: %v", err)
			}
		})
	}
}

func TestEncodedBodyStaysAsItIsWithoutDecoding(t *testing.T) {
	meta := httpResponseMeta{Status: 200, Headers: [][2]string{{"Content-Encoding", "br"}}}
	resp, err := buildUpstreamResponse(&http.Request{}, meta, io.NopCloser(strings.NewReader("raw")), func() {}, false)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(resp.Body); string(body) != "raw" || resp.Header.Get("Content-Encoding") != "br" {
		t.Errorf("body %q, headers %v", body, resp.Header)
	}
}

func TestEmptyDeflateBody(t *testing.T) {
	meta := httpResponseMeta{Status: 204, Headers: [][2]string{{"Content-Encoding", "deflate"}}}
	resp, err := buildUpstreamResponse(&http.Request{}, meta, io.NopCloser(bytes.NewReader(nil)), func() {}, true)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(resp.Body); len(body) != 0 || err != nil {
		t.Errorf("body %q, %v", body, err)
	}
}

// A line longer than the scanner takes ends the logging, not the reading: a helper whose stderr pipe is full hangs.
func TestStderrIsDrainedBehindAnOversizedLine(t *testing.T) {
	r, w := io.Pipe()
	s := &supervisor{log: slog.New(slog.DiscardHandler), name: "helper"}
	var done sync.WaitGroup
	done.Add(1)
	tail := s.startStderrReader(r, &done)
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(w, "first\n"+strings.Repeat("x", 80<<10)+"\n"+strings.Repeat("later\n", 20<<10))
		_ = w.Close()
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper blocks on its stderr")
	}
	done.Wait()
	if !strings.HasPrefix(tail.text(), "first") {
		t.Errorf("tail = %.40q", tail.text())
	}
}
