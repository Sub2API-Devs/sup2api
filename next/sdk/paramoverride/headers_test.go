package paramoverride

import (
	"net/http"
	"strings"
	"testing"
)

func TestBlockedTracingAndCorrelationHeaders(t *testing.T) {
	blocked := []string{
		"traceparent",
		"tracestate",
		"baggage",
		"sentry-trace",
		"oai-device-id",
		"oai-client-session",
		"cf-ray",
		"cf-ipcountry",
		"cf-visitor",
	}

	inbound := http.Header{
		"X-Custom-Header": {"keep-1"},
		"X-Request-Id":    {"req-42"},
	}
	for _, name := range blocked {
		assertTrue(t, HeaderBlocked(name), name)
		assertTrue(t, HeaderBlocked(strings.ToUpper(name)), name)
		assertTrue(t, HeaderBlocked("  "+name+"  "), name)
		assertTrue(t, !CredentialHeader(name), name)
		inbound.Set(name, "leak-"+name)

		_, errs := NormalizePassthrough("header_passthrough", []string{name}, false)
		requireLen(t, errs, 1, name)
		assertEqual(t, "blocked", errs[0].Code, name)

		_, errs = CompileHeaderOverride("header_override", []byte(`{"`+name+`":"v"}`), false)
		requireLen(t, errs, 1, name)
		assertEqual(t, "blocked", errs[0].Code, name)

		_, errs = Compile("param_override", []byte(`{"operations":[{"mode":"set_header","path":"`+name+`","value":"v"}]}`), false)
		requireLen(t, errs, 1, name)
		assertEqual(t, "blocked", errs[0].Code, name)
	}

	// Wildcard "*" and catch-all regex passthrough rules must never let blocked
	// tracing, device/session correlation, or Cloudflare edge headers pierce through.
	for _, rules := range [][]string{{"*"}, {"regex:.*"}} {
		norm, errs := NormalizePassthrough("header_passthrough", rules, false)
		requireEmpty(t, errs)
		forwarded := PassthroughHeaders(norm, inbound)
		for _, name := range blocked {
			assertEmpty(t, forwarded.Values(name), "%v leaked %s", rules, name)
		}
		assertEqual(t, "keep-1", forwarded.Get("X-Custom-Header"))
		assertEqual(t, "req-42", forwarded.Get("X-Request-Id"))
	}
}
