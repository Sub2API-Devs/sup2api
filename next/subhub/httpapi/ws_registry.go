package httpapi

import (
	"context"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const wsRevokeGrace = 500 * time.Millisecond

// WSConn is one side of a relayed WebSocket session. *websocket.Conn implements it. Pass a nil interface, not a nil
// *websocket.Conn, for a side that does not exist.
type WSConn interface {
	Close(code websocket.StatusCode, reason string) error
	CloseNow() error
}

type wsSession struct {
	accountID  int64
	apiKeyID   int64
	revoked    bool
	cancel     context.CancelFunc
	downstream WSConn
	upstream   WSConn
}

// WSRegistry tracks open WebSocket sessions, so revoking a key or deleting an account also ends its sessions, and
// limits their number per account. Use NewWSRegistry.
type WSRegistry struct {
	mu       sync.Mutex
	nextID   uint64
	sessions map[uint64]*wsSession
	closed   bool // set by Shutdown: later sessions are born revoked
}

// NewWSRegistry returns an empty registry.
func NewWSRegistry() *WSRegistry { return &WSRegistry{sessions: make(map[uint64]*wsSession)} }

// WSHandle is the slot of one session. Release it when the session ends.
type WSHandle struct {
	reg     *WSRegistry
	id      uint64
	session *wsSession
}

// CountByAccount returns the number of sessions of accountID.
func (r *WSRegistry) CountByAccount(accountID int64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.countLocked(accountID)
}

func (r *WSRegistry) countLocked(accountID int64) int {
	n := 0
	for _, s := range r.sessions {
		if s.accountID == accountID {
			n++
		}
	}
	return n
}

// Reserve takes a slot before the session is established. It fails only when accountID already has maxPerAccount
// sessions (<= 0 is unlimited); after Shutdown the slot is granted but Attach and Bind report it revoked.
func (r *WSRegistry) Reserve(accountID, apiKeyID int64, maxPerAccount int) (*WSHandle, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if maxPerAccount > 0 && accountID > 0 && r.countLocked(accountID) >= maxPerAccount {
		return nil, false
	}
	r.nextID++
	s := &wsSession{accountID: accountID, apiKeyID: apiKeyID, revoked: r.closed}
	r.sessions[r.nextID] = s
	return &WSHandle{reg: r, id: r.nextID, session: s}, true
}

// AttachDownstream records the client's connection and the function ending the session. It returns false, with both
// closed, when the session was revoked in the meantime.
func (h *WSHandle) AttachDownstream(cancel context.CancelFunc, downstream WSConn) bool {
	return h.update(func(s *wsSession) { s.cancel, s.downstream = cancel, downstream })
}

// BindUpstream records the upstream connection; see AttachDownstream for the result.
func (h *WSHandle) BindUpstream(upstream WSConn) bool {
	return h.update(func(s *wsSession) { s.upstream = upstream })
}

// Bind records both sides at once; see AttachDownstream for the result.
func (h *WSHandle) Bind(cancel context.CancelFunc, downstream, upstream WSConn) bool {
	return h.update(func(s *wsSession) { s.cancel, s.downstream, s.upstream = cancel, downstream, upstream })
}

func (h *WSHandle) update(set func(*wsSession)) bool {
	h.reg.mu.Lock()
	set(h.session)
	snapshot := *h.session
	if snapshot.revoked {
		delete(h.reg.sessions, h.id)
	}
	h.reg.mu.Unlock()
	if snapshot.revoked {
		snapshot.end()
	}
	return !snapshot.revoked
}

// Release frees the slot. It may be called more than once.
func (h *WSHandle) Release() {
	h.reg.mu.Lock()
	defer h.reg.mu.Unlock()
	delete(h.reg.sessions, h.id)
}

// RevokeAccount ends every session of accountID.
func (r *WSRegistry) RevokeAccount(accountID int64) {
	if accountID > 0 {
		r.revokeWhere(func(s *wsSession) bool { return s.accountID == accountID })
	}
}

// RevokeAPIKey ends every session opened with the API key apiKeyID.
func (r *WSRegistry) RevokeAPIKey(apiKeyID int64) {
	if apiKeyID > 0 {
		r.revokeWhere(func(s *wsSession) bool { return s.apiKeyID == apiKeyID })
	}
}

// Shutdown revokes every session, including those reserved from now on: a request already inside its handler can
// reserve one after this sweep, and nothing would close it otherwise.
func (r *WSRegistry) Shutdown() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.revokeWhere(func(*wsSession) bool { return true })
}

func (r *WSRegistry) revokeWhere(match func(*wsSession) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, s := range r.sessions {
		if !match(s) {
			continue
		}
		s.revoked = true
		delete(r.sessions, id)
		snapshot := *s
		go snapshot.end()
	}
}

// end closes both sides politely, and hard when that takes longer than wsRevokeGrace.
func (s *wsSession) end() {
	timer := time.AfterFunc(wsRevokeGrace, func() {
		if s.downstream != nil {
			_ = s.downstream.CloseNow()
		}
		if s.upstream != nil {
			_ = s.upstream.CloseNow()
		}
		if s.cancel != nil {
			s.cancel()
		}
	})
	defer timer.Stop()
	if s.downstream != nil {
		_ = s.downstream.Close(websocket.StatusPolicyViolation, "account access revoked")
	}
	if s.upstream != nil {
		_ = s.upstream.Close(websocket.StatusNormalClosure, "")
	}
	if s.cancel != nil {
		s.cancel()
	}
}
