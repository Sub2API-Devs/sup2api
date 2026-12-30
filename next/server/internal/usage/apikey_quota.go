package usage

import (
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// floorAPIKeyQuota raises a negative quota_used of an API key to 0, in the
// transaction of a refund or downward settlement: the owner may have reset
// quota_used after the charge given back (the apikey_quota_track trigger
// takes it off all the same), and a refund must not add to the cap.
func floorAPIKeyQuota(g *gorm.DB, keyID int64) error {
	if keyID <= 0 {
		return nil
	}
	return g.Model(&model.APIKey{}).Where("id = ? AND quota_used < 0", keyID).Update("quota_used", decimal.Zero).Error
}
