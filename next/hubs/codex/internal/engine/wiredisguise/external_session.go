package wiredisguise

import (
	"strings"

	"github.com/tidwall/gjson"
)

var auxClassifierSignatures = []string{
	"is_new_topic",
	"generate a title",
	"concise title",
	"conversation title",
	"extract any file paths",
	"command prefix",
}

func extractExternalClientSessionKey(root gjson.Result, sessionFingerprint, anchorSeed string) string {
	if convID := firstNonEmpty(
		root.Get("conversation_id").Str,
		root.Get("conversation").Str,
		root.Get("metadata.session_id").Str,
		root.Get("metadata.conversation_id").Str,
		root.Get("metadata.thread_id").Str,
	); convID != "" {
		return "ext_conv:" + convID
	}
	if rawUser := firstNonEmpty(root.Get("user").Str, root.Get("metadata.user_id").Str); rawUser != "" {
		if anchorSeed != "" {
			return "ext_user:" + rawUser + ":" + anchorSeed
		}
		return "ext_user:" + rawUser
	}
	if sfp := strings.TrimSpace(sessionFingerprint); sfp != "" {
		if anchorSeed != "" {
			return "sfp:" + sfp + ":" + anchorSeed
		}
		return "sfp:" + sfp
	}
	return ""
}

// isAuxiliaryHelperCall detects lightweight background title-generation or
// single-shot auxiliary classifier calls sharing a sticky session key so they
// borrow a helper turn without overwriting active main conversation ThreadMeta.
func isAuxiliaryHelperCall(
	hasCodexTM bool,
	externalSessKey, clientPCK string,
	root gjson.Result,
	reqKind, threadSrc string,
) bool {
	if strings.EqualFold(reqKind, "thread_title") || strings.EqualFold(threadSrc, "thread_title") {
		return true
	}
	if hasCodexTM || (externalSessKey == "" && clientPCK == "") {
		return false
	}
	if tools := root.Get("tools"); tools.IsArray() && len(tools.Array()) > 0 {
		return false
	}
	in := root.Get("input")
	if in.IsArray() && len(in.Array()) > 2 {
		return false
	}
	return looksLikeAuxiliaryClassifierPrompt(root)
}

func looksLikeAuxiliaryClassifierPrompt(root gjson.Result) bool {
	sys := collectSystemPromptLower(root)
	if strings.TrimSpace(sys) == "" {
		return false
	}
	for _, sig := range auxClassifierSignatures {
		if strings.Contains(sys, sig) {
			return true
		}
	}
	return strings.Contains(sys, "summarize") &&
		(strings.Contains(sys, "topic") || strings.Contains(sys, "title") || strings.Contains(sys, "words") || strings.Contains(sys, "50 characters"))
}

func collectSystemPromptLower(root gjson.Result) string {
	var sb strings.Builder
	if inst := root.Get("instructions").Str; inst != "" {
		sb.WriteString(strings.ToLower(inst))
		sb.WriteByte('\n')
	}
	in := root.Get("input")
	if !in.IsArray() {
		return sb.String()
	}
	for _, item := range in.Array() {
		if role := item.Get("role").Str; role == "developer" || role == "system" {
			sb.WriteString(strings.ToLower(sampleMessageText(item.Get("content"))))
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}
