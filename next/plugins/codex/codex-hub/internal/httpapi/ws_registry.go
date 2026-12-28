package httpapi

import (
	"context"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/authz"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/codex-hub/internal/engine"
)

type wsSessionEntry struct {
	accountID int64
	apiKeyID  int64
	revoked   bool
	cancel    context.CancelFunc
	downConn  *websocket.Conn
	sess      *engine.UpstreamWSSession
}

type wsSessionHandle struct {
	reg   *wsSessionRegistry
	id    uint64
	entry *wsSessionEntry
	once  sync.Once
}

type wsSessionRegistry struct {
	mu      sync.Mutex
	nextID  uint64
	entries map[uint64]*wsSessionEntry
	closed  bool // set by shutdown: later sessions are born revoked
}

func newWSSessionRegistry() *wsSessionRegistry {
	return &wsSessionRegistry{
		entries: make(map[uint64]*wsSessionEntry),
	}
}

func (r *wsSessionRegistry) CountByAccount(accountID int64) int {
	if r == nil || accountID <= 0 {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.countByAccountLocked(accountID)
}

func (r *wsSessionRegistry) countByAccountLocked(accountID int64) int {
	count := 0
	for _, e := range r.entries {
		if e.accountID == accountID {
			count++
		}
	}
	return count
}

func (r *wsSessionRegistry) tryReserve(accountID, apiKeyID int64, maxPerAccount int) (*wsSessionHandle, bool) {
	if r == nil {
		return &wsSessionHandle{}, true
	}
	r.mu.Lock()
	if maxPerAccount > 0 && accountID > 0 && r.countByAccountLocked(accountID) >= maxPerAccount {
		r.mu.Unlock()
		return nil, false
	}
	r.nextID++
	id := r.nextID
	entry := &wsSessionEntry{
		accountID: accountID,
		apiKeyID:  apiKeyID,
		revoked:   r.closed,
	}
	r.entries[id] = entry
	r.mu.Unlock()
	return &wsSessionHandle{reg: r, id: id, entry: entry}, true
}

func (h *wsSessionHandle) attachDownstream(cancel context.CancelFunc, downConn *websocket.Conn) bool {
	if h == nil || h.reg == nil || h.entry == nil {
		return true
	}
	h.reg.mu.Lock()
	h.entry.cancel = cancel
	h.entry.downConn = downConn
	revoked := h.entry.revoked
	sess := h.entry.sess
	if revoked {
		delete(h.reg.entries, h.id)
	}
	h.reg.mu.Unlock()
	if revoked {
		revokeWSSessionConnections(cancel, downConn, sess)
		return false
	}
	return true
}

func (h *wsSessionHandle) bindUpstream(sess *engine.UpstreamWSSession) bool {
	if h == nil || h.reg == nil || h.entry == nil || sess == nil {
		return true
	}
	h.reg.mu.Lock()
	h.entry.sess = sess
	revoked := h.entry.revoked
	cancel := h.entry.cancel
	downConn := h.entry.downConn
	if revoked {
		delete(h.reg.entries, h.id)
	}
	h.reg.mu.Unlock()
	if revoked {
		revokeWSSessionConnections(cancel, downConn, sess)
		return false
	}
	return true
}

func (h *wsSessionHandle) bindReservedWSSession(
	cancel context.CancelFunc,
	downConn *websocket.Conn,
	sess *engine.UpstreamWSSession,
) bool {
	if h == nil || h.reg == nil || h.entry == nil {
		return true
	}
	h.reg.mu.Lock()
	h.entry.cancel = cancel
	h.entry.downConn = downConn
	h.entry.sess = sess
	revoked := h.entry.revoked
	if revoked {
		delete(h.reg.entries, h.id)
	}
	h.reg.mu.Unlock()
	if revoked {
		revokeWSSessionConnections(cancel, downConn, sess)
		return false
	}
	return true
}

func (h *wsSessionHandle) unregister() {
	if h == nil || h.reg == nil {
		return
	}
	h.once.Do(func() {
		h.reg.mu.Lock()
		delete(h.reg.entries, h.id)
		h.reg.mu.Unlock()
	})
}

func (r *wsSessionRegistry) revokeWhere(match func(*wsSessionEntry) bool) {
	if r == nil {
		return
	}
	type revokeTarget struct {
		cancel   context.CancelFunc
		downConn *websocket.Conn
		sess     *engine.UpstreamWSSession
	}
	r.mu.Lock()
	var targets []revokeTarget
	for id, entry := range r.entries {
		if match(entry) {
			entry.revoked = true
			targets = append(targets, revokeTarget{
				cancel:   entry.cancel,
				downConn: entry.downConn,
				sess:     entry.sess,
			})
			delete(r.entries, id)
		}
	}
	r.mu.Unlock()

	for _, t := range targets {
		if t.cancel != nil || t.downConn != nil || t.sess != nil {
			go revokeWSSessionConnections(t.cancel, t.downConn, t.sess)
		}
	}
}

func (r *wsSessionRegistry) revokeAccount(accountID int64) {
	if accountID <= 0 {
		return
	}
	r.revokeWhere(func(e *wsSessionEntry) bool { return e.accountID == accountID })
}

func (r *wsSessionRegistry) revokeAPIKey(apiKeyID int64) {
	if apiKeyID <= 0 {
		return
	}
	r.revokeWhere(func(e *wsSessionEntry) bool { return e.apiKeyID == apiKeyID })
}

// shutdown revokes every session, including those reserved from now on: a request
// already inside its handler can reserve one after this sweep, and nothing would
// close it otherwise.
func (r *wsSessionRegistry) shutdown() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.revokeWhere(func(*wsSessionEntry) bool { return true })
}

func (s *Server) revokeAccountSessions(accountID int64) {
	if s != nil && s.wsSessions != nil {
		s.wsSessions.revokeAccount(accountID)
	}
}

func (s *Server) revokeAPIKeySessions(apiKeyID int64) {
	if s != nil && s.wsSessions != nil {
		s.wsSessions.revokeAPIKey(apiKeyID)
	}
}

func (s *Server) tryReserveWSSession(accountID int64, p *authz.Principal, maxPerAccount int) (*wsSessionHandle, bool) {
	var apiKeyID int64
	if p != nil {
		apiKeyID = p.APIKeyID
	}
	return s.wsSessions.tryReserve(accountID, apiKeyID, maxPerAccount)
}

func revokeWSSessionConnections(
	cancel context.CancelFunc,
	downConn *websocket.Conn,
	sess *engine.UpstreamWSSession,
) {
	timer := time.AfterFunc(500*time.Millisecond, func() {
		if downConn != nil {
			_ = downConn.CloseNow()
		}
		if sess != nil && sess.Conn != nil {
			_ = sess.Conn.CloseNow()
		}
		if cancel != nil {
			cancel()
		}
	})
	defer timer.Stop()
	if downConn != nil {
		_ = downConn.Close(websocket.StatusPolicyViolation, "account access revoked")
	}
	if sess != nil {
		_ = sess.Close(websocket.StatusNormalClosure, "")
	}
	if cancel != nil {
		cancel()
	}
}
