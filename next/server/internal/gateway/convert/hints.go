package convert

import (
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// What the core's converters cannot carry, said once for the console
// (design #25 §H.2 lossy_hints; the mappings are CONVERT-MATRIX §9). A hint
// describes the pair, not a request: what a request loses is found when it
// is converted and judged by the loss policy.

func hint(en, zh string) core.LocalizedText { return core.LocalizedText{"en": en, "zh": zh} }

var (
	hintChatSampling = hint("stop, seed, the penalties and logit_bias have no equivalent in the Responses API",
		"stop、seed、penalty、logit_bias 等采样参数在 Responses API 里没有对应项")
	hintImages = hint("one image per request (n = 1), returned as b64_json only",
		"每次请求只出一张图（n = 1），只支持 b64_json 返回")
	hintReasoning = hint("reasoning content and signatures of another platform are not sent upstream",
		"其他平台的推理内容和签名不会发给上游")
	hintHostedTools = hint("tools hosted by the client's platform (web search, code execution and the like) are not carried over",
		"客户端平台的托管工具（联网搜索、代码执行等）无法带到上游")
	hintCacheControl = hint("cache_control marks are dropped", "cache_control 缓存标记会被丢弃")
)

// lossyHints are the hints of the pair from -> to served by the core's
// converters: a transition converter's own, else what crossing the two
// platforms costs.
func lossyHints(from, to string) []core.LocalizedText {
	switch {
	case from == protocolChat && to == protocolResponses:
		return []core.LocalizedText{hintChatSampling}
	case from == protocolImages || from == protocolImagesEdit:
		return []core.LocalizedText{hintImages}
	}
	fp, tp := canon.PlatformOf(from), canon.PlatformOf(to)
	if fp == tp {
		return nil
	}
	out := []core.LocalizedText{hintReasoning, hintHostedTools}
	if fp == "anthropic" {
		out = append(out, hintCacheControl)
	}
	return out
}
