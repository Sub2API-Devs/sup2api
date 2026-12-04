package main

// The upstream of the e2e suite's answerlines plugin
// (next/e2e/testplugins/answerlines): an API that answers in lines of JSON,
// a framing of its own that no protocol of the gateway speaks, so that the
// plugin has to write the answer.
//
//	{"text":"Hel"}                      a piece of the answer's text
//	{"done":true,"in":12,"out":7}       the end, with the tokens used
//	{"error":"overloaded"}              the upstream failed
//
// An injected status answers {"message": ...}. A control rule's text that
// starts with "@" makes the answer misbehave where a plugin writing answers
// must cope (linesScript).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
)

const formatLines = "lines"

// Scripts of POST /lines, the text of the key's control rule.
const (
	linesErrorFirst = "@error-first" // an error line and nothing else
	linesErrorLate  = "@error-late"  // a piece of text, then an error line
	linesCut        = "@cut"         // a piece of text, then the answer just ends
	linesHangFirst  = "@hang-first"  // the head, then nothing until the caller leaves
	linesHangLate   = "@hang-late"   // a piece of text, then nothing until the caller leaves
	linesFlood      = "@flood"       // linesFloodBytes of text, as fast as the caller takes them
)

// linesFloodBytes is the size of a flood, in pieces of linesFloodPiece.
const (
	linesFloodBytes = 32 << 20
	linesFloodPiece = 16 << 10
)

// linesProgress is how far the last flood got: what a test reads to see
// that a caller which is not reading holds the upstream up (GET /__lines).
type linesProgress struct {
	written  atomic.Int64
	finished atomic.Bool
}

func (s *server) registerLines(mux *http.ServeMux) {
	mux.HandleFunc("POST /lines", s.lines)
	mux.HandleFunc("GET /__lines", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"written": s.flood.written.Load(), "finished": s.flood.finished.Load()})
	})
}

func (s *server) lines(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &req)
	id, b, ok := s.begin(w, r, body, req.Model, req.Stream, nil, formatLines)
	if !ok {
		return
	}
	s.setStatus(id, 200)
	w.Header().Set("Content-Type", "application/x-lines")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	line := func(v map[string]any) bool {
		raw, _ := json.Marshal(v)
		if _, err := w.Write(append(raw, '\n')); err != nil {
			return false
		}
		if fl != nil {
			fl.Flush()
		}
		return true
	}
	hang := func() { <-r.Context().Done() }
	first := map[string]any{"text": "Hello "}
	switch b.text {
	case linesErrorFirst:
		line(map[string]any{"error": "overloaded"})
		return
	case linesErrorLate:
		_ = line(first) && line(map[string]any{"error": "overloaded"})
		return
	case linesCut:
		line(first)
		return
	case linesHangFirst:
		if fl != nil {
			fl.Flush()
		}
		hang()
		return
	case linesHangLate:
		line(first)
		hang()
		return
	case linesFlood:
		s.flood.written.Store(0)
		s.flood.finished.Store(false)
		piece := map[string]any{"text": strings.Repeat("x", linesFloodPiece)}
		for s.flood.written.Load() < linesFloodBytes {
			if !line(piece) {
				return
			}
			s.flood.written.Add(linesFloodPiece)
		}
		s.flood.finished.Store(true)
	default:
		for _, piece := range strings.SplitAfter(b.text, " ") {
			if !line(map[string]any{"text": piece}) || !sleep(r, b.chunkDelay) {
				return
			}
		}
	}
	line(map[string]any{"done": true, "in": b.usage.InputTokens, "out": b.usage.OutputTokens})
}

func writeLinesMockError(w http.ResponseWriter, status int) {
	writeJSON(w, status, map[string]any{"message": fmt.Sprintf("mock status %d", status)})
}
