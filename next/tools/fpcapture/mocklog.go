package main

import (
	"encoding/json"
	"fmt"
	"io"
)

// cmdMockLog prints mock-upstream's GET /__requests (on stdin) as one line
// per request: id, method, path, status. Headers and bodies, which carry
// the client's tokens, are left out.
func cmdMockLog(r io.Reader, w io.Writer) error {
	var log struct {
		Data []struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
			Path   string `json:"path"`
			Status int    `json:"status"`
			Body   string `json:"body"`
		} `json:"data"`
	}
	if err := json.NewDecoder(r).Decode(&log); err != nil {
		return err
	}
	for _, e := range log.Data {
		typ := ""
		if f := bodyFeatures([]byte(e.Body)); f != nil {
			typ = f.Type
		}
		fmt.Fprintf(w, "%d %s %s %d %s\n", e.ID, e.Method, e.Path, e.Status, typ)
	}
	return nil
}
