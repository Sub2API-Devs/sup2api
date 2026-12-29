package store

import (
	"cmp"

	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// importedTokens returns the tokens of in, with their hashes when they are imported.
func (in UpsertInput) importedTokens() Tokens {
	t := in.Tokens
	t.ImportedRefreshHash, t.ImportedAccessHash = "", ""
	if in.IsImport {
		t.ImportedRefreshHash, t.ImportedAccessHash = hashOf(t.RefreshToken), hashOf(t.AccessToken)
	}
	return t
}

func hashOf(token string) string {
	if token == "" {
		return ""
	}
	return crypto.HashToken(token)
}

// repeats reports whether importing next brings nothing newer than old: it is what the account has, or what it had
// before the Hub refreshed it. xAI may have revoked such a token when it was refreshed.
func (old Tokens) repeats(next Tokens) bool {
	if next.RefreshToken != "" {
		return next.RefreshToken == old.RefreshToken || hashOf(next.RefreshToken) == old.ImportedRefreshHash
	}
	return next.AccessToken == old.AccessToken || hashOf(next.AccessToken) == old.ImportedAccessHash
}

// mergeTokens returns the tokens acc has after in, an authorization of the same login. kept says that they are the old
// ones: an import that found the account by its identity must not undo the refreshes since the first import.
func (s *Store) mergeTokens(acc *Account, in UpsertInput) (tokens Tokens, kept bool) {
	tokens = in.importedTokens()
	old, err := s.decryptTokens(acc.ID, acc.CredentialsEnc)
	if err != nil {
		return tokens, false // unreadable old credentials are no reason to refuse new ones
	}
	if in.IsImport && in.AccountID == 0 && in.UpsertByIdentity && old.repeats(in.Tokens) {
		return old, true
	}
	tokens.RefreshToken = cmp.Or(tokens.RefreshToken, old.RefreshToken)
	tokens.IDToken = cmp.Or(tokens.IDToken, old.IDToken)
	if !in.IsImport {
		// The imported tokens are now older still.
		tokens.ImportedRefreshHash, tokens.ImportedAccessHash = old.ImportedRefreshHash, old.ImportedAccessHash
	}
	return tokens, false
}
