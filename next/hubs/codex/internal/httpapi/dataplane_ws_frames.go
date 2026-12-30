package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
)

const wsRateLimitShieldField = "codex_hub_rate_limit_shield"

var wsRateLimitCodes = map[string]bool{
	"usage_limit_reached":               true,
	"rate_limit_exceeded":               true,
	"rate_limit_error":                  true,
	"insufficient_quota":                true,
	"spend_limit_reached":               true,
	"usage_not_included":                true,
	"credit_balance_exhausted":          true,
	"organization_usage_limit_exceeded": true,
	"api_key_spend_limit_exceeded":      true,
	"project_spend_limit_exceeded":      true,
	"organization_spend_limit_exceeded": true,
}

func (s *Server) drainWSObservationQueue(accountID int64, obsCh <-chan []byte, wg *sync.WaitGroup) {
	defer wg.Done()
	for frame := range obsCh {
		s.eng.ObserveWSServerFrame(accountID, frame)
	}
}

func (s *Server) pumpUpstreamToClientWS(
	pumpCtx context.Context,
	downConn *websocket.Conn,
	sess *engine.UpstreamWSSession,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	isProbe bool,
	obsCh chan<- []byte,
) {
	for {
		typ, msg, err := sess.Conn.Read(pumpCtx)
		if err != nil {
			_ = downConn.Close(upstreamErrToDownstreamCloseCode(err, pumpCtx), "")
			return
		}
		outMsg := msg
		alreadyObserved := false
		if typ == websocket.MessageText && acc.ID > 0 && len(msg) > 0 {
			outMsg, alreadyObserved = s.processUpstreamWSTextFrame(pumpCtx, p, acc, msg, isProbe)
		}
		writeCtx, writeCancel := context.WithTimeout(pumpCtx, wsDownstreamWriteTimeout)
		wErr := downConn.Write(writeCtx, typ, outMsg)
		writeCancel()
		if wErr != nil {
			_ = sess.Close(sanitizeWSCloseCode(websocket.CloseStatus(wErr)), "")
			return
		}
		if typ == websocket.MessageText && acc.ID > 0 && len(outMsg) > 0 && !alreadyObserved {
			s.enqueueWSObservation(acc.ID, bytes.Clone(outMsg), obsCh)
		}
	}
}

func (s *Server) processUpstreamWSTextFrame(
	ctx context.Context,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	rawFrame []byte,
	isProbe bool,
) ([]byte, bool) {
	if !bytes.Contains(rawFrame, []byte("rate_limits")) &&
		!bytes.Contains(rawFrame, []byte("error")) &&
		!bytes.Contains(rawFrame, []byte("failed")) &&
		!bytes.Contains(rawFrame, []byte("response.completed")) {
		return rawFrame, false
	}
	if !gjson.ValidBytes(rawFrame) {
		return rawFrame, false
	}
	switch strings.TrimSpace(gjson.GetBytes(rawFrame, "type").Str) {
	case "response.completed":
		s.eng.ObserveWSServerFrame(acc.ID, rawFrame)
		if !isProbe {
			s.async.Go(func(bgCtx context.Context) {
				_, _ = s.store.TransitionAccountStatus(bgCtx, acc.ID, store.StatusActive, "", store.StatusRateLimited, store.StatusAuthExpired, store.StatusError)
				_ = s.store.ClearAccountLastError(bgCtx, acc.ID)
			})
		}
		return rawFrame, true
	case "codex.rate_limits":
		s.eng.ObserveWSServerFrame(acc.ID, rawFrame)
		return rawFrame, true
	case "error", "response.failed":
		s.eng.ObserveWSServerFrame(acc.ID, rawFrame)
		if !isWSRateLimitOrQuotaFrame(rawFrame) {
			return rawFrame, true
		}
		return s.handleWSRateLimitFrame(ctx, p, acc, rawFrame, isProbe), true
	default:
		return rawFrame, false
	}
}

func (s *Server) handleWSRateLimitFrame(
	ctx context.Context,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	rawFrame []byte,
	isProbe bool,
) []byte {
	hdrs := extractWSErrorFrameHeaders(rawFrame)
	classifyBody := extractWSErrorClassifyBody(rawFrame)
	classified := s.eng.ClassifyUpstreamFailure(ctx, acc, http.StatusTooManyRequests, hdrs, classifyBody)
	if s.eng.ShouldShieldRateLimit429(ctx, acc.ID) {
		return injectWSRateLimitShield(rawFrame)
	}
	s.recordWSRateLimitDegradation(p, acc, classified, isProbe)
	return rawFrame
}

func (s *Server) recordWSRateLimitDegradation(
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	classified *pluginv1.ClassifyErrorResponse,
	isProbe bool,
) {
	var callerTok string
	if p != nil {
		callerTok = p.RawToken
	}
	s.async.Go(func(ctx context.Context) {
		creds := acc.ResolvedCredentials()
		if !isProbe {
			callErr := formatDataplaneCallError("", http.StatusTooManyRequests, classified, acc.ProxyURL, creds, callerTok, dataplaneOutcomeFlags{})
			_ = s.store.RecordAccountCall(ctx, acc.ID, callErr, time.Now().UTC())
		}
		s.applyClassifiedStatusTransition(ctx, acc.ID, http.StatusTooManyRequests, classified, acc.ProxyURL, creds, callerTok, dataplaneOutcomeFlags{
			isProbe:   isProbe,
			shield429: false,
		})
	})
}

func isWSRateLimitOrQuotaFrame(rawFrame []byte) bool {
	root := gjson.ParseBytes(rawFrame)
	for _, stPath := range []string{
		"status",
		"status_code",
		"error.status",
		"error.status_code",
		"response.error.status",
		"response.error.status_code",
	} {
		if root.Get(stPath).Int() == http.StatusTooManyRequests {
			return true
		}
	}
	errObj := root.Get("error")
	if !errObj.IsObject() {
		errObj = root.Get("response.error")
	}
	code := strings.ToLower(strings.TrimSpace(errObj.Get("code").Str))
	typ := strings.ToLower(strings.TrimSpace(errObj.Get("type").Str))
	return wsRateLimitCodes[code] || wsRateLimitCodes[typ]
}

func extractWSErrorFrameHeaders(rawFrame []byte) http.Header {
	obj := gjson.GetBytes(rawFrame, "headers")
	if !obj.IsObject() {
		obj = gjson.GetBytes(rawFrame, "error.headers")
	}
	if !obj.IsObject() {
		obj = gjson.GetBytes(rawFrame, "response.headers")
	}
	if !obj.IsObject() {
		return nil
	}
	h := http.Header{}
	obj.ForEach(func(k, v gjson.Result) bool {
		if v.Type == gjson.String || v.Type == gjson.Number {
			h.Set(k.String(), v.String())
		}
		return true
	})
	return h
}

func extractWSErrorClassifyBody(rawFrame []byte) []byte {
	if gjson.GetBytes(rawFrame, "error").IsObject() {
		return clipErrorSnippet(rawFrame)
	}
	respErr := gjson.GetBytes(rawFrame, "response.error")
	if respErr.IsObject() {
		wrapped, err := sjson.SetRawBytes([]byte("{}"), "error", []byte(respErr.Raw))
		if err == nil {
			return clipErrorSnippet(wrapped)
		}
	}
	return clipErrorSnippet(rawFrame)
}

// injectWSRateLimitShield marks a frame as shielded. The mark comes first in the document: callers look for it in the
// first bytes only, and an error message can be long.
func injectWSRateLimitShield(rawFrame []byte) []byte {
	out := bytes.TrimSpace(rawFrame)
	for _, path := range []string{"error", "response.error"} {
		if !gjson.GetBytes(out, path).IsObject() {
			continue
		}
		if updated, err := sjson.SetBytes(out, path+"."+wsRateLimitShieldField, engine.RateLimitShieldAutoReset); err == nil {
			out = updated
		}
	}
	if updated, err := sjson.DeleteBytes(out, wsRateLimitShieldField); err == nil {
		out = updated
	}
	mark := []byte(`{"` + wsRateLimitShieldField + `":"` + engine.RateLimitShieldAutoReset + `"`)
	rest := bytes.TrimSpace(bytes.TrimPrefix(out, []byte("{")))
	if !bytes.HasPrefix(rest, []byte("}")) {
		mark = append(mark, ',')
	}
	return append(mark, rest...)
}

func (s *Server) enqueueWSObservation(accountID int64, cp []byte, obsCh chan<- []byte) {
	select {
	case obsCh <- cp:
	default:
		if isTerminalWSObserveFrame(cp) {
			s.eng.ObserveWSServerFrame(accountID, cp)
		}
	}
}

func isTerminalWSObserveFrame(raw []byte) bool {
	if !bytes.Contains(raw, []byte("response.")) && !bytes.Contains(raw, []byte("rate_limits")) && !bytes.Contains(raw, []byte(`"error"`)) {
		return false
	}
	switch strings.TrimSpace(gjson.GetBytes(raw, "type").Str) {
	case "response.completed", "response.failed", "codex.rate_limits", "error":
		return true
	default:
		return false
	}
}
