package canon

import "slices"

// clone returns a copy of the request a build may consume: every element
// a build stage rewrites, drops or marks taken is the copy's own. Values
// decoded from the client's JSON (schemas, parameter values) are shared:
// no stage writes into them.
func (c *Request) clone() *Request {
	out := *c
	out.System = cloneParts(c.System)
	out.Msgs = slices.Clone(c.Msgs)
	for i := range out.Msgs {
		out.Msgs[i].Parts = cloneParts(out.Msgs[i].Parts)
	}
	s := &out.Sampling
	for _, p := range []**Param{&s.Temperature, &s.TopP, &s.TopK, &s.Stop, &s.Seed, &s.PresencePenalty, &s.FrequencyPenalty, &s.ParallelToolCalls,
		&out.Service.Tier, &out.Service.CacheKey, &out.Service.SafetyIdentifier, &out.ReasoningSummary} {
		*p = clonePtr(*p)
	}
	out.Ext = slices.Clone(c.Ext)
	out.Format = clonePtr(c.Format)
	out.Reasoning = clonePtr(c.Reasoning)
	out.Tools = slices.Clone(c.Tools)
	for i := range out.Tools {
		out.Tools[i].Details = slices.Clone(out.Tools[i].Details)
	}
	if c.Choice != nil {
		choice := *c.Choice
		choice.Allowed = slices.Clone(choice.Allowed)
		out.Choice = &choice
	}
	if c.Embed != nil {
		embed := *c.Embed
		embed.Titles = slices.Clone(embed.Titles)
		out.Embed = &embed
	}
	if c.Output != nil {
		output := *c.Output
		output.Modalities = slices.Clone(output.Modalities)
		output.Image = clonePtr(output.Image)
		out.Output = &output
	}
	out.leftMedia = slices.Clone(c.leftMedia)
	out.customTools = nil
	return &out
}

func cloneParts(parts []Part) []Part {
	out := slices.Clone(parts)
	for i := range out {
		p := &out[i]
		p.Cache, p.Detail, p.Call = clonePtr(p.Cache), clonePtr(p.Detail), clonePtr(p.Call)
		if p.Result != nil {
			r := *p.Result
			r.Parts = cloneParts(r.Parts)
			p.Result = &r
		}
	}
	return out
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
