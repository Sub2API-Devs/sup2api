package protocol

import (
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// Account probes (HostService.ProbeAccountModel, CONTRACTS §163): the
// rules the host enforces and the SDK checks before it sends a probe.

// ProbePermission is the host permission of the account probe calls.
const ProbePermission = "accounts.probe"

const (
	// ProbeMaxPrompt caps the bytes of one probe's prompt.
	ProbeMaxPrompt = 32 << 10
	// ProbeMaxOutputTokens caps a probe's max_output_tokens.
	ProbeMaxOutputTokens = 16384
	// ProbeDefaultTimeout is a probe's time limit when it names none, and
	// ProbeMaxTimeout caps the one it names (seconds).
	ProbeDefaultTimeout = 300
	ProbeMaxTimeout     = 900
)

// Normal end of a probe's reply (ProbeAccountModelResponse.finish_reason);
// a reply that ends any other way is incomplete.
const ProbeFinishStop = "stop"

// ProbeTimeout is the time limit of probe in: its timeout_seconds, the
// default when 0, capped at ProbeMaxTimeout.
func ProbeTimeout(in *pluginv1.ProbeAccountModelRequest) time.Duration {
	s := in.GetTimeoutSeconds()
	if s == 0 {
		s = ProbeDefaultTimeout
	}
	return time.Duration(min(s, ProbeMaxTimeout)) * time.Second
}

// ProbeProtocols are the built-in dialogue protocols an account is probed
// on, when its type declares one and the account serves it natively.
var ProbeProtocols = []string{"openai.responses", "openai.chat", "anthropic.messages", "gemini.generate"}

// CheckProbe refuses a probe without an account, a model or a prompt, with
// a prompt over ProbeMaxPrompt bytes, a negative max_output_tokens or
// timeout_seconds (INVALID_ARGUMENT). A max_output_tokens over
// ProbeMaxOutputTokens and a timeout_seconds over ProbeMaxTimeout are capped
// by the host, not refused.
func CheckProbe(in *pluginv1.ProbeAccountModelRequest) error {
	switch {
	case in.GetAccountId() <= 0 || strings.TrimSpace(in.GetModel()) == "" || strings.TrimSpace(in.GetPrompt()) == "":
		return status.Error(codes.InvalidArgument, "account_id, model and prompt are required")
	case len(in.GetPrompt()) > ProbeMaxPrompt:
		return status.Errorf(codes.InvalidArgument, "prompt exceeds %d bytes", ProbeMaxPrompt)
	case in.GetMaxOutputTokens() < 0:
		return status.Error(codes.InvalidArgument, "max_output_tokens must not be negative")
	case in.GetTimeoutSeconds() < 0:
		return status.Error(codes.InvalidArgument, "timeout_seconds must not be negative")
	}
	return nil
}
