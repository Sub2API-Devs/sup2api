package store

import subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"

func (s *Store) sealTokens(accountID int64, tok TokenPayload) ([]byte, error) {
	return subhubstore.SealJSON(s.BaseStore, accountID, tok)
}

func (s *Store) openTokens(accountID int64, sealed []byte) (TokenPayload, error) {
	return subhubstore.OpenJSON[TokenPayload](s.BaseStore, accountID, sealed)
}

func accountIDs(rows []GPTAccount) []int64 {
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
}
