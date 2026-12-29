package wiredisguise

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// Service tier request values of codex-rs protocol/src/config_types.rs.
const (
	ServiceTierPriority  = "priority"
	ServiceTierFlex      = "flex"
	ServiceTierUltrafast = "ultrafast"

	maxEchoedParamRunes = 64
)

// priorityTiers is what every models.json entry with a paid tier advertises in
// rust-v0.180.0.
var priorityTiers = []string{ServiceTierPriority}

// serverCatalogTiers lists the tiers a model has beyond the client's bundled
// models.json. A signed-in client takes them from the catalog the server sends;
// here they follow OpenAI's documentation, as read on 2026-12-28:
//   - https://developers.openai.com/api/docs/guides/ultrafast-mode
//   - https://learn.chatgpt.com/docs/agent-configuration/speed
//   - https://help.openai.com/en/articles/20001516-managing-usage-with-gpt-6-astra-in-chatgpt-and-codex
//
// Keys are canonical slugs matched exactly: a variant only known by its prefix
// gains nothing. Plan limits are left to the upstream.
var serverCatalogTiers = map[string][]string{
	"gpt-6.2-sol":   {ServiceTierUltrafast},
	"gpt-6.2-astra": {ServiceTierUltrafast},
	"gpt-6-astra":   {ServiceTierUltrafast},
	"gpt-6.1-sol":   {ServiceTierUltrafast},
}

// RequestParamError is a caller mistake in one request parameter. It is a gRPC
// InvalidArgument, and its English message is shown to the client verbatim.
type RequestParamError struct {
	Param   string
	Code    string
	Message string
}

func (e *RequestParamError) Error() string { return e.Message }

// GRPCStatus classifies the error as InvalidArgument for status.FromError.
func (e *RequestParamError) GRPCStatus() *status.Status {
	return status.New(codes.InvalidArgument, e.Message)
}

// SupportsServiceTier mirrors ModelInfo::supports_service_tier: flex is an API
// option of every model, any other tier must be advertised by a catalog.
func (p ModelProfile) SupportsServiceTier(tier string) bool {
	return tier == ServiceTierFlex || slices.Contains(p.ServiceTiers, tier)
}

// ResolveServiceTier returns the service_tier to send upstream for the raw
// request field, "" meaning the field is omitted. It is the only place deciding
// on tiers: a tier the model does not support is a *RequestParamError, never
// dropped or downgraded. Guardian reviews carry no tier, whatever was asked.
func ResolveServiceTier(raw gjson.Result, model string, profile ModelProfile, guardian bool) (string, error) {
	if guardian || !raw.Exists() || raw.Type == gjson.Null {
		return "", nil
	}
	if raw.Type != gjson.String {
		return "", &RequestParamError{
			Param:   "service_tier",
			Code:    "invalid_type",
			Message: "Invalid type for 'service_tier': expected a string.",
		}
	}
	requested := strings.TrimSpace(raw.Str)
	tier := strings.ToLower(requested)
	switch tier {
	case "", "default", "auto":
		return "", nil
	case "fast":
		tier = ServiceTierPriority
	}
	if profile.SupportsServiceTier(tier) {
		return tier, nil
	}
	return "", &RequestParamError{
		Param: "service_tier",
		Code:  "unsupported_service_tier",
		Message: fmt.Sprintf("Model '%s' does not support service_tier '%s'. Supported service tiers: %s.",
			clipEchoedParam(model), clipEchoedParam(requested), describeServiceTiers(profile)),
	}
}

// rejectDuplicateServiceTier refuses a body naming the tier twice: only the first
// one is judged, so the other must not be dropped or sent unseen.
func rejectDuplicateServiceTier(body []byte, tier gjson.Result) error {
	if !tier.Exists() {
		return nil
	}
	// Setting the value it has changes nothing; Set only reports a second key.
	_, err := jsonedit.Edit(body, func(d *jsonedit.Doc) { d.Set("service_tier", []byte(tier.Raw)) })
	if !errors.Is(err, jsonedit.ErrDuplicateKey) {
		return nil
	}
	return &RequestParamError{
		Param:   "service_tier",
		Code:    "duplicate_parameter",
		Message: "Duplicate parameter 'service_tier' in the request body.",
	}
}

func describeServiceTiers(profile ModelProfile) string {
	names := make([]string, 0, len(profile.ServiceTiers)+1)
	for _, tier := range profile.ServiceTiers {
		if tier == ServiceTierPriority {
			tier = "priority (fast)"
		}
		names = append(names, tier)
	}
	names = append(names, ServiceTierFlex)
	return strings.Join(names, ", ")
}

func clipEchoedParam(s string) string {
	if r := []rune(s); len(r) > maxEchoedParamRunes {
		return string(r[:maxEchoedParamRunes]) + "..."
	}
	return s
}
