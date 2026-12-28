package codex

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

const (
	systemReminderOpen  = "<system-reminder>"
	systemReminderClose = "</system-reminder>"
)

var syntheticUserBlockPrefixes = [...]string{
	"<environment_context>",
	"<environment_context ",
	"# AGENTS.md instructions",
	"<permissions instructions>",
	"<collaboration_mode>",
	"<app-context>",
	"<app-context ",
	"<turn_aborted>",
	"<subagent_notification>",
}

func isSyntheticUserContextBlock(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	for _, prefix := range syntheticUserBlockPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func stripSystemReminders(s string) string {
	lower := strings.ToLower(s)
	if !strings.Contains(lower, systemReminderOpen) {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	rem := s
	for {
		idx := indexCaseInsensitive(rem, systemReminderOpen)
		if idx < 0 {
			sb.WriteString(rem)
			break
		}
		sb.WriteString(rem[:idx])
		afterOpen := rem[idx+len(systemReminderOpen):]
		closeIdx := indexCaseInsensitive(afterOpen, systemReminderClose)
		if closeIdx < 0 {
			break
		}
		rem = afterOpen[closeIdx+len(systemReminderClose):]
	}
	return sb.String()
}

func indexCaseInsensitive(s, needleLower string) int {
	if len(s) < len(needleLower) {
		return -1
	}
	return strings.Index(strings.ToLower(s), needleLower)
}

func extractCleanUserTurnSample(content gjson.Result) string {
	if content.Type == gjson.String {
		cleaned := strings.TrimSpace(stripSystemReminders(content.Str))
		if cleaned == "" || isSyntheticUserContextBlock(cleaned) {
			return ""
		}
		return utf8Prefix(cleaned, maxWSSampleBytes)
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	for _, part := range content.Array() {
		raw := extractWSContentPartText(part)
		if raw == "" {
			continue
		}
		cleaned := strings.TrimSpace(stripSystemReminders(raw))
		if cleaned == "" || isSyntheticUserContextBlock(cleaned) {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(cleaned)
		if sb.Len() >= maxWSSampleBytes {
			break
		}
	}
	return utf8Prefix(strings.TrimSpace(sb.String()), maxWSSampleBytes)
}

func extractWSAnchorContentSample(content gjson.Result) string {
	if content.Type == gjson.String {
		return utf8Prefix(strings.TrimSpace(content.Str), maxWSSampleBytes)
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	for _, part := range content.Array() {
		txt := extractWSContentPartText(part)
		if txt == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(txt)
		if sb.Len() >= maxWSSampleBytes {
			break
		}
	}
	return utf8Prefix(strings.TrimSpace(sb.String()), maxWSSampleBytes)
}

func extractWSContentPartText(part gjson.Result) string {
	if part.Type == gjson.String {
		return strings.TrimSpace(part.Str)
	}
	if !part.IsObject() {
		return ""
	}
	pt := strings.TrimSpace(part.Get("type").Str)
	if pt == "" || pt == "input_text" || pt == "text" {
		return strings.TrimSpace(part.Get("text").Str)
	}
	return ""
}

func utf8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

func scrubWSClientMetadata(cm gjson.Result) json.RawMessage {
	if !cm.IsObject() {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(cm.Raw), &m); err != nil || len(m) == 0 {
		return nil
	}
	for k, v := range m {
		if strings.EqualFold(k, "x-codex-turn-metadata") {
			m[k] = scrubTurnMetadataValue(v, false)
		}
	}
	if b, err := json.Marshal(m); err == nil && len(b) <= maxWSClientMetaBytes {
		return json.RawMessage(b)
	}
	return slimWSClientMetadata(m)
}

func scrubTurnMetadataValue(v any, compactOnly bool) any {
	s, ok := v.(string)
	if !ok {
		if obj, isObj := v.(map[string]any); isObj {
			return scrubTurnMetadataMap(obj, compactOnly)
		}
		return v
	}
	var tm map[string]any
	if err := json.Unmarshal([]byte(s), &tm); err != nil || tm == nil {
		return s
	}
	cleaned := scrubTurnMetadataMap(tm, compactOnly)
	b, err := json.Marshal(cleaned)
	if err != nil {
		return s
	}
	return string(b)
}

func scrubTurnMetadataMap(tm map[string]any, compactOnly bool) map[string]any {
	delete(tm, "workspaces")
	delete(tm, "tool_namespaces_info")
	if !compactOnly {
		return tm
	}
	slim := make(map[string]any, 4)
	for _, k := range []string{"turn_id", "session_id", "thread_id", "sandbox"} {
		if val, ok := tm[k]; ok {
			slim[k] = val
		}
	}
	return slim
}

func slimWSClientMetadata(m map[string]any) json.RawMessage {
	slim := make(map[string]any, 4)
	for k, v := range m {
		if strings.EqualFold(k, "x-codex-turn-metadata") {
			slim[k] = scrubTurnMetadataValue(v, true)
			continue
		}
		if s, ok := v.(string); ok && len(k)+len(s) <= 256 {
			slim[k] = s
		}
	}
	if len(slim) == 0 {
		return nil
	}
	b, err := json.Marshal(slim)
	if err != nil || len(b) > maxWSClientMetaBytes {
		return nil
	}
	return json.RawMessage(b)
}

func tryMarshalBoundedSeed(seed *wsInitSeed) ([]byte, bool) {
	raw, err := json.Marshal(seed)
	if err != nil || len(raw) > maxWSSeedJSONBytes {
		return nil, false
	}
	return raw, true
}

func trimWSSeedSamples(seed *wsInitSeed, limit int) {
	for i := range seed.LeadingAnchorItems {
		seed.LeadingAnchorItems[i].Text = utf8Prefix(seed.LeadingAnchorItems[i].Text, limit)
	}
	for i := range seed.UserTurnTexts {
		seed.UserTurnTexts[i] = utf8Prefix(seed.UserTurnTexts[i], limit)
	}
	seed.InstructionsSample = utf8Prefix(seed.InstructionsSample, limit)
	seed.FirstUserSample = utf8Prefix(seed.FirstUserSample, limit)
}

func capUserTurnTexts(turns []string, maxCount int) []string {
	n := len(turns)
	if n <= maxCount || maxCount <= 0 {
		return turns
	}
	if maxCount == 2 {
		return []string{turns[0], turns[n-1]}
	}
	half := maxCount / 2
	out := make([]string, 0, maxCount)
	out = append(out, turns[:half]...)
	out = append(out, turns[n-(maxCount-half):]...)
	return out
}

func compactWSClientMetadata(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || len(m) == 0 {
		return nil
	}
	out := make(map[string]any, 1)
	for k, v := range m {
		if strings.EqualFold(k, "x-codex-turn-metadata") {
			out[k] = scrubTurnMetadataValue(v, true)
		}
	}
	if len(out) == 0 {
		return nil
	}
	b, err := json.Marshal(out)
	if err != nil || len(b) > 384 {
		return nil
	}
	return json.RawMessage(b)
}

func shrinkWSSeedScalarsToFloor(seed *wsInitSeed) {
	seed.LeadingAnchorItems = nil
	seed.UserTurnTexts = nil
	seed.ClientMetadata = nil
	seed.Conversation = nil
	seed.Reasoning = nil
	seed.Metadata = nil
	seed.InstructionsSample = utf8Prefix(seed.InstructionsSample, 64)
	seed.FirstUserSample = utf8Prefix(seed.FirstUserSample, 64)
	seed.PromptCacheKey = utf8Prefix(seed.PromptCacheKey, 64)
	seed.PreviousResponseID = utf8Prefix(seed.PreviousResponseID, 64)
	seed.ConversationID = utf8Prefix(seed.ConversationID, 64)
	seed.User = utf8Prefix(seed.User, 64)
	seed.MetadataUserID = utf8Prefix(seed.MetadataUserID, 64)
}
