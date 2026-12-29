package acp

import "os"

// errAccountChanged refuses a call that carries the credentials or the proxy the account had before. Another try
// loads the present ones.
func errAccountChanged() *ACPError {
	return &ACPError{Status: 503, Message: "account credentials or proxy changed before ACP execution"}
}

// outdates reports whether the account has moved on from credential version ver; 0 is not tracked. Pool.mu is held.
func (s *accountSlot) outdates(ver uint64) bool { return ver > 0 && ver < s.minVersion }

// checkAndRecordVersion refuses a call older than what the pool knows of the account, and remembers a newer version.
// Every worker's version passed here before its start, so the check covers the current worker too.
func (p *Pool) checkAndRecordVersion(accountID int64, ver uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	slot := p.slotLocked(accountID)
	if slot.outdates(ver) {
		return errAccountChanged()
	}
	slot.minVersion = max(slot.minVersion, ver)
	return nil
}

// prepareHome writes in's credentials to the account's directory. A call that lost its race with an account change
// writes either before the present credentials or not at all.
func (p *Pool) prepareHome(slot *accountSlot, in TurnInput) (*AccountHome, error) {
	slot.files.Lock()
	defer slot.files.Unlock()
	if err := p.checkAndRecordVersion(in.AccountID, in.CredVersion); err != nil {
		return nil, err
	}
	return PrepareAccountHome(p.stateDir, in.AccountID, in.Tokens)
}

// restoreToken puts in's refresh token back after a replaced process has stopped, unless the account has changed again.
func (p *Pool) restoreToken(slot *accountSlot, homeDir string, in TurnInput) {
	slot.files.Lock()
	defer slot.files.Unlock()
	if p.checkAndRecordVersion(in.AccountID, in.CredVersion) == nil {
		restoreOAuthToken(homeDir, in.Tokens.RefreshToken)
	}
}

func (p *Pool) wipeHome(slot *accountSlot, accountID int64) {
	slot.files.Lock()
	defer slot.files.Unlock()
	_ = os.RemoveAll(AccountDir(p.stateDir, accountID))
}
