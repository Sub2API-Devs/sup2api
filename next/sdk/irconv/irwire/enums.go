package irwire

import (
	"github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// names pairs the values of a wire enum with the in-process ones. The
// zero value of the enum (unspecified) pairs with nothing.
type names[K comparable, E comparable] struct {
	toWire  map[K]E
	toCanon map[E]K
}

func pair[K comparable, E comparable](m map[K]E) names[K, E] {
	n := names[K, E]{toWire: m, toCanon: make(map[E]K, len(m))}
	for k, e := range m {
		n.toCanon[e] = k
	}
	return n
}

// wire is the enum value of k, unspecified for one the wire does not name.
func (n names[K, E]) wire(k K) E { return n.toWire[k] }

// canon is the in-process value of e; false for unspecified and for a value
// a newer version added.
func (n names[K, E]) canon(e E) (K, bool) {
	k, ok := n.toCanon[e]
	return k, ok
}

var (
	roles = pair(map[string]irv1.Message_Role{
		canon.RoleSystem:    irv1.Message_ROLE_SYSTEM,
		canon.RoleDeveloper: irv1.Message_ROLE_DEVELOPER,
		canon.RoleUser:      irv1.Message_ROLE_USER,
		canon.RoleAssistant: irv1.Message_ROLE_ASSISTANT,
		canon.RoleTool:      irv1.Message_ROLE_TOOL,
	})
	toolKinds = pair(map[string]irv1.ToolKind{
		canon.ToolFunction:  irv1.ToolKind_TOOL_KIND_FUNCTION,
		canon.ToolCustom:    irv1.ToolKind_TOOL_KIND_CUSTOM,
		canon.ToolWebSearch: irv1.ToolKind_TOOL_KIND_WEB_SEARCH,
	})
	choiceModes = pair(map[string]irv1.ToolChoice_Mode{
		canon.ChoiceAuto:     irv1.ToolChoice_MODE_AUTO,
		canon.ChoiceNone:     irv1.ToolChoice_MODE_NONE,
		canon.ChoiceRequired: irv1.ToolChoice_MODE_REQUIRED,
		canon.ChoiceTool:     irv1.ToolChoice_MODE_TOOL,
		canon.ChoiceAllowed:  irv1.ToolChoice_MODE_ALLOWED,
	})
	formats = pair(map[string]irv1.Format_Type{
		canon.FormatText:       irv1.Format_TYPE_TEXT,
		canon.FormatJSONObject: irv1.Format_TYPE_JSON_OBJECT,
		canon.FormatJSONSchema: irv1.Format_TYPE_JSON_SCHEMA,
	})
	efforts = pair(map[string]irv1.Reasoning_Effort{
		"none":    irv1.Reasoning_EFFORT_NONE,
		"minimal": irv1.Reasoning_EFFORT_MINIMAL,
		"low":     irv1.Reasoning_EFFORT_LOW,
		"medium":  irv1.Reasoning_EFFORT_MEDIUM,
		"high":    irv1.Reasoning_EFFORT_HIGH,
		"xhigh":   irv1.Reasoning_EFFORT_XHIGH,
		"max":     irv1.Reasoning_EFFORT_MAX,
	})
	summaries = pair(map[string]irv1.Reasoning_Summary{
		"auto":     irv1.Reasoning_SUMMARY_AUTO,
		"concise":  irv1.Reasoning_SUMMARY_CONCISE,
		"detailed": irv1.Reasoning_SUMMARY_DETAILED,
	})
	customFormats = pair(map[string]irv1.CustomFormat_Type{
		"text":    irv1.CustomFormat_TYPE_TEXT,
		"grammar": irv1.CustomFormat_TYPE_GRAMMAR,
	})
	lossCategories = pair(map[string]irv1.Loss_Category{
		string(canon.LossTool):      irv1.Loss_CATEGORY_TOOL,
		string(canon.LossReasoning): irv1.Loss_CATEGORY_REASONING,
		string(canon.LossImage):     irv1.Loss_CATEGORY_IMAGE,
		string(canon.LossOther):     irv1.Loss_CATEGORY_OTHER,
	})
	blockKinds = pair(map[canon.BlockKind]irv1.BlockStart_Type{
		canon.BlockText:      irv1.BlockStart_TYPE_TEXT,
		canon.BlockReasoning: irv1.BlockStart_TYPE_THINKING,
		canon.BlockToolCall:  irv1.BlockStart_TYPE_TOOL_CALL,
		canon.BlockRefusal:   irv1.BlockStart_TYPE_REFUSAL,
		canon.BlockImage:     irv1.BlockStart_TYPE_IMAGE,
		canon.BlockOpaque:    irv1.BlockStart_TYPE_OPAQUE,
		canon.BlockEmbedding: irv1.BlockStart_TYPE_EMBEDDING,
	})
	// tasks and imageRoles pair their zero values too: the zero value of
	// the wire means the in-process one.
	tasks = pair(map[canon.Task]irv1.Task{
		canon.TaskGenerate: irv1.Task_TASK_GENERATE,
		canon.TaskEmbed:    irv1.Task_TASK_EMBED,
		canon.TaskCount:    irv1.Task_TASK_COUNT,
	})
	imageRoles = pair(map[canon.ImageRole]irv1.Image_Role{
		canon.ImageInput: irv1.Image_ROLE_INPUT,
		canon.ImageMask:  irv1.Image_ROLE_MASK,
	})
	finishReasons = pair(map[canon.FinishReason]irv1.Finish_Reason{
		canon.FinishStop:    irv1.Finish_REASON_STOP,
		canon.FinishToolUse: irv1.Finish_REASON_TOOL,
		canon.FinishLength:  irv1.Finish_REASON_LENGTH,
		canon.FinishFilter:  irv1.Finish_REASON_FILTER,
	})
)
