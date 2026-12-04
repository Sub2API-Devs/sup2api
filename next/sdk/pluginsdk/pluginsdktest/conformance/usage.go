package conformance

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// usageRules are the rules the host reads the usage of a protocol's answers
// by: the account type's override for the protocol, else the endpoint's,
// else the platform's.
func usageRules(ap manifest.AccountPlatform, ep *manifest.Endpoint, pf *manifest.Platform, protocol string) manifest.UsageRules {
	if u, ok := ap.Usage[protocol]; ok {
		return u
	}
	if ep.Usage != nil {
		return *ep.Usage
	}
	return pf.Usage
}

// readUsage is the tokens the rules read from an answer, summed over the
// token fields: what tells an answer that carries its usage from one that
// does not. The host's accounting of each field is the host's.
func readUsage(rules manifest.UsageRules, stream bool, body []byte) int64 {
	if !stream {
		if rules.JSON == nil {
			return 0
		}
		return mappedTokens(rules.JSON.Map, body)
	}
	var total int64
	for _, ev := range canon.ParseSSE(body) {
		name := ev.Name
		if name == "" {
			name = gjson.GetBytes(ev.Data, "type").String()
		}
		for _, rule := range rules.SSE {
			if rule.Event == "" || rule.Event == name {
				total += mappedTokens(rule.Map, ev.Data)
			}
		}
	}
	return total
}

// mappedTokens sums the numeric fields a usage map reads from doc; a path
// "a+b" sums several.
func mappedTokens(m map[string]string, doc []byte) int64 {
	var total int64
	for field, paths := range m {
		if field == manifest.UsageModel {
			continue
		}
		for _, path := range strings.Split(paths, "+") {
			if r := gjson.GetBytes(doc, strings.TrimSpace(path)); r.Type == gjson.Number {
				total += r.Int()
			}
		}
	}
	return total
}
