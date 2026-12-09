package convert

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert/gts1"
)

// Ported from new-api's TestStripGTS1FromClaudeRequest: the two strip alike.
func TestStripGTS1(t *testing.T) {
	binding := gts1.Binding([]byte("secret"), "7")
	toolID, err := gts1.EncodeToolID("toolu_1", binding, "Q0FMTA==")
	require.NoError(t, err)
	gtsSignature := gts1.EncodeThinkingSignature(binding, "VEhPVUdIVA==")
	toolLoop := `"messages":[
		{"role":"user","content":"weather?"},
		{"role":"assistant","content":[
			{"type":"thinking","thinking":"plan","signature":"` + gtsSignature + `"},
			{"type":"tool_use","id":"` + toolID + `","name":"get_weather","input":{"city":"Paris"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + toolID + `","content":"sunny"}]}]`
	strippedLoop := `"messages":[
		{"role":"user","content":"weather?"},
		{"role":"assistant","content":[
			{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"Paris"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}]`

	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "manual thinking mid tool loop loses its thinking parameter",
			body: `{"model":"claude-sonnet-4-5","thinking":{"type":"enabled","budget_tokens":1024},` + toolLoop + `}`,
			want: `{"model":"claude-sonnet-4-5",` + strippedLoop + `}`,
		},
		{
			name: "a Gemini call turn without thinking blocks loses manual thinking too",
			body: `{"thinking":{"type":"enabled","budget_tokens":1024},"messages":[
				{"role":"user","content":"weather?"},
				{"role":"assistant","content":[{"type":"tool_use","id":"` + toolID + `","name":"get_weather","input":{"city":"Paris"}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + toolID + `","content":"sunny"}]}]}`,
			want: `{"messages":[
				{"role":"user","content":"weather?"},
				{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"Paris"}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}]}`,
		},
		{
			name: "adaptive thinking has no turn-start rule",
			body: `{"model":"claude-opus-4-7","thinking":{"type":"adaptive"},` + toolLoop + `}`,
			want: `{"model":"claude-opus-4-7","thinking":{"type":"adaptive"},` + strippedLoop + `}`,
		},
		{
			name: "a finished turn keeps manual thinking",
			body: `{"thinking":{"type":"enabled","budget_tokens":1024},"messages":[
				{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + gtsSignature + `"},{"type":"text","text":"Sunny."}]},
				{"role":"user","content":"thanks"}]}`,
			want: `{"thinking":{"type":"enabled","budget_tokens":1024},"messages":[
				{"role":"assistant","content":[{"type":"text","text":"Sunny."}]},
				{"role":"user","content":"thanks"}]}`,
		},
		{
			name: "Claude-issued thinking stays and keeps the turn valid",
			body: `{"thinking":{"type":"enabled","budget_tokens":1024},"messages":[
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"a","signature":"EqQBCgIYAhIM"},
					{"type":"thinking","thinking":"b","signature":"` + gtsSignature + `"},
					{"type":"tool_use","id":"` + toolID + `","name":"f","input":{}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + toolID + `","content":"ok"}]}]}`,
			want: `{"thinking":{"type":"enabled","budget_tokens":1024},"messages":[
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"a","signature":"EqQBCgIYAhIM"},
					{"type":"tool_use","id":"toolu_1","name":"f","input":{}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}]}`,
		},
		{
			name: "a message holding only gts1 thinking goes",
			body: `{"messages":[
				{"role":"user","content":"hi"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + gtsSignature + `"}]},
				{"role":"user","content":"again"}]}`,
			want: `{"messages":[{"role":"user","content":"hi"},{"role":"user","content":"again"}]}`,
		},
		{
			name: "a truncated id is not a gts1 value and stays",
			body: `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"` + toolID[:30] + `","name":"f","input":{}}]}]}`,
			want: `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"` + toolID[:30] + `","name":"f","input":{}}]}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := StripGTS1([]byte(tt.body))
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(got))
		})
	}

	t.Run("a body without gts1 is returned untouched", func(t *testing.T) {
		body := []byte(`{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"f","input":{"n":12345678901234567890}}]}]}`)
		got, err := StripGTS1(body)
		require.NoError(t, err)
		assert.Same(t, &body[0], &got[0])
	})
}

func TestSignatureRejected(t *testing.T) {
	gemErr := func(message string) []byte {
		return []byte(`{"error":{"code":400,"message":"` + message + `","status":"INVALID_ARGUMENT"}}`)
	}
	tests := []struct {
		name   string
		status int
		body   []byte
		want   bool
	}{
		{"corrupted", http.StatusBadRequest, gemErr("Corrupted thought signature."), true},
		{"not valid", http.StatusBadRequest, gemErr("Unable to submit request because Thought signature is not valid."), true},
		{"invalid field", http.StatusBadRequest, gemErr("Invalid value at 'contents[1].parts[1].thought_signature'"), true},
		{"missing is no rejection of a replayed one", http.StatusBadRequest, gemErr("Function call is missing a thought_signature in functionCall parts."), false},
		{"other 400", http.StatusBadRequest, gemErr("Invalid JSON payload"), false},
		{"not a 400", http.StatusInternalServerError, gemErr("Corrupted thought signature."), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SignatureRejected(tt.status, tt.body))
		})
	}
}
