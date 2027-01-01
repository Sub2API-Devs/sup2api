package gateway

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/observation"
)

// observe meters one upstream message of a turn and reports whether it ended
// the turn.
func (s *wsSession) observe(ctx context.Context, t *wsTurn, data []byte) (bool, wsOutcome) {
	cl := t.cl
	name := gjson.GetBytes(data, "type").String()
	// An error event's HTTP status (rate limit, quota, auth) says something
	// about the account.
	var status int
	if name == "error" {
		status = errorEventClassifyStatus(data)
	}
	if cl.rec.FirstTokenMs == 0 {
		cl.upstreamResponded = true
		cl.rec.FirstTokenMs = max(1, int(s.g.now().Sub(cl.start)/time.Millisecond))
		// A turn has no status of its own: its first message is the
		// upstream's answer.
		started := *cl.rec
		started.StatusCode = http.StatusOK
		if status >= 400 {
			started.StatusCode = status
		}
		cl.observeRequest(observation.ResponseStarted, &started)
		cl.observeRequest(observation.FirstStreamEvent, cl.rec)
	}
	t.usage.ApplySSE("", data)
	if !terminalEvents[name] {
		return false, wsOutcome{}
	}
	if streamErrorEvent(name, data) {
		cl.warnStreamError(ctx, s.rt, s.acc.ID, name, data)
	}
	switch name {
	case "response.completed", "response.incomplete":
		return true, wsOutcome{ok: true}
	case "response.failed":
		msg := gjson.GetBytes(data, "response.error.message").String()
		if msg == "" {
			msg = gjson.GetBytes(data, "error.message").String()
		}
		if msg == "" {
			msg = "response failed"
		}
		outStatus := http.StatusBadGateway
		local := false
		if classifySt, ok := responseFailedClassifyStatus(data); ok {
			header := errorEventHeaders(data)
			if header != nil {
				s.g.observeQuota(s.rt, s.acc.ID, classifySt, header)
			}
			prevMsg := cl.rec.ErrorMessage
			res := cl.classify(ctx, s.rt, s.pacct, classifySt, header, data, "")
			local = res.err != nil && res.err.LocalFailure
			if cl.failurePolicy != nil {
				cl.finishFailureDecision(s.ref, cl.rec.Attempts, "response_committed")
			}
			outStatus = classifySt
			if res.err != nil && res.err.PluginStatus >= 400 {
				outStatus = res.err.PluginStatus
			}
			if msg != "" && !strings.Contains(cl.rec.ErrorMessage, msg) {
				if cl.rec.ErrorMessage == "" || cl.rec.ErrorMessage == prevMsg {
					cl.rec.ErrorMessage = truncateUTF8("upstream response failed: "+msg, 1000)
				} else {
					cl.rec.ErrorMessage = truncateUTF8(cl.rec.ErrorMessage+": "+msg, 1000)
				}
			}
		}
		return true, wsOutcome{status: outStatus, errType: errTypeUpstream, local: local, msg: "upstream response failed: " + msg}
	}
	// An error event; the plugin decides what its status means.
	local := false
	if status >= 400 {
		header := errorEventHeaders(data)
		if header != nil {
			s.g.observeQuota(s.rt, s.acc.ID, status, header)
		}
		res := cl.classify(ctx, s.rt, s.pacct, status, header, data, "")
		local = res.err != nil && res.err.LocalFailure
		if cl.failurePolicy != nil {
			cl.finishFailureDecision(s.ref, cl.rec.Attempts, "response_committed")
		}
		if res.err != nil && res.err.PluginStatus >= 400 {
			status = res.err.PluginStatus
		}
	} else {
		cl.recordStreamFailure(ctx, s.pacct.GetId(), string(data))
		status = http.StatusBadGateway
	}
	msg := gjson.GetBytes(data, "error.message").String()
	if msg == "" {
		msg = gjson.GetBytes(data, "response.error.message").String()
	}
	if msg == "" {
		msg = "upstream error event"
	}
	return true, wsOutcome{status: status, errType: errTypeUpstream, local: local, msg: "upstream stream error: " + msg}
}

type wsOutcome struct {
	ok      bool
	status  int
	errType string
	local   bool // ClassifyError's local_failure
	msg     string
}

// finish records and bills a turn and releases its slots.
func (s *wsSession) finish(ctx context.Context, t *wsTurn, out wsOutcome) {
	defer t.release()
	cl := t.cl
	rec := cl.rec
	rec.Tokens = t.usage.Tokens()
	if len(t.usage.Metrics) > 0 {
		rec.Metrics = t.usage.Metrics
	}
	if rec.UpstreamModel == "" && t.usage.Model != "" && t.usage.Model != cl.model {
		rec.UpstreamModel = t.usage.Model
	}
	if out.ok {
		rec.Success, rec.StatusCode, rec.ErrorType, rec.ErrorMessage = true, http.StatusOK, "", ""
	} else {
		rec.Success, rec.StatusCode, rec.ErrorType = false, out.status, out.errType
		if rec.ErrorMessage == "" {
			rec.ErrorMessage = truncateUTF8(out.msg, 1000)
		}
	}
	t.release()
	id := s.ref
	if id != nil {
		// Before the observation, as sendParked does: an unreported turn is
		// observed as the failure it is recorded as.
		cl.endUnreported(ctx, id.ID, cl.readingEmpty())
	}
	cl.publishObservation(observation.AttemptFinished, rec, !rec.Success && isLocalFailure(out.local, rec.ErrorType))
	// Only a turn the client abandoned counts the prompt when no usage came
	// back; an upstream failure consumed nothing we know of.
	if out.errType != errTypeClientCanceled {
		cl.rateEstimate.prompt = 0
	}
	defer cl.releaseHolds(ctx)
	if id != nil {
		cl.countTokens(ctx, id.ID)
		if rec.Success {
			s.g.d.Accounts.TouchLastUsed(context.WithoutCancel(ctx), id.ID)
		}
	}
	cl.submit()
}
