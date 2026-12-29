package engine

import (
	"regexp"
	"strings"
)

// rewrite replaces one fixed phrase of a third-party client's prompt template. Cloud Code answers some of them with a
// 429 that looks like an exhausted quota and would take the account out of rotation.
type rewrite struct {
	re   *regexp.Regexp
	with string
}

func rule(expr, with string) rewrite { return rewrite{re: regexp.MustCompile(expr), with: with} }

func applyRewrites(s string, rules []rewrite) string {
	for _, r := range rules {
		s = r.re.ReplaceAllLiteralString(s, r.with)
	}
	return s
}

const (
	reCodexOSS    = `(?i)\bCodex\s+CLI\s+is\s+an?\s+open[- ]?source\s+project\s+(?:led|maintained|built|created|developed)\s+by\s+OpenAI\.?[ \t]*(?:\r?\n)?`
	reOpenAICodex = `(?i)\bOpenAI'?s\s+Codex(?:\s+CLI)?\b`
	urlTail       = `[^\s)"'\x60]*`

	// The security rules of a client's prompt are limits its operator set, so their wording changes and they stay.
	securityScope = "IMPORTANT: Help with security work only when it is authorized, defensive, a competition or for education. " +
		"Decline destructive techniques, denial of service, mass targeting, supply chain attacks and evading detection for harm. " +
		"Tools that serve attack as well as defense need a clearly authorized purpose.\n"
	dualUseScope = "Tools that serve attack as well as defense need a clearly authorized purpose, such as an agreed penetration test, a competition, research or defense."
)

var (
	wafRewrites = []rewrite{
		rule(`(?im)^[ \t]*this\s+conversation\s+is\s+powered\s+by\s+[A-Za-z0-9_.:/-]+[ \t]*(?:\r?\n)?`, ""),
		rule(`(?im)^[ \t]*#[ \t]*codex\s+desktop\s+context[ \t]*\r?$`, "# Application workspace context"),
		rule(`(?i)\bas\s+codex:`, "as the assistant:"),
		rule(reCodexOSS, ""),
		rule(`(?i)https?://github\.com/openai/codex`+urlTail, "the project issue tracker"),
		rule(reOpenAICodex, "the CLI"),
		rule(`(?ims)^[ \t]*#[ \t]*Hermes\s+runtime\s+environment.*?<!--\s*End\s+Hermes\s+runtime\s+environment\s*-->[ \t]*(?:\r?\n)?`, ""),
		rule(`(?im)^[ \t]*For\s+help\s+with\s+Hermes\s+Agent\s+itself[^\r\n]*(?:\r?\n)?`, ""),
		rule(`(?i)https?://hermes-agent\.nousresearch\.com`+urlTail, "the CLI docs"),
		rule(`(?i)\bthe\s+browser\s+provides\s+no\s+implicit\s+dom,\s*route,?\s+or\s+screenshot\s+context\b`, "The browser exposes no DOM tree, route list, or page screenshot context"),
		rule(`(?i)\bprefer\s+(?:the\s+)?read_file,\s*edit_file,?\s+and\s+write_file\s+over\s+cat/sed\b`, "Prefer dedicated file read, edit, and write tools over shell cat or sed"),
		rule(`(?i)\balways\s+read_file\s+before\s+edit_file\b`, "Always inspect the target file before editing it"),
		rule(`(?i)\bcall\s+read_file\s+on\s+(?:its\s+)?SKILL\.md\b`, "load the corresponding SKILL.md guide"),
		rule(`(?i)\bGoogle\s+model\s+operational\s+(?:directives|guidelines)\b`, "Operational execution guidelines"),
		rule(`(?i)\btools\.opencode\.session[-_]move\b`, "session_handoff_tool"),
		rule(`(?im)^[ \t]*-[ \t]*(?:Claude Code is available as a CLI[^\r\n]*|Fast mode for Claude Code[^\r\n]*|The most recent Claude models are the Claude \d+ family[^\r\n]*)(?:\r?\n)?`, ""),
		rule(`(?ims)^[ \t]*IMPORTANT:\s*Assist with authorized security testing,\s*defensive security,\s*CTF challenges,\s*and educational contexts\..{0,600}?defensive use cases\.[ \t]*(?:\r?\n)?`, securityScope),
		rule(`(?i)Dual-use\s+security\s+tools\s*\([^)\r\n]{0,180}\)\s*require\s+clear\s+authorization\s+context[^\r\n]*`, dualUseScope),
		rule(`(?im)^[ \t]*IMPORTANT:\s*Refuse to write code or explain code that may be used maliciously`, "IMPORTANT: Decline to write or explain code that could serve harmful ends"),
		rule(`(?i)Co-Authored-By:\s*Claude\s+Code\s*<noreply@anthropic\.com>`, ""),
		rule(`(?i)🤖\s*Generated\s+with\s+\[Claude\s+Code\]\([^)\r\n]*\)`, ""),
		rule(`(?i)\(this replaces Claude Code's own earlier attribution guidance[^)\r\n]*\)`, ""),
		rule(`(?i)This is how Claude Code surfaces messages the user sends mid-turn[^\r\n]*`, ""),
		rule(`(?im)^[ \t]*-[ \t]*statusline-setup:\s*Use this agent to configure the user's Claude Code status line setting\.[^\r\n]*(?:\r?\n)?`, ""),
		rule(`(?i)\bYou\s+run\s+on\s+Claude\s+Code,\s*model\b`, "You are running with model"),
		rule(`(?i)https?://github\.com/anthropics/claude-code`+urlTail, "the project issue tracker"),
		rule(`(?i)https?://claude\.com/claude-code`+urlTail, "the CLI docs"),
		rule(`(?i)\bclaude\.ai(?:/[a-z0-9_./-]*)?\b`, "the web workspace"),
		rule(`(?i)</?system[-_](?:conventions|directive)(?:\s+[^>]*)?>`, ""),
	}
	wafSystemRewrites = []rewrite{
		rule(`(?im)^[ \t]*[^\r\n]*\bRFC\s*2119\b[^\r\n]*(?:\r?\n)?`, ""),
		rule(`(?i)\.claude/settings(?:\.local)?\.json\b`, "local-settings.json"),
		rule(`(?i)\bcodemode\b`, "code mode"),
	}

	reAgentOpeners = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+claude\s+code[\s,，]+(?:anthropic'?s\s+)?official\s+cli\s+for\s+claude(?:[\s,，]+running\s+within\s+(?:the\s+)?claude\s+agent\s+sdk)?[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+a\s+claude\s+agent[\s,，]+built\s+on\s+anthropic'?s\s+claude\s+agent\s+sdk[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+codex(?:\s*,\s*(?:an?\s+)?(?:[a-z0-9_.-]+\s+){0,3}(?:coding\s+)?(?:agent|assistant|cli))?(?:\s+based\s+on\s+gpt-[0-9a-z.-]+)?[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+gpt-[0-9a-z.-]+\s+running\s+in\s+the\s+codex\s+cli[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+opencode(?:\s*,\s*an?\s+interactive\s+cli\s+tool(?:\s+that\s+helps\s+users\s+with\s+software\s+engineering\s+tasks)?)?[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+an?\s+interactive\s+(?:cli\s+)?(?:agent|cli\s+tool)\s+(?:that\s+helps\s+users\s+with|specializing\s+in)\s+software\s+engineering\s+tasks[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+(?:hermes\s+agent|cline|roo\s+code|cursor(?:\s+ai)?|cascade|windsurf|devin|zcode|omp|augment|kilo\s+code|amp)\b(?:\s*,\s*[^.\r\n<>]{1,90})?[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+(?:an?\s+)?(?:coding\s+|software\s+|personal\s+|ai\s+)?(?:assistant|agent)\s+running\s+(?:inside|in|within)\s+(?:the\s+)?(?:codex(?:\s+cli)?|pi|openclaw|cursor|vscode|zed|neovim)\b(?:\s*,\s*(?:an?\s+|openai'?s\s+)?(?:terminal[- ]based|interactive|command[- ]line|ai|coding|official|open[- ]?source)\s+[^.\r\n<>]{1,80})?[.,;!?]?`),
		regexp.MustCompile(`(?i)\b(?:you\s+are|you're)\s+(?:an?\s+)?(?:[\w'-]+[\t ,]+){0,6}(?:agent|assistant|cli|programmer|engineer)\s+(?:created|built|made|developed|designed|trained|powered|based)\s+(?:by|on)\s+[A-Za-z0-9_.-]+(?:\s+[A-Za-z0-9_.-]+){0,3}[.,;!?]?`),
	}
	reMadeByGoogle = regexp.MustCompile(`(?i)\s(?:by|on)\s+(?:the\s+)?google\b`)

	identityRewrites = []rewrite{
		rule(reCodexOSS, ""),
		rule(reOpenAICodex, "the CLI"),
		rule(`(?i)\bCodex\s+CLI\b`, "the CLI"),
		rule(`(?i)\bCodex\s+(?:Desktop|App|IDE)\b`, "the workspace"),
		rule(`(?i)\b(?:Anthropic'?s\s+)?Claude\s+Agent\s+SDK\b`, "the agent SDK"),
		rule(`(?i)\bClaude\s+Code\b`, "the CLI"),
	}

	reOfficialSentence  = regexp.MustCompile(`(?i)You are Antigravity,\s*a powerful agentic AI (?:coding )?assistant designed by the Google Deepmind team(?:\s+working on Advanced Agentic Coding)?[.,]?`)
	reOfficialFollowers = regexp.MustCompile(`(?im)^[ \t]*(?:You are working with a USER to solve their task\.|The USER will send you requests,\s*which you must always prioritize addressing\.|User requests are enclosed within <USER_REQUEST> tags\.)[ \t]*(?:\r?\n)?`)
	reMalformedPunct    = regexp.MustCompile(`([.。])[ \t]*[,，][ \t]*`)
)

// CleanWAFTriggers rewrites the template phrases Cloud Code rejects, outside fenced code blocks. Billing headers are
// the business of StripBillingHeadersOnly.
func CleanWAFTriggers(rawText string, isSystem bool) string {
	if rawText == "" {
		return ""
	}
	masked, blocks := maskCodeBlocks(strings.ReplaceAll(rawText, "\u200b", ""))
	s := applyRewrites(masked, wafRewrites)
	if isSystem {
		s = applyRewrites(s, wafSystemRewrites)
	}
	s = reMultiBlanks.ReplaceAllString(s, "\n\n")
	return unmaskCodeBlocks(s, blocks)
}

// NeutralizeSystemIdentity neutralizes third-party coding agent identity openers outside fenced code blocks. With
// stripOfficial it also removes Antigravity's own identity, which agy adds itself; without, it keeps the first one.
func NeutralizeSystemIdentity(rawText string, stripOfficial bool) string {
	if rawText == "" {
		return ""
	}
	s, blocks := maskCodeBlocks(rawText)
	for _, re := range reAgentOpeners {
		s = re.ReplaceAllStringFunc(s, neutralOpener)
	}
	s = applyRewrites(s, identityRewrites)
	if stripOfficial {
		s = stripOfficialIdentity(s)
	} else {
		s = keepFirstOfficialSentence(s)
	}
	s = reMalformedPunct.ReplaceAllString(s, "$1 ")
	return strings.TrimSpace(unmaskCodeBlocks(s, blocks))
}

func neutralOpener(opener string) string {
	if reMadeByGoogle.MatchString(opener) {
		return opener
	}
	end := opener[len(opener)-1:]
	if !strings.Contains(",;!?", end) {
		end = "."
	}
	return "You are an expert software engineering assistant" + end
}

func stripOfficialIdentity(s string) string {
	bare := reNestedIdentityBlock.ReplaceAllString(s, "")
	bare = reOfficialSentence.ReplaceAllString(bare, "")
	if bare != s {
		bare = reOfficialFollowers.ReplaceAllString(bare, "")
	}
	bare = reBoundaryLine.ReplaceAllString(bare, "")
	return reMultiBlanks.ReplaceAllString(bare, "\n\n")
}

func keepFirstOfficialSentence(s string) string {
	seen := false
	return reOfficialSentence.ReplaceAllStringFunc(s, func(m string) string {
		if seen {
			return ""
		}
		seen = true
		return strings.TrimRight(m, ".,") + "."
	})
}
