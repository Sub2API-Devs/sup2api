package store

import (
	"gorm.io/gorm"

	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

func (s *Store) sealTokens(accountID int64, tok TokenPayload) ([]byte, error) {
	return subhubstore.SealJSON(s.BaseStore, accountID, tok)
}

func (s *Store) openTokens(accountID int64, enc []byte) (TokenPayload, error) {
	return subhubstore.OpenJSON[TokenPayload](s.BaseStore, accountID, enc)
}

func lockAccountTx(tx *gorm.DB, id int64) (*Account, error) {
	return subhubstore.LockAccountTx[Account](tx, id)
}

func accountIDs(rows []Account) []int64 {
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
}

func normalizeJSONObjectString(raw string) string {
	if raw == "" {
		return "{}"
	}
	return raw
}
