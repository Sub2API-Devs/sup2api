package acp

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultConversationRetention is the max age of leftover conversations/*.db files before background reaping.
	DefaultConversationRetention = 2 * time.Hour
	// DefaultMaxLogBytes is the size threshold above which an idle account's gw/acp.log is truncated.
	DefaultMaxLogBytes = 4 * 1024 * 1024
)

// RemoveSessionConversationFiles deletes temporary SQLite conversation artifacts (<sessionID>.db*) after session/close.
func RemoveSessionConversationFiles(accountDir, sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if accountDir == "" || !validResponseIDRE.MatchString(sid) {
		return
	}
	convDir := filepath.Join(accountDir, ".gemini", "antigravity-cli", "conversations")
	base := filepath.Join(convDir, sid+".db")
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(base + suffix)
	}
}

// PruneStateDirs removes stale conversations/*.db* files older than maxConvAge and truncates oversized gw/acp.log
// files on accounts that currently have zero active turns.
func (p *Pool) PruneStateDirs(now time.Time, maxConvAge time.Duration, maxLogBytes int64) {
	accountsRoot := filepath.Join(AccountDir(p.stateDir, 1), "..")
	entries, err := os.ReadDir(accountsRoot)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		accountID, pErr := strconv.ParseInt(ent.Name(), 10, 64)
		if pErr != nil || accountID <= 0 {
			continue
		}
		accDir := filepath.Join(accountsRoot, ent.Name())
		if maxConvAge > 0 {
			pruneAccountConversations(accDir, now, maxConvAge)
		}
		if maxLogBytes > 0 && !p.hasActiveTurns(accountID) {
			truncateOversizedLog(accDir, maxLogBytes)
		}
	}
}

func (p *Pool) hasActiveTurns(accountID int64) bool {
	p.mu.Lock()
	s := p.slots[accountID]
	p.mu.Unlock()
	return s != nil && s.active.Load() > 0
}

func pruneAccountConversations(accDir string, now time.Time, maxAge time.Duration) {
	convDir := filepath.Join(accDir, ".gemini", "antigravity-cli", "conversations")
	files, err := os.ReadDir(convDir)
	if err != nil {
		return
	}
	for _, f := range files {
		if f.IsDir() || !isConversationArtifact(f.Name()) {
			continue
		}
		info, iErr := f.Info()
		if iErr == nil && now.Sub(info.ModTime()) >= maxAge {
			_ = os.Remove(filepath.Join(convDir, f.Name()))
		}
	}
}

func isConversationArtifact(name string) bool {
	return strings.HasSuffix(name, ".db") ||
		strings.HasSuffix(name, ".db-wal") ||
		strings.HasSuffix(name, ".db-shm") ||
		strings.HasSuffix(name, ".db-journal")
}

func truncateOversizedLog(accDir string, maxBytes int64) {
	logPath := filepath.Join(accDir, "gw", "acp.log")
	st, err := os.Stat(logPath)
	if err != nil || st.Size() <= maxBytes {
		return
	}
	_ = os.Truncate(logPath, 0)
}

// pruneStagingDirs deletes what logins and checks of a Hub that was killed have left behind.
func (p *Pool) pruneStagingDirs(now time.Time) {
	root := stagingRoot(p.stateDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, ent := range entries {
		info, iErr := ent.Info()
		if iErr == nil && now.Sub(info.ModTime()) > 2*LoginSessionTTL {
			_ = os.RemoveAll(filepath.Join(root, ent.Name()))
		}
	}
}
