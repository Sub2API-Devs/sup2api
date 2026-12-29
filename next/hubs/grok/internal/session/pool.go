package session

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// SweepInterval is how often Sweep should run.
const SweepInterval = 10 * time.Minute

// Store holds the conversations of every account.
type Store struct {
	kv    *memoryKV
	clock func() time.Time
}

// Open loads the saved state from Valkey, where seal keeps it unreadable. A nil clock means time.Now.
func Open(ctx context.Context, db persistence, seal Sealer, clock func() time.Time, log *slog.Logger) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	kv, err := loadKV(ctx, db, seal, clock, log)
	if err != nil {
		return nil, err
	}
	return &Store{kv: kv, clock: clock}, nil
}

// Sweep frees the memory of expired state.
func (s *Store) Sweep() { s.kv.sweep() }

// Request names the conversation a call belongs to.
type Request struct {
	AccountID int64
	Caller    hubcore.CallerScope
	// Seed is the caller's own name for the conversation; calls without one share the caller's default conversation.
	Seed     string
	PoolSize int // conversation slots per account; 0 gives every conversation its own ID
	TTL      time.Duration
	// ConversationID continues a conversation found by Lineage.
	ConversationID string
	// NoTurn is for calls that only name the conversation, like the media tools of the official client.
	NoTurn bool
}

// IDs are the identifiers a call carries. In the official client a conversation and its session are one: both IDs are
// the same UUID v7.
type IDs struct {
	ConversationID string
	SessionID      string
	TurnIdx        string // of this call, from "1"
}

// NewIDs returns the IDs of a conversation of one call.
func NewIDs() IDs { return idsOf(newConversationID(), 1) }

func idsOf(id string, turn int) IDs {
	return IDs{ConversationID: id, SessionID: id, TurnIdx: strconv.Itoa(turn)}
}

func newConversationID() string { return uuid.Must(uuid.NewV7()).String() }

// isUUIDv7 tells the IDs of today's slots from those of earlier versions, which were v4 and must not live on.
func isUUIDv7(id string) bool {
	_, version, ok := hubcore.ParseUUIDBytes(id)
	return ok && version == 7
}

// slot is one conversation in use. Owner and Seed are hashes.
type slot struct {
	ID     string `json:"id"`
	Owner  string `json:"owner,omitempty"`
	Seed   string `json:"seed,omitempty"`
	UsedMs int64  `json:"used_ms"`
	Turns  int    `json:"turns,omitempty"` // turns so far
}

type pool struct {
	Conversations []slot `json:"conversations"`
}

// Resolve returns the IDs of a call and marks them as used. Two callers never get the same conversation ID: the
// caller is part of the slot's key, and a slot taken over from another caller gets a new ID.
func (s *Store) Resolve(ctx context.Context, r Request) (IDs, error) {
	owner := ownerOf(r.Caller)
	seed := hubcore.ShortSHA256Hex(owner+"\x00"+r.Seed, 16)
	var ids IDs
	err := s.kv.update(ctx, poolKey(r.AccountID), r.TTL, func(cur []byte) ([]byte, error) {
		var p pool
		if json.Unmarshal(cur, &p) != nil {
			p = pool{} // none yet, or unreadable: start over
		}
		ids = s.resolveIn(&p, r, owner, seed)
		return json.Marshal(p)
	})
	return ids, err
}

func (s *Store) resolveIn(p *pool, r Request, owner, seed string) IDs {
	if r.PoolSize <= 0 {
		p.Conversations = nil
		return idsOf(cmp.Or(r.ConversationID, derivedUUID(r.AccountID, seed)), 1)
	}
	now := s.clock().UnixMilli()
	p.Conversations = slices.DeleteFunc(p.Conversations, func(sl slot) bool {
		return now-sl.UsedMs >= r.TTL.Milliseconds() || !isUUIDv7(sl.ID)
	})
	sl := p.take(r.PoolSize, slot{ID: r.ConversationID, Owner: owner, Seed: seed, UsedMs: now})
	if !r.NoTurn {
		sl.Turns++
	}
	return idsOf(sl.ID, max(sl.Turns, 1))
}

// take finds or makes the slot of want. A set want.ID asks for exactly this conversation. The result is valid until
// the next change of p.
func (p *pool) take(size int, want slot) *slot {
	i := slices.IndexFunc(p.Conversations, func(sl slot) bool {
		if want.ID != "" {
			return sl.ID == want.ID && sl.Owner == want.Owner
		}
		return sl.Owner == want.Owner && sl.Seed == want.Seed
	})
	if i >= 0 {
		p.Conversations[i].UsedMs = want.UsedMs
		return &p.Conversations[i]
	}
	slices.SortStableFunc(p.Conversations, func(a, b slot) int { return cmp.Compare(b.UsedMs, a.UsedMs) })
	var evicted slot
	if len(p.Conversations) >= size {
		evicted = p.Conversations[size-1]
		p.Conversations = p.Conversations[:size-1]
	}
	if want.ID == "" && evicted.Owner == want.Owner {
		want.ID, want.Turns = evicted.ID, evicted.Turns
	}
	want.ID = cmp.Or(want.ID, newConversationID())
	p.Conversations = append(p.Conversations, want)
	return &p.Conversations[len(p.Conversations)-1]
}

func ownerOf(c hubcore.CallerScope) string {
	return hubcore.ShortSHA256Hex("u"+strconv.FormatInt(c.UserID, 10)+":k"+strconv.FormatInt(c.APIKeyID, 10), 12)
}

// derivedEpochMs is 2026-12-01T00:00:00Z, the earliest time in a derived ID.
const derivedEpochMs = 1796083200000

// derivedUUID is a stable UUID v7 for a conversation without a slot. Its time is derived too, within 13 days of
// derivedEpochMs, so that the ID never changes and still looks like one of the official client.
func derivedUUID(accountID int64, seed string) string {
	sum := sha256.Sum256([]byte("grok-hub:conversation:" + strconv.FormatInt(accountID, 10) + ":" + seed))
	raw := [16]byte(sum[:16])
	ms := derivedEpochMs + uint64(binary.BigEndian.Uint32(sum[16:20])&0x3fffffff)
	binary.BigEndian.PutUint16(raw[0:2], uint16(ms>>32))
	binary.BigEndian.PutUint32(raw[2:6], uint32(ms))
	raw[6] = raw[6]&0x0f | 0x70
	raw[8] = raw[8]&0x3f | 0x80
	return hubcore.FormatUUID(raw)
}

// lineage remembers which conversation produced a response.
type lineage struct {
	Owner          string `json:"owner"`
	ConversationID string `json:"conv"`
}

// RememberResponse records that a response belongs to a conversation of a caller.
func (s *Store) RememberResponse(ctx context.Context, accountID int64, caller hubcore.CallerScope, responseID, conversationID string, ttl time.Duration) {
	raw, _ := json.Marshal(lineage{Owner: ownerOf(caller), ConversationID: conversationID})
	s.kv.set(ctx, responseKey(accountID, responseID), raw, ttl)
}

// Lineage says what is known about a previous response.
type Lineage int

// The results of LookupResponse.
const (
	LineageUnknown Lineage = iota
	LineageOwn
	LineageForeign // it answered another caller
)

// LookupResponse finds the conversation of an earlier response. The ID is only returned to the caller it belongs to.
// One that is no UUID v7 counts as unknown to its owner, or it would bring a dropped slot back.
func (s *Store) LookupResponse(ctx context.Context, accountID int64, caller hubcore.CallerScope, responseID string) (string, Lineage) {
	raw, ok := s.kv.get(responseKey(accountID, responseID))
	var l lineage
	if !ok || json.Unmarshal(raw, &l) != nil {
		return "", LineageUnknown
	}
	if l.Owner != ownerOf(caller) {
		return "", LineageForeign
	}
	if !isUUIDv7(l.ConversationID) {
		return "", LineageUnknown
	}
	return l.ConversationID, LineageOwn
}

// ActiveSessions counts the conversations in use on one account.
func (s *Store) ActiveSessions(ctx context.Context, accountID int64, ttl time.Duration) int {
	raw, ok := s.kv.get(poolKey(accountID))
	var p pool
	if !ok || json.Unmarshal(raw, &p) != nil {
		return 0
	}
	n := 0
	for _, sl := range p.Conversations {
		if s.clock().UnixMilli()-sl.UsedMs < ttl.Milliseconds() && isUUIDv7(sl.ID) {
			n++
		}
	}
	return n
}

// Purge forgets everything about an account. It runs when the account is deleted or becomes another client.
func (s *Store) Purge(ctx context.Context, accountID int64) {
	pool, responses := poolKey(accountID), responseKey(accountID, "")
	s.kv.deleteMatching(ctx, func(key string) bool { return key == pool || strings.HasPrefix(key, responses) })
}

func accountKey(kind string, accountID int64) string {
	return kind + ":" + strconv.FormatInt(accountID, 10)
}

func poolKey(accountID int64) string { return accountKey("pool", accountID) }

func responseKey(accountID int64, responseID string) string {
	key := accountKey("resp", accountID) + ":"
	if responseID == "" {
		return key
	}
	return key + safeSegment(responseID)
}

// safeSegment is responseID as a part of a key: long IDs and those with spaces or control characters are hashed.
func safeSegment(responseID string) string {
	id := strings.TrimSpace(responseID)
	if len(id) <= 128 && !strings.ContainsFunc(id, func(c rune) bool { return c < 0x21 || c > 0x7e }) {
		return cmp.Or(id, "_")
	}
	return "h_" + hubcore.ShortSHA256Hex(id, 16)
}

// TotalActiveSessions counts the conversations in use on all accounts.
func (s *Store) TotalActiveSessions(ctx context.Context, ttl time.Duration) int {
	const prefix = "pool:"
	n := 0
	for _, key := range s.kv.keys(prefix) {
		if id, err := strconv.ParseInt(strings.TrimPrefix(key, prefix), 10, 64); err == nil {
			n += s.ActiveSessions(ctx, id, ttl)
		}
	}
	return n
}
