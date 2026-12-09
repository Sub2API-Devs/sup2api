package bedrock

import (
	"net/url"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// arnPrefix starts a model named by its ARN (an application inference
// profile, a provisioned throughput, an imported model).
const arnPrefix = "arn:"

// govPrefix is the inference profile prefix of the GovCloud regions. It is
// no choice of the prefix setting: an administrator writes such ids whole.
const govPrefix = "us-gov"

// regionalPrefixes start an inference profile id, a model id that already
// says which geography serves it: every prefix an account can choose
// (ProfilePrefixes), and govPrefix.
var regionalPrefixes = func() []string {
	out := []string{govPrefix + "."}
	for _, prefix := range ProfilePrefixes {
		if prefix != NoProfilePrefix {
			out = append(out, prefix+".")
		}
	}
	return out
}()

// modelID is the Bedrock id the account invokes for model: the account's
// inference profile prefix goes before a plain model id, while an ARN and an
// id that already carries a prefix stay as they are.
func (a account) modelID(model string) (string, error) {
	id := strings.TrimSpace(model)
	switch {
	case id == "":
		return "", status.Error(codes.InvalidArgument, "the request names no model")
	case a.prefix == NoProfilePrefix || strings.HasPrefix(id, arnPrefix) || hasRegionalPrefix(id):
		return id, nil
	}
	return a.prefix + "." + id, nil
}

func hasRegionalPrefix(id string) bool {
	return slices.ContainsFunc(regionalPrefixes, func(prefix string) bool { return strings.HasPrefix(id, prefix) })
}

// modelSegment is a model id as one path segment: "/" (in ARNs) becomes
// "%2F" and ":" becomes "%3A", which url.PathEscape leaves alone but Bedrock
// expects encoded. The SigV4 canonical path escapes the segment once more.
func modelSegment(id string) string {
	return strings.ReplaceAll(url.PathEscape(id), ":", "%3A")
}

// claudeVendor is in every Bedrock id of a Claude model
// ("anthropic.claude-...", "us.anthropic.claude-...").
const claudeVendor = "anthropic."

// usesConverse reports whether the model of Bedrock id (account.modelID)
// is reached through Converse instead of InvokeModel. An ARN does not say
// which model it stands for, so it stays with InvokeModel, as before
// Converse; so does every Claude id. BuildUpstream and Answer both ask
// here, so a request and its answer take the same branch.
func usesConverse(id string) bool {
	return !strings.HasPrefix(id, arnPrefix) && !strings.Contains(id, claudeVendor)
}

// modelVendor is the vendor a model id names, the part before the model's
// own name without the geography of an inference profile: "amazon" of
// "us.amazon.nova-pro-v1:0". "" when the id names none.
func modelVendor(id string) string {
	if hasRegionalPrefix(id) {
		_, id, _ = strings.Cut(id, ".")
	}
	vendor, _, ok := strings.Cut(id, ".")
	if !ok {
		return ""
	}
	return vendor
}

// actionPath is the path of a runtime action on a model id.
func actionPath(id, action string) string {
	return "/model/" + modelSegment(id) + "/" + action
}

// invokePath is the InvokeModel path of a model id, or the
// InvokeModelWithResponseStream one.
func invokePath(id string, stream bool) string {
	if stream {
		return actionPath(id, "invoke-with-response-stream")
	}
	return actionPath(id, "invoke")
}

// conversePath is the Converse path of a model id, or the ConverseStream
// one.
func conversePath(id string, stream bool) string {
	if stream {
		return actionPath(id, "converse-stream")
	}
	return actionPath(id, "converse")
}
