package billing

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/x"
)

// LedgerEntry is the API view of a balance_ledger row.
type LedgerEntry struct {
	ID             int64           `json:"id"`
	UserID         int64           `json:"user_id"`
	UserEmail      string          `json:"user_email,omitempty"`
	UserName       string          `json:"user_name,omitempty"`
	Delta          decimal.Decimal `json:"delta"`
	BalanceAfter   decimal.Decimal `json:"balance_after"`
	Kind           string          `json:"kind"`
	RefType        string          `json:"ref_type"`
	RefID          string          `json:"ref_id"`
	IdempotencyKey string          `json:"idempotency_key"`
	OperatorID     *int64          `json:"operator_id"`
	PluginKey      *string         `json:"plugin_key"`
	Note           string          `json:"note"`
	CreatedAt      time.Time       `json:"created_at"`
}

// LedgerEntrySelf is the simplified DTO for self-service ledger queries.
type LedgerEntrySelf struct {
	ID           int64           `json:"id"`
	Delta        decimal.Decimal `json:"delta"`
	BalanceAfter decimal.Decimal `json:"balance_after"`
	Kind         string          `json:"kind"`
	Note         string          `json:"note"`
	CreatedAt    time.Time       `json:"created_at"`
}

func (s *Service) registerBalanceRoutes(r *httpapi.Router) {
	r.Perm("GET", "/me/balance", "balance:self:read", s.myBalance)
	r.Perm("GET", "/me/ledger", "balance:self:read", s.myLedger)
	r.Perm("GET", "/ledger", "balance:all:read", s.allLedger)
	r.Perm("POST", "/users/:id/balance/adjust", "balance:adjust", s.adjustBalance)
}

func (s *Service) myBalance(c *gin.Context) {
	ctx := c.Request.Context()
	uid, _ := core.UserID(ctx)
	var bal decimal.Decimal
	err := store.G(ctx, s.db.Gorm).Table("user_balances").Select("balance").Where("user_id = ?", uid).Scan(&bal).Error
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, gin.H{"balance": bal})
}

func (s *Service) myLedger(c *gin.Context) {
	ctx := c.Request.Context()
	uid, _ := core.UserID(ctx)
	page, size := httpapi.Pagination(c)
	f, err := ledgerConds(c, &uid)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	g := store.G(ctx, s.db.Gorm)
	rows := ledgerRows(g, f).Select("l.id, l.delta, l.balance_after, l.kind, l.note, l.created_at").Order("l.id DESC")
	items, total, err := store.FindPage[LedgerEntrySelf](rows, page, size)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.List(c, items, httpapi.Page{Page: page, PageSize: size, Total: total})
}

// ledgerConds reads ?kind=&from=&to= (RFC 3339) of a ledger list into
// conditions on balance_ledger l, of userID's rows only unless it is nil.
func ledgerConds(c *gin.Context, userID *int64) (store.Conds, error) {
	var f store.Conds
	if userID != nil {
		f.And("l.user_id = ?", *userID)
	}
	if v := c.Query("kind"); v != "" {
		f.And("l.kind = ?", v)
	}
	for _, x := range []struct{ q, cond string }{{"from", "l.created_at >= ?"}, {"to", "l.created_at < ?"}} {
		if v := c.Query(x.q); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return nil, core.ErrInvalidArgument.WithMessage("invalid " + x.q)
			}
			f.And(x.cond, t)
		}
	}
	return f, nil
}

// ledgerRows is the balance_ledger rows (alias l) f selects.
func ledgerRows(db *gorm.DB, f store.Conds) *gorm.DB {
	return db.Table("balance_ledger l").Scopes(f.Scope())
}

func (s *Service) allLedger(c *gin.Context) {
	var uid *int64
	if v := c.Query("user_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			httpapi.Fail(c, core.ErrInvalidArgument.WithMessage("invalid user_id"))
			return
		}
		uid = &id
	}
	s.listLedger(c, uid)
}

// listLedger serves ?kind=&from=&to= (RFC 3339) with pagination.
func (s *Service) listLedger(c *gin.Context, userID *int64) {
	ctx := c.Request.Context()
	page, size := httpapi.Pagination(c)
	f, err := ledgerConds(c, userID)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	g := store.G(ctx, s.db.Gorm)
	rows := ledgerRows(g, f).Select(`l.id, l.user_id, COALESCE(u.email, '') AS user_email,
		COALESCE(u.display_name, '') AS user_name, l.delta, l.balance_after, l.kind, l.ref_type, l.ref_id,
		l.idempotency_key, l.operator_id, l.plugin_key, l.note, l.created_at`).
		Joins("LEFT JOIN users u ON u.id = l.user_id").Order("l.id DESC")
	items, total, err := store.FindPage[LedgerEntry](rows, page, size)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.List(c, items, httpapi.Page{Page: page, PageSize: size, Total: total})
}

// Limits of an administrator's balance adjustment (security audit L-3, L-4,
// I-8).
const (
	// adjustNoteMax is the most characters of the reason an adjustment must
	// give.
	adjustNoteMax = 200
	// adjustKeyMax is the most bytes of the Idempotency-Key header: the
	// ledger key admin_adjust:<user>:<operator>:<header> is then at most
	// 13+19+1+19+1+64 = 117 bytes, within the ledger's 150.
	adjustKeyMax = 64
)

// balanceMax is the largest balance numeric(20,8) holds.
var balanceMax = decimal.RequireFromString("999999999999.99999999")

// POST /users/:id/balance/adjust {amount, credit, note}. The Idempotency-Key
// header is required (a retry with it is answered as the duplicate), so is
// a reason (note). A credit is at most core.MaxCreditPerTx, a debit at most
// the balance, both decided under the balance row's lock; the change and its
// audit row are one transaction.
func (s *Service) adjustBalance(c *gin.Context) {
	ctx := audit.Context(c)
	id, ok := httpapi.PathID(c, "id")
	if !ok {
		return
	}
	var in struct {
		Amount decimal.Decimal `json:"amount"`
		Credit bool            `json:"credit"`
		Note   string          `json:"note"`
	}
	if !httpapi.BindJSON(c, &in) {
		return
	}
	note := strings.TrimSpace(in.Note)
	var fields []core.FieldError
	switch {
	case note == "":
		fields = append(fields, core.NewFieldError(ctx, "note", "required", "enter the reason for the adjustment", "请填写调整原因"))
	case utf8.RuneCountInString(note) > adjustNoteMax:
		fields = append(fields, core.NewFieldError(ctx, "note", "too_long",
			fmt.Sprintf("at most %d characters", adjustNoteMax), fmt.Sprintf("最多 %d 个字符", adjustNoteMax)))
	}
	if in.Credit && in.Amount.GreaterThan(core.MaxCreditPerTx) {
		fields = append(fields, core.NewFieldError(ctx, "amount", "too_large",
			"a credit is at most "+core.MaxCreditPerTx.String(), "单次加款不能超过 "+core.MaxCreditPerTx.String()))
	}
	if len(fields) > 0 {
		httpapi.Fail(c, core.InvalidFields(fields...))
		return
	}
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key == "" || len(key) > adjustKeyMax {
		httpapi.Fail(c, core.ErrInvalidArgument.WithMessage(core.Text(ctx,
			fmt.Sprintf("the Idempotency-Key header is required, at most %d characters", adjustKeyMax),
			fmt.Sprintf("必须带 Idempotency-Key 请求头，最多 %d 个字符", adjustKeyMax))))
		return
	}
	operator, _ := core.UserID(ctx)
	// Only users the operator manages, itself only as a superuser (M7, FU6);
	// beyond plain users only with balance:adjust:any.
	if err := core.GuardOrDeny(s.Users).CanActOnUsers(ctx, operator, core.ActOnBalance, id); err != nil {
		httpapi.Fail(c, err)
		return
	}
	ch := core.LedgerChange{
		UserID:  id,
		Amount:  in.Amount,
		Credit:  in.Credit,
		Kind:    core.LedgerKindAdminAdjust,
		RefType: "admin",
		RefID:   x.Itoa64(operator),
		// Scoped to target user and operator to prevent cross-user reuse.
		IdempotencyKey: fmt.Sprintf("admin_adjust:%d:%d:%s", id, operator, key),
		OperatorID:     nullID(operator),
		Note:           note,
	}
	if err := validateChange(&ch); err != nil {
		httpapi.Fail(c, err)
		return
	}
	var res *core.LedgerResult
	err := s.db.Tx(ctx, func(tx *gorm.DB) error {
		if err := lockAdjustable(ctx, tx, ch); err != nil {
			return err
		}
		var err error
		if res, err = s.ApplyTx(ctx, tx, ch); err != nil || res.Duplicate {
			return err
		}
		direction := "debit"
		if ch.Credit {
			direction = "credit"
		}
		return audit.Audit(ctx, tx, operator, "balance.adjust", "user", x.Itoa64(id), map[string]any{
			"amount": ch.Amount.Round(8).String(), "direction": direction, "note": note,
			"ledger_id": res.LedgerID, "balance_after": res.BalanceAfter.String(),
		})
	})
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	if !res.Duplicate {
		s.CacheBalance(ctx, id, res.LedgerID, res.BalanceAfter)
	}
	httpapi.OK(c, gin.H{"ledger_id": res.LedgerID, "balance_after": res.BalanceAfter, "duplicate": res.Duplicate})
}

// lockAdjustable locks the user's balance row (creating it first) and
// refuses an adjustment that would take the balance below zero or beyond
// numeric(20,8). A retry of an adjustment already applied (its key is
// there once the lock is held) is not checked again: ApplyTx answers it as
// the duplicate.
func lockAdjustable(ctx context.Context, tx *gorm.DB, ch core.LedgerChange) error {
	if err := store.RequireTx(tx); err != nil {
		return err
	}
	g := store.G(ctx, tx)
	if err := ensureBalance(g, ch.UserID); err != nil {
		return err
	}
	var bal decimal.Decimal
	if err := g.Model(&model.UserBalance{}).Select("balance").Where("user_id = ?", ch.UserID).
		Clauses(store.ForUpdate()).Row().Scan(&bal); err != nil {
		return err
	}
	if dup, err := findLedger(ctx, tx, ch.IdempotencyKey); err != nil || dup != nil {
		return err
	}
	amount := ch.Amount.Round(8)
	switch {
	case !ch.Credit && bal.LessThan(amount):
		return core.InvalidFields(core.NewFieldError(ctx, "amount", "insufficient_balance",
			"the balance "+bal.String()+" is less than the debit", "当前余额 "+bal.String()+" 不足以扣除这笔金额"))
	case ch.Credit && bal.Add(amount).GreaterThan(balanceMax):
		return core.InvalidFields(core.NewFieldError(ctx, "amount", "too_large",
			"the balance would exceed "+balanceMax.String(), "余额将超过上限 "+balanceMax.String()))
	}
	return nil
}
