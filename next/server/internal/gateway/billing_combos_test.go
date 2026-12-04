package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// What a request is billed for is read from the answer in the protocol the
// account type declares, with that protocol's rules, before anything
// converts it (answer.go, stage 2). So the bill does not depend on who
// wrote the answer nor on the client's protocol: the four ways a request is
// served - native or converted, the upstream's answer or the plugin's -
// bill what the native request relayed bills.
func TestBillIsTheSameHoweverTheAnswerIsServed(t *testing.T) {
	type served struct {
		name      string
		opts      []envOpt
		converted bool
		plugin    bool
	}
	ways := []served{
		{name: "native, relayed"},
		{name: "converted, relayed", opts: []envOpt{openAIClients}, converted: true},
		{name: "native, the plugin answers", opts: []envOpt{answeredByPlugin}, plugin: true},
		{name: "converted, the plugin answers", opts: []envOpt{openAIClients, answeredByPlugin}, converted: true, plugin: true},
	}
	for _, stream := range []bool{true, false} {
		var base *core.UsageRecord
		for _, w := range ways {
			name := fmt.Sprintf("%s, stream %v", w.name, stream)
			e := newEnv(t, w.opts...)
			var r result
			if w.converted {
				path, input := openAIConversionInput("openai.chat", stream)
				r = e.do(path, input, map[string]string{"authorization": "Bearer " + testKey})
			} else {
				r = e.messages(body(testModel, stream))
			}
			require.Equal(t, 200, r.status, "%s: %s", name, r.body)
			rec := e.record()
			require.True(t, rec.Success, name)
			if base == nil {
				base = rec
				require.True(t, rec.Billable, name)
				require.EqualValues(t, upInput, rec.Tokens.Input, name)
				require.EqualValues(t, upOutput, rec.Tokens.Output, name)
			}
			assert.Equal(t, base.Tokens, rec.Tokens, name)
			assert.Equal(t, base.Billable, rec.Billable, name)
			assert.Equal(t, base.UsageSemantics, rec.UsageSemantics, name)
			assert.Equal(t, base.Metrics, rec.Metrics, name)
			assert.Equal(t, base.UsageExtract, rec.UsageExtract, name)
			assert.Equal(t, "anthropic.messages", rec.UpstreamProtocol, name)

			// The record says who converted and who wrote the answer.
			if w.converted {
				require.NotNil(t, rec.Conversion, name)
				builtin := core.ConverterProvider{Provider: convert.ProviderCore}
				assert.Equal(t, &builtin, rec.Conversion.Inbound, name)
				assert.Equal(t, &builtin, rec.Conversion.Outbound, name)
			} else {
				assert.Nil(t, rec.Conversion, name)
			}
			if !w.plugin {
				assert.Nil(t, rec.Answer, name)
				assert.NotContains(t, rec.Anomalies(), core.AnomalyAnswer, name)
				continue
			}
			require.NotNil(t, rec.Answer, name)
			assert.Equal(t, core.AnswerSourcePlugin, rec.Answer.Source, name)
			assert.Equal(t, 200, rec.Answer.UpstreamStatus, name)
			assert.Positive(t, rec.Answer.UpstreamBytes, name)
			assert.Equal(t, rec.Answer.UpstreamBytes, rec.Answer.AnswerBytes, "%s: the test plugin hands the upstream's answer on", name)
			assert.Len(t, rec.Answer.UpstreamSHA256, 2*sha256.Size, name)
			if !w.converted {
				// The client got the plugin's bytes, which are the upstream's.
				sum := sha256.Sum256(r.body)
				assert.Equal(t, hex.EncodeToString(sum[:]), rec.Answer.UpstreamSHA256, name)
				assert.EqualValues(t, len(r.body), rec.Answer.UpstreamBytes, name)
			}
			assert.Contains(t, rec.Anomalies(), core.AnomalyAnswer, name)
		}
	}
}
