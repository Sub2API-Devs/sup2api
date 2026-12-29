package grok

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/google/uuid"
)

// NewAgentID returns a new agent ID the way the official client makes the one of a device: a UUID v5 of a hash.
func NewAgentID() string {
	var entropy [32]byte
	_, _ = rand.Read(entropy[:])
	seed := sha256.Sum256(entropy[:])
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(hex.EncodeToString(seed[:]))).String()
}

// ConversationGroupID returns the ID that a conversation shares with its sub-agents. The official client derives it from
// the root conversation, and every conversation of the Hub is a root.
func ConversationGroupID(convID string) string {
	if convID == "" {
		return ""
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("xai:grok-build:conversation-group:"+convID)).String()
}

// NormalizeAgentID returns s in lower case, and whether it is a UUID. Any version passes: the official client's own
// are v5, those of earlier releases v4.
func NormalizeAgentID(s string) (string, bool) {
	s = strings.TrimSpace(s)
	id, err := uuid.Parse(s)
	if len(s) != 36 || err != nil || id.Variant() != uuid.RFC4122 {
		return "", false
	}
	return id.String(), true
}
