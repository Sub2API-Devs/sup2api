package convert

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// sdk/irconv/canon holds the types of this package's IR under exported
// names, for the wire mapping (sdk/irconv/irwire) until the protocol units
// move there and use them. Until then the two are kept the same by hand:
// a field added, removed or renamed here must be there too (and mapped in
// irwire, whose round trip test fails on a canon field no fixture sets).
func TestCanonMirrorsTheIR(t *testing.T) {
	// What differs on purpose. only: fields of one side alone; renamed:
	// this package's name → canon's.
	type diff struct {
		onlyHere, onlyCanon []string
		renamed             map[string]string
	}
	pairs := []struct {
		here, there any
		diff
	}{
		// resp is this package's response-side state, not part of the IR;
		// leftMedia what the parse left out of it, kept for the count.
		// LastIsTurn is what the wire carries and a plugin's parse sets:
		// here the platform stands for it (lastIsTurn).
		{canonReq{}, canon.Request{}, diff{onlyHere: []string{"resp", "leftmedia"}, onlyCanon: []string{"lastisturn"}}},
		// taken is the builders' bookkeeping.
		{canonParam{}, canon.Param{}, diff{onlyHere: []string{"taken"}}},
		{canonSampling{}, canon.Sampling{}, diff{}},
		{canonService{}, canon.Service{}, diff{}},
		{canonExt{}, canon.Ext{}, diff{renamed: map[string]string{"canonparam": "param"}}},
		{canonMsg{}, canon.Message{}, diff{onlyCanon: []string{"upstreamid"}}},
		{canonPart{}, canon.Part{}, diff{}},
		{Signer{}, canon.Signer{}, diff{}},
		{canonCall{}, canon.Call{}, diff{}},
		{canonResult{}, canon.Result{}, diff{}},
		{canonFormat{}, canon.Format{}, diff{renamed: map[string]string{"typ": "type"}}},
		{canonReasoning{}, canon.Reasoning{}, diff{}},
		{canonTool{}, canon.Tool{}, diff{}},
		{canonChoice{}, canon.Choice{}, diff{}},
		{Msg{}, canon.Msg{}, diff{}},
		{Block{}, canon.Block{}, diff{}},
		{Citation{}, canon.Citation{}, diff{}},
		{Finish{}, canon.Finish{}, diff{}},
		{Usage{}, canon.Usage{}, diff{}},
		{Delta{}, canon.Delta{}, diff{}},
		{UpstreamError{}, canon.UpstreamError{}, diff{}},
		{Loss{}, canon.Loss{}, diff{}},
	}
	// fields lists a struct's fields as "name kind", names in lower case
	// (this package's are unexported).
	fields := func(v any, skip []string, renamed map[string]string) []string {
		typ := reflect.TypeOf(v)
		var out []string
		for i := range typ.NumField() {
			name := strings.ToLower(typ.Field(i).Name)
			if slices.Contains(skip, name) {
				continue
			}
			if to, ok := renamed[name]; ok {
				name = to
			}
			out = append(out, name+" "+typ.Field(i).Type.Kind().String())
		}
		slices.Sort(out)
		return out
	}
	for _, p := range pairs {
		here, there := fields(p.here, p.onlyHere, p.renamed), fields(p.there, p.onlyCanon, nil)
		if !slices.Equal(here, there) {
			t.Errorf("%T and %T differ:\n here: %v\ncanon: %v", p.here, p.there, here, there)
		}
	}

	// The constants the two share by value.
	for here, there := range map[any]any{
		partText: canon.PartText, partRefusal: canon.PartRefusal, partImage: canon.PartImage, partFile: canon.PartFile,
		partToolCall: canon.PartToolCall, partToolResult: canon.PartToolResult, partThinking: canon.PartThinking,
		BlockText: canon.BlockText, BlockReasoning: canon.BlockReasoning, BlockToolCall: canon.BlockToolCall,
		BlockRefusal: canon.BlockRefusal, BlockImage: canon.BlockImage, BlockOpaque: canon.BlockOpaque,
		FinishStop: canon.FinishStop, FinishToolUse: canon.FinishToolUse, FinishLength: canon.FinishLength, FinishFilter: canon.FinishFilter,
		DeltaStart: canon.DeltaStart, DeltaBlockStart: canon.DeltaBlockStart, DeltaText: canon.DeltaText, DeltaReasoning: canon.DeltaReasoning,
		DeltaReasoningState: canon.DeltaReasoningState, DeltaSealed: canon.DeltaSealed, DeltaArgs: canon.DeltaArgs, DeltaCitation: canon.DeltaCitation,
		DeltaBlockStop: canon.DeltaBlockStop, DeltaUsage: canon.DeltaUsage, DeltaFinish: canon.DeltaFinish, DeltaError: canon.DeltaError,
	} {
		if reflect.ValueOf(here).Uint() != reflect.ValueOf(there).Uint() {
			t.Errorf("%T %v is %v in canon", here, here, there)
		}
	}
	for _, p := range [][2]string{
		{roleSystem, canon.RoleSystem}, {roleDeveloper, canon.RoleDeveloper}, {roleUser, canon.RoleUser}, {roleAssistant, canon.RoleAssistant}, {roleTool, canon.RoleTool},
		{ToolFunction, canon.ToolFunction}, {ToolCustom, canon.ToolCustom},
		{platformOpenAI, canon.PlatformOpenAI}, {platformAnthropic, canon.PlatformAnthropic}, {platformGemini, canon.PlatformGemini},
		{string(LossTool), string(canon.LossTool)}, {string(LossReasoning), string(canon.LossReasoning)}, {string(LossImage), string(canon.LossImage)}, {string(LossOther), string(canon.LossOther)},
	} {
		if p[0] != p[1] {
			t.Errorf("%q is %q in canon", p[0], p[1])
		}
	}
	// The names of the typed params are the ones the wire mapping knows.
	want := []string{canon.ParamTemperature, canon.ParamTopP, canon.ParamTopK, canon.ParamStop, canon.ParamSeed, canon.ParamPresencePenalty, canon.ParamFrequencyPenalty,
		canon.ParamParallelToolCalls, canon.ParamServiceTier, canon.ParamCacheKey, canon.ParamSafetyIdentifier, canon.ParamReasoningSummary}
	if !slices.Equal(typedParams, want) {
		t.Errorf("typedParams %v, canon has %v", typedParams, want)
	}
}
