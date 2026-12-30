package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type abortKey struct{}

// AbortableHandler serves h and breaks the connection off after a request that called AbortChunkedStream. It has to
// wrap the router: a panic inside it would end in the router's recovery, which finishes the answer properly.
func AbortableHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		abort := new(bool)
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), abortKey{}, abort)))
		if *abort {
			panic(http.ErrAbortHandler)
		}
	})
}

// AbortChunkedStream makes the connection break off once the handler returns. After the status was sent, only that
// can tell the caller that data is missing. The router must be served by AbortableHandler.
func AbortChunkedStream(c *gin.Context) {
	if abort, ok := c.Request.Context().Value(abortKey{}).(*bool); ok {
		*abort = true
	}
}

// BrokenStreamError is the failure of an event stream that the upstream did not finish.
func BrokenStreamError() *hubcore.HubError {
	return &hubcore.HubError{
		HTTPStatus: http.StatusBadGateway, Type: hubcore.TypeUpstream, Code: hubcore.CodeUpstreamBadGateway,
		Message: "Upstream stream ended before completion / 上游流式响应未完成即中断",
	}
}

// BrokenSSEErrorFrame is the event that ends a broken event stream. The stream may have stopped inside an event, so
// the frame starts with a blank line. The error is given both flat and as an object: clients read either form.
func BrokenSSEErrorFrame(e *hubcore.HubError) []byte {
	type object struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	data, _ := json.Marshal(struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   object `json:"error"`
	}{"error", e.Code, e.Message, object{e.Code, e.Message, e.Type}})
	return append(append([]byte("\n\nevent: error\ndata: "), data...), "\n\n"...)
}
