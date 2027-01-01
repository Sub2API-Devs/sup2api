package clientsim

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
)

// conversationNames are the identifiers a client itself gave its conversation.
// Keys inferred from the prompt are left out: the handshake only saw a sample of it.
type conversationNames struct {
	thread       string
	session      string
	cacheKey     string
	conversation string
	parentThread string
	subagent     string
}

func namesOf(env wiredisguise.InboundEnvelope) conversationNames {
	n := conversationNames{
		thread:       strings.TrimSpace(env.ClientThr),
		session:      strings.TrimSpace(env.ClientSess),
		cacheKey:     strings.TrimSpace(env.ClientPCK),
		parentThread: strings.TrimSpace(env.RawParentThread),
		subagent:     strings.TrimSpace(env.Subagent),
	}
	if strings.HasPrefix(env.ExternalSessKey, "ext_conv:") {
		n.conversation = env.ExternalSessKey
	}
	return n
}

// leaves reports whether a request named n belongs to another thread than the
// conversation named held. The most specific identifier both carry decides; a
// request that names nothing stays.
func (n conversationNames) leaves(held conversationNames) bool {
	if differs(n.parentThread, held.parentThread) || differs(n.subagent, held.subagent) {
		return true
	}
	for _, pair := range [][2]string{
		{n.thread, held.thread},
		{n.session, held.session},
		{n.cacheKey, held.cacheKey},
		{n.conversation, held.conversation},
	} {
		if pair[0] != "" && pair[1] != "" {
			return differs(pair[0], pair[1])
		}
	}
	explicit, known := cmp.Or(n.thread, n.session), cmp.Or(held.thread, held.session, held.cacheKey)
	return known != "" && differs(explicit, known)
}

func differs(named, held string) bool {
	return named != "" && !strings.EqualFold(named, held)
}

// learn adds the identifiers of a request that stayed in the conversation.
func (n *conversationNames) learn(seen conversationNames) {
	*n = conversationNames{
		thread:       cmp.Or(seen.thread, n.thread),
		session:      cmp.Or(seen.session, n.session),
		cacheKey:     cmp.Or(seen.cacheKey, n.cacheKey),
		conversation: cmp.Or(seen.conversation, n.conversation),
		parentThread: cmp.Or(seen.parentThread, n.parentThread),
		subagent:     cmp.Or(seen.subagent, n.subagent),
	}
}

// opensUnnamedConversation reports a handshake made for a prewarm that names no
// conversation. Its bytes are the same for every conversation of the caller, so
// they must not select a session.
func opensUnnamedConversation(req UpstreamInput, env wiredisguise.InboundEnvelope) bool {
	return req.WebSocket && req.Handshake == nil && env.IsPrewarm && !env.IsProbe && namesOf(env) == conversationNames{}
}

// heldLineage is what a request takes over from the handshake of its connection:
// nil when there is none or the request names another conversation. The
// handshake's own turn always stays, since the handshake was made for it.
func heldLineage(req UpstreamInput, env wiredisguise.InboundEnvelope) *wiredisguise.LineageOverride {
	if req.Handshake == nil || (!req.ReplaceActiveTurn && namesOf(env).leaves(req.Handshake.names)) {
		return nil
	}
	return req.Handshake.ToLineageOverride(req.ReplaceActiveTurn)
}

func heldThread(held *wiredisguise.LineageOverride) *simstate.HeldThread {
	if held == nil {
		return nil
	}
	return &simstate.HeldThread{
		ThreadID:       held.ThreadID,
		SessionID:      cmp.Or(held.HeaderSessionID, held.SessionID),
		ParentThreadID: held.ParentThreadID,
	}
}

func heldPromptCacheKey(held *wiredisguise.LineageOverride) string {
	if held == nil {
		return ""
	}
	return held.PromptCacheKey
}

// pinsWholeLineage reports whether req also keeps the window, parent and subagent
// of its handshake: a later turn of a client that names its conversation states
// them itself.
func pinsWholeLineage(req UpstreamInput, env wiredisguise.InboundEnvelope) bool {
	return req.held != nil && (req.ReplaceActiveTurn || env.ClientOwnerKey == "")
}
