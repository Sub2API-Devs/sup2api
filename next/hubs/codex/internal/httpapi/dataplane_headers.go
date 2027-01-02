package httpapi

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

var dirtyInboundExactHeaders = map[string]bool{
	"traceparent":           true,
	"tracestate":            true,
	"baggage":               true,
	"sentry-trace":          true,
	"uber-trace-id":         true,
	"x-amzn-trace-id":       true,
	"x-cloud-trace-context": true,
	"x-client-request-id":   true,
	"openai-organization":   true,
	"openai-project":        true,
	"session_id":            true,
	"x-session-id":          true,
	"conversation_id":       true,
	"conversation-id":       true,
	"accept-language":       true,
	"origin":                true,
	"referer":               true,
	"x-real-ip":             true,
	"dnt":                   true,
	"sec-gpc":               true,
	"priority":              true,
}

var dirtyInboundHeaderPrefixes = []string{
	"anthropic-",
	"x-anthropic-",
	"x-stainless-",
	"x-claude-",
	"x-oai-",
	"x-b3-",
	"x-datadog-",
	"x-ot-",
	"ot-tracer-",
	"sec-ch-ua",
	"sec-fetch-",
	"x-forwarded-",
	"cf-",
}

func isDirtyInboundHeader(lower string) bool {
	if dirtyInboundExactHeaders[lower] {
		return true
	}
	for _, pfx := range dirtyInboundHeaderPrefixes {
		if strings.HasPrefix(lower, pfx) {
			return true
		}
	}
	return false
}

// extractDataplaneHeaders splits the request headers into those the simulated client may use and the context the
// calling gateway sent in X-Codex-Hub-*. Claims about the downstream caller only count with a valid gateway signature.
func (s *Server) extractDataplaneHeaders(ctx context.Context, h http.Header, p *authz.Principal) (map[string]string, engine.RelayMeta, string, bool) {
	id := identity.CodexIdentity
	hubPrefix := strings.ToLower(id.HeaderPrefix)
	clean := make(map[string]string, len(h))
	for k, vals := range h {
		lower := strings.ToLower(strings.TrimSpace(k))
		if len(vals) == 0 || lower == "" || ownRequestHeaders[lower] || hubcore.IsHopByHopHeader(lower) ||
			isDirtyInboundHeader(lower) || strings.HasPrefix(lower, "x-sub2api-") || strings.HasPrefix(lower, hubPrefix) {
			continue
		}
		clean[k] = strings.Join(vals, ", ")
	}

	get := func(name string) string { return strings.TrimSpace(h.Get(name)) }
	claims := s.gwSig.Enforce(ctx, h, p, hubhttp.ParseCallerClaims(id, h))
	meta := engine.RelayMeta{
		ClientProtocol:     get(id.HeaderClientProtocol()),
		UpstreamModel:      get(id.HeaderUpstreamModel()),
		Endpoint:           get(id.HeaderEndpoint()),
		RequestID:          cmp.Or(get(id.HeaderRequestID()), get("X-Request-Id")),
		UserID:             claims.UserID,
		APIKeyID:           claims.APIKeyID,
		SessionFingerprint: claims.SessionFingerprint,
	}
	if claims.IsProbe {
		meta.SessionFingerprint = normalizeProbeFingerprint(meta.SessionFingerprint)
	} else if meta.APIKeyID == 0 && p != nil && p.APIKeyID > 0 {
		meta.APIKeyID = p.APIKeyID
	}
	return clean, meta, get(id.Header("WS-Init")), claims.IsProbe
}
