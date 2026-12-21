package wiredisguise

import (
	"strconv"

	"github.com/tidwall/gjson"
)

type fieldOrder struct {
	keys []string
	rank map[string]int
}

func newFieldOrder(keys ...string) fieldOrder {
	m := make(map[string]int, len(keys))
	for i, k := range keys {
		m[k] = i
	}
	return fieldOrder{keys: keys, rank: m}
}

// httpFieldOrder matches ResponsesApiRequest (codex-rs/codex-api/src/common.rs).
var httpFieldOrder = newFieldOrder(
	"model",
	"stream",
	"service_tier",
	"input",
	"tools",
	"tool_choice",
	"parallel_tool_calls",
	"reasoning",
	"store",
	"stream_options",
	"include",
	"prompt_cache_key",
	"prompt_cache_options",
	"text",
	"client_metadata",
	"access_programs",
	"request_country",
)

// wsFieldOrder matches ResponsesWsRequest::ResponseCreate (#[serde(tag = "type")])
// wrapping ResponseCreateWsRequest (codex-rs/codex-api/src/common.rs).
var wsFieldOrder = newFieldOrder(
	"type",
	"model",
	"stream",
	"service_tier",
	"previous_response_id",
	"input",
	"tools",
	"tool_choice",
	"parallel_tool_calls",
	"reasoning",
	"store",
	"stream_options",
	"include",
	"prompt_cache_key",
	"prompt_cache_options",
	"text",
	"generate",
	"client_metadata",
	"access_programs",
	"request_country",
)

func (o *fieldOrder) applyWithStashed(src, inputOverride []byte, stashed map[string][]byte) []byte {
	parsed := parseBytesReadOnly(src)
	if !parsed.IsObject() {
		return src
	}

	known := make([][]byte, len(o.keys))
	alreadyOrdered := len(inputOverride) == 0 && len(stashed) == 0
	prevRank := -1

	parsed.ForEach(func(k, v gjson.Result) bool {
		key := k.Str
		if rank, ok := o.rank[key]; ok {
			valSlice := sliceOfResult(src, v)
			if key == "input" && len(inputOverride) > 0 {
				valSlice = inputOverride
			} else if raw, ok := stashed[key]; ok {
				valSlice = raw
			}
			if rank < prevRank {
				alreadyOrdered = false
			}
			prevRank = rank
			known[rank] = valSlice
		} else {
			alreadyOrdered = false
		}
		return true
	})
	if len(inputOverride) > 0 {
		known[o.rank["input"]] = inputOverride
	}
	if r := o.rank["reasoning"]; len(known[r]) == 0 {
		known[r] = []byte("null")
		alreadyOrdered = false
	}
	if alreadyOrdered {
		return src
	}

	exactCap := 2
	nFields := 0
	for i, key := range o.keys {
		if val := known[i]; len(val) > 0 {
			exactCap += len(key) + 3 + len(val)
			nFields++
		}
	}
	if nFields > 1 {
		exactCap += nFields - 1
	}

	out := make([]byte, 0, exactCap)
	out = append(out, '{')
	first := true
	for i, key := range o.keys {
		val := known[i]
		if len(val) == 0 {
			continue
		}
		if !first {
			out = append(out, ',')
		}
		first = false
		out = strconv.AppendQuote(out, key)
		out = append(out, ':')
		out = append(out, val...)
	}
	out = append(out, '}')
	return out
}
