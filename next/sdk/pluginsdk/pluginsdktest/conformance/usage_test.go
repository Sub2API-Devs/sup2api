package conformance

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// The usage a conformance check reads sums the filter-sum form the way the
// host does, not as the array gjson would read it.
func TestMappedTokensFilterSum(t *testing.T) {
	doc := []byte(`{"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":1300,
		"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":10},{"modality":"IMAGE","tokenCount":1290},{"modality":"IMAGE","tokenCount":2},{"modality":"IMAGE"}],
		"promptTokensDetails":[{"modality":"TEXT","tokenCount":9}],
		"cacheTokensDetails":{"first":{"modality":"IMAGE","tokenCount":7}}}}`)
	const image = `usageMetadata.candidatesTokensDetails.#(modality=="IMAGE")#.tokenCount`
	for _, c := range []struct {
		name string
		m    map[string]string
		want int64
	}{
		{"filter sum", map[string]string{manifest.UsageImageOutputTokens: image}, 1292},
		{"in a sum", map[string]string{manifest.UsageOutputTokens: "usageMetadata.promptTokenCount + " + image}, 1301},
		{"no match", map[string]string{manifest.UsageImageInputTokens: `usageMetadata.promptTokensDetails.#(modality=="IMAGE")#.tokenCount`}, 0},
		{"not an array", map[string]string{manifest.UsageImageInputTokens: `usageMetadata.promptTokenCount.#(modality=="IMAGE")#.tokenCount`}, 0},
		{"array path names an object", map[string]string{manifest.UsageImageInputTokens: `usageMetadata.cacheTokensDetails.#(modality=="IMAGE")#.tokenCount`}, 0},
		{"plain paths", map[string]string{manifest.UsageInputTokens: "usageMetadata.promptTokenCount", manifest.UsageOutputTokens: "usageMetadata.candidatesTokenCount", manifest.UsageModel: "modelVersion"}, 1309},
	} {
		if got := mappedTokens(c.m, doc); got != c.want {
			t.Errorf("%s: mappedTokens = %d, want %d", c.name, got, c.want)
		}
	}
}
