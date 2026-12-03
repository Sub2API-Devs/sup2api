package convert

import (
	"slices"
	"strconv"
	"strings"
)

// Reasoning between OpenAI efforts and Gemini thinkingConfig
// (CONVERT-MATRIX §9.4). Models before Gemini 3 take a thinking budget,
// later ones a thinking level.

// geminiModel returns a model name without the "models/" resource prefix.
func geminiModel(model string) string { return strings.TrimPrefix(model, "models/") }

// geminiThinkingStyle is how a model takes thinking configuration.
type geminiThinkingStyle int

const (
	// geminiNoThinking: Gemini 1.x and 2.0 take no thinkingConfig.
	geminiNoThinking geminiThinkingStyle = iota
	// geminiThinkingBudget: Gemini 2.5, and names of no Gemini version
	// (Gemma, custom names), take thinkingBudget.
	geminiThinkingBudget
	// geminiThinkingLevel: Gemini 3 and later take thinkingLevel.
	geminiThinkingLevel
)

// geminiLevelAliases are model aliases of no version that serve a model
// taking thinkingLevel.
var geminiLevelAliases = []string{"gemini-pro-latest", "gemini-flash-latest", "gemini-flash-lite-latest"}

// geminiThinkingStyleOf is the thinking style of a model: by its
// gemini-<major>.<minor> version, else by the alias table.
func geminiThinkingStyleOf(model string) geminiThinkingStyle {
	m := strings.ToLower(geminiModel(model))
	major, minor, versioned := geminiVersion(m)
	switch {
	case versioned && major >= 3, !versioned && slices.Contains(geminiLevelAliases, m):
		return geminiThinkingLevel
	case !versioned, major == 2 && minor >= 5:
		return geminiThinkingBudget
	}
	return geminiNoThinking
}

// geminiVersion reads the version of a gemini-<major>[.<minor>]-... model
// name; versioned is false for any other name.
func geminiVersion(m string) (major, minor int, versioned bool) {
	rest, ok := strings.CutPrefix(m, "gemini-")
	if !ok {
		return 0, 0, false
	}
	version, _, _ := strings.Cut(rest, "-")
	majorText, minorText, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(majorText)
	if err != nil {
		return 0, 0, false
	}
	minor, _ = strconv.Atoi(minorText)
	return major, minor, true
}

// geminiLegacy reports a model before Gemini 3: it takes no thinkingLevel,
// and no media in function responses.
func geminiLegacy(model string) bool { return geminiThinkingStyleOf(model) != geminiThinkingLevel }

// geminiPro reports a Pro model: Gemini 2.5 Pro cannot turn thinking off
// (its smallest budget is 128) and Gemini 3 Pro takes the levels low and
// high only.
func geminiPro(model string) bool { return strings.Contains(geminiModel(model), "-pro") }

// geminiBudgets are the thinking budgets of the OpenAI efforts; -1 asks for
// a dynamic budget.
var geminiBudgets = map[string]int64{"none": 0, "minimal": 0, "low": 1024, "medium": 8192, "high": 24576, "xhigh": -1}

const geminiProMinBudget = 128

// geminiLevels are the thinking levels from the lowest; geminiProLevels
// those Gemini 3 Pro takes.
var (
	geminiLevels    = []string{"minimal", "low", "medium", "high"}
	geminiProLevels = []string{"low", "high"}
)

// geminiThinking returns the thinkingConfig of a requested reasoning (nil:
// the model default) whose thoughts the client sees when visible; nil when
// there is nothing to configure. off is the path of an explicit "thinking
// off" (canonReq.reasoningOff), used when no reasoning is requested. Models
// before Gemini 3 take the client's token budget, clamped to the model's
// range, else the effort's; later ones a level (the effort follows the
// budget, budgetEffort). An effort Gemini has no counterpart for, or any
// reasoning asked of a model without thinking (1.x, 2.0), is a reasoning
// loss; the effort "none" is not, such a model does not think anyway.
func geminiThinking(model string, r *canonReasoning, off string, visible bool, l *losses) jobject {
	style := geminiThinkingStyleOf(model)
	if style == geminiNoThinking {
		if r != nil && r.effort != "none" {
			l.add(LossReasoning, r.path)
		}
		return nil
	}
	if r == nil && off != "" {
		r, visible = &canonReasoning{path: off, effort: "none"}, false
	}
	cfg := jobject{}
	if r != nil {
		budget, known := geminiBudgets[r.effort]
		switch {
		case !known:
			l.add(LossReasoning, r.path)
		case style == geminiThinkingBudget:
			if r.budget > 0 {
				lo, hi := geminiBudgetRange(model)
				budget = min(max(r.budget, lo), hi)
			}
			if budget == 0 && geminiPro(model) {
				budget = geminiProMinBudget
			}
			cfg["thinkingBudget"] = budget
		default:
			cfg["thinkingLevel"] = geminiLevel(model, r.effort)
		}
		visible = visible && r.effort != "none"
	}
	if visible {
		cfg["includeThoughts"] = true
	}
	if len(cfg) == 0 {
		return nil
	}
	return cfg
}

// geminiBudgetRange is the thinking budget a model before Gemini 3 takes
// when thinking is on: 2.5 Pro 128-32768, Flash-Lite 512-24576, Flash
// 1-24576 (ai.google.dev/gemini-api/docs/thinking).
func geminiBudgetRange(model string) (lo, hi int64) {
	m := geminiModel(model)
	switch {
	case geminiPro(m):
		return geminiProMinBudget, 32768
	case strings.Contains(m, "flash-lite"):
		return 512, 24576
	}
	return 1, 24576
}

// geminiLevel returns the thinking level the model takes nearest to an
// effort, rounding up: reasoning asked for is not cut.
func geminiLevel(model, effort string) string {
	levels := geminiLevels
	if geminiPro(model) {
		levels = geminiProLevels
	}
	want := slices.Index(geminiLevels, effort) // none: -1, xhigh: -1 too
	if effort == "xhigh" {
		want = len(geminiLevels) - 1
	}
	for _, lv := range levels {
		if slices.Index(geminiLevels, lv) >= want {
			return lv
		}
	}
	return levels[len(levels)-1]
}

// readGeminiThinking reads a Gemini client's thinkingConfig as an OpenAI
// effort: the level as is, a budget by size (0 turns thinking off and
// writes nothing, -1 is dynamic: medium). nil when no effort is given.
func readGeminiThinking(v any, path string, l *losses) (*canonReasoning, error) {
	o, err := jobj(v, path)
	if err != nil {
		return nil, err
	}
	camelize(o)
	keepOther(o, path, l, "thinkingBudget", "thinkingLevel", "includeThoughts")
	if x, ok := o["includeThoughts"]; ok {
		if _, err := jbool(x, path+".includeThoughts"); err != nil {
			return nil, err
		}
	}
	if x, ok := o["thinkingLevel"]; ok {
		p := path + ".thinkingLevel"
		s, err := jnonempty(x, p)
		if err != nil {
			return nil, err
		}
		if level := strings.ToLower(s); slices.Contains(geminiLevels, level) {
			return &canonReasoning{path: p, effort: level}, nil
		}
		return nil, cfail(p, "expected MINIMAL, LOW, MEDIUM or HIGH")
	}
	x, ok := o["thinkingBudget"]
	if !ok {
		return nil, nil
	}
	p := path + ".thinkingBudget"
	n, err := jint(x, p, -1, 1<<31-1)
	if err != nil || n == 0 {
		return nil, err
	}
	effort := "medium"
	if n > 0 {
		effort = geminiBudgetEffort(n)
	}
	return &canonReasoning{path: p, effort: effort}, nil
}

// geminiBudgetEffort maps a positive thinking budget to an effort.
func geminiBudgetEffort(n int64) string {
	switch {
	case n <= 1024:
		return "low"
	case n <= 8192:
		return "medium"
	}
	return "high"
}
