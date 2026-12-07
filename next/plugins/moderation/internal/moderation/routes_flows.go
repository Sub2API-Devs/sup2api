package moderation

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/plugins/moderation/internal/model"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// FlowView is a flow as the API returns it (0.16.0, CONTRACTS §72.7): a
// flow is saved and takes effect at once, each change of its spec a new
// version.
type FlowView struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Spec is the spec in effect, total_timeout_ms 0 when it is automatic
	// (AutoTimeout); for a flow saved before 0.16.0 and never published, its
	// draft (Version 0: it runs once saved again).
	Spec    *Spec      `json:"spec"`
	Version int        `json:"version"`
	SavedAt *time.Time `json:"saved_at"`
	SavedBy *int64     `json:"saved_by"`
	Groups  []int64    `json:"groups"`
	// Scope is the audit scope (ScopeInput ...), null for a flow nobody
	// chose one for: it moderates the input, as ScopeNew (§72.4, 0.11.1).
	Scope *string `json:"scope"`
	// Accounts are the account bindings of the flow (§72.17).
	Accounts []AccountBinding `json:"accounts"`
	// AutoTimeout: the total timeout follows the auditors' channels;
	// EffectiveTimeoutMs is the one in effect (0 before the first version).
	AutoTimeout        bool `json:"auto_timeout"`
	EffectiveTimeoutMs int  `json:"effective_timeout_ms"`
	// StageTimeoutSumMs is the automatic total timeout of Spec now.
	StageTimeoutSumMs int `json:"stage_timeout_sum_ms"`
	// Legacy lists what Spec holds that a save no longer takes (Spec.legacy):
	// it runs as it is until the flow is saved again.
	Legacy    []string   `json:"legacy"`
	Stats24h  *FlowStats `json:"stats_24h,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// flowViewRow is a flow row with its bindings, as flowViews reads it.
type flowViewRow struct {
	ID                   int64
	Name                 string
	Enabled              bool
	Draft, Published     json.RawMessage
	Version              int
	PublishedAt          *time.Time
	PublishedBy          *int64
	Scope                *string
	GroupIDs             pgdb.Array[int64]
	Accounts             json.RawMessage
	PublishedAutoTimeout bool
	CreatedAt, UpdatedAt time.Time
}

// flowViews reads the live flows, or the one of id (0 = all).
func (p *Plugin) flowViews(db *gorm.DB, id int64) ([]FlowView, error) {
	q := db.Table(model.Prefix + "flows f").Select(`f.id, f.name, f.enabled, f.draft, f.published, f.version, f.published_at, f.published_by, f.scope,
			coalesce((SELECT array_agg(group_id ORDER BY group_id) FROM ` + model.Prefix + `flow_groups g WHERE g.flow_id = f.id), '{}') AS group_ids,
			coalesce((SELECT jsonb_agg(jsonb_build_object('group_id', a.group_id, 'account_id', a.account_id) ORDER BY a.account_id, a.group_id)
				FROM ` + model.Prefix + `flow_accounts a WHERE a.flow_id = f.id), '[]') AS accounts,
			coalesce((SELECT v.auto_timeout FROM ` + model.Prefix + `flow_versions v WHERE v.flow_id = f.id AND v.version = f.version), false) AS published_auto_timeout,
			f.created_at, f.updated_at`).Where("f.deleted_at IS NULL")
	if id != 0 {
		q = q.Where("f.id = ?", id)
	}
	var rows []flowViewRow
	err := q.Order("f.id").Scan(&rows).Error
	list := make([]FlowView, len(rows))
	for i, r := range rows {
		f := FlowView{ID: r.ID, Name: r.Name, Enabled: r.Enabled, Version: r.Version,
			SavedAt: utcPtr(r.PublishedAt), SavedBy: r.PublishedBy, Scope: r.Scope, Groups: r.GroupIDs,
			CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC()}
		if err := json.Unmarshal(r.Accounts, &f.Accounts); err != nil {
			return nil, err
		}
		f.Spec, f.EffectiveTimeoutMs, f.AutoTimeout = specInEffect(r.Draft, r.Published, r.PublishedAutoTimeout)
		f.Legacy = f.Spec.legacy()
		list[i] = f
	}
	if err != nil || len(list) == 0 {
		return list, err
	}
	timeouts, err := auditorTimeouts(db)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].StageTimeoutSumMs = list[i].Spec.DefaultTotalTimeoutMs(func(a int64) int { return timeouts[a] })
	}
	return list, nil
}

// specInEffect is the spec of a flow as FlowView shows it: the published one,
// its total timeout 0 when it was saved automatic, or the draft of a flow
// never published. A spec that does not parse shows as one without stages.
func specInEffect(draft, published []byte, auto bool) (spec *Spec, timeoutMs int, _ bool) {
	raw := published
	if len(raw) == 0 {
		raw, auto = draft, false
	}
	spec, err := ParseSpec(raw)
	if err != nil {
		spec = &Spec{ModelFilter: ModelFilter{Type: FilterAll}}
	}
	if spec.ModelFilter.Models == nil {
		spec.ModelFilter.Models = []string{}
	}
	if spec.Stages == nil {
		spec.Stages = []Stage{}
	}
	spec.SampleRate = 0 // a binding's since 0.16.0 (Spec.SampleRate)
	if len(published) > 0 {
		timeoutMs = spec.TotalTimeoutMs
	}
	if auto || len(published) == 0 && spec.TotalTimeoutMs == 0 {
		spec.TotalTimeoutMs, auto = 0, true
	}
	return spec, timeoutMs, auto
}

func (p *Plugin) listFlows(ctx context.Context, _ *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	db, err := p.db(ctx)
	if err != nil {
		return pluginsdk.Unavailable(err.Error()), nil
	}
	list, err := p.flowViews(db, 0)
	if err != nil {
		return nil, err
	}
	stats, err := p.flowStats24h(ctx, db)
	if err != nil {
		return nil, err
	}
	for i := range list {
		s := stats[list[i].ID]
		list[i].Stats24h = &s
	}
	return pluginsdk.DataResponse(list), nil
}

func (p *Plugin) getFlow(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	id, bad := parseID(req, "id")
	if bad != nil {
		return bad, nil
	}
	db, err := p.db(ctx)
	if err != nil {
		return pluginsdk.Unavailable(err.Error()), nil
	}
	list, err := p.flowViews(db, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return notFound("flow"), nil
	}
	return pluginsdk.DataResponse(list[0]), nil
}

// flowInput is the body of a create or an update. Scope, when given, takes
// effect at once, like enabled and the bindings: it is a column of the flow,
// not a part of its spec (scope.go). A create without it gives ScopeNew, an
// update without it leaves the scope as it is. ExpectedVersion, when given,
// must be the flow's version (409 version_conflict otherwise).
type flowInput struct {
	Name            string          `json:"name"`
	Spec            json.RawMessage `json:"spec"`
	Scope           *string         `json:"scope"`
	ExpectedVersion *int            `json:"expected_version"`
}

// check validates the name and the scope.
func (in *flowInput) check() (string, pluginsdk.FieldErrors) {
	name, errs := flowName(in.Name)
	if in.Scope != nil && !validScope(*in.Scope) {
		errs = errs.Add("scope", "invalid_scope", "scope must be input, tools or all / 审核范围只能是 input、tools 或 all")
	}
	return name, errs
}

// flowExists reports whether the flow id exists and is not deleted.
func flowExists(tx *gorm.DB, id int64) (bool, error) {
	return pgdb.Exists(tx, tx.Model(&model.Flow{}).Where("id = ? AND deleted_at IS NULL", id))
}

// checkSpec parses and validates a spec to save (Spec.checkSaved) against the
// live auditors.
func checkSpec(tx *gorm.DB, raw json.RawMessage) (*Spec, error) {
	spec, err := checkDraft(tx, raw)
	if err == nil {
		err = spec.checkSaved()
	}
	return spec, err
}

// checkDraft parses and validates a spec against the live auditors: what any
// version of a flow passes (a rollback restores one as it was).
func checkDraft(tx *gorm.DB, raw json.RawMessage) (*Spec, error) {
	spec, err := ParseSpec(raw)
	if err != nil {
		return nil, err
	}
	var ids []int64
	if err := tx.Model(&model.Auditor{}).Where("deleted_at IS NULL").Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	exists := map[int64]bool{}
	for _, id := range ids {
		exists[id] = true
	}
	if spec.ModelFilter.Models == nil {
		spec.ModelFilter.Models = []string{}
	}
	return spec, spec.Validate(func(id int64) bool { return exists[id] })
}

func flowName(s string) (string, pluginsdk.FieldErrors) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > 64 {
		return s, pluginsdk.FieldErrors{}.Add("name", "invalid", "name is required, at most 64 characters / 名称必填，最多 64 字")
	}
	return s, nil
}

// invalidSpec is the 400 of a spec that a save refuses.
func invalidSpec(err error) *pluginv1.HTTPResponse {
	var missing *MissingAuditorsError
	if errors.As(err, &missing) {
		return errorWithDetails(http.StatusBadRequest, "missing_auditors", "the flow uses auditors that do not exist / 流程使用了不存在的审核器",
			map[string]any{"auditor_ids": missing.IDs})
	}
	return pluginsdk.FieldErrorResponse("invalid flow / 流程参数无效", pluginsdk.FieldErrors{}.Add("spec", "invalid", err.Error()))
}

// createFlow creates a flow and its version 1, in effect at once.
func (p *Plugin) createFlow(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	in := flowInput{Scope: new(ScopeNew)}
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	name, errs := in.check()
	if len(errs) > 0 {
		return pluginsdk.FieldErrorResponse("invalid flow / 流程参数无效", errs), nil
	}
	var id int64
	var resp *pluginv1.HTTPResponse
	err := p.configTx(ctx, func(tx *gorm.DB) error {
		spec, err := checkSpec(tx, in.Spec)
		if err != nil {
			resp = invalidSpec(err)
			return errRollback
		}
		now := p.now().UTC()
		id, err = insertRow(tx, &model.Flow{}, map[string]any{"name": name, "draft": json.RawMessage("{}"), "scope": in.Scope,
			"created_at": now, "updated_at": now})
		if err != nil {
			return err
		}
		return publishSpec(tx, id, 1, spec, now, callerID(req))
	})
	if resp != nil {
		return resp, nil
	}
	if err != nil {
		return nil, err
	}
	return p.getFlow(ctx, withParam(req, "id", id))
}

// updateFlow saves the name, the scope and the spec, all in effect at once;
// a spec that differs from the one in effect is the next version.
func (p *Plugin) updateFlow(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	id, bad := parseID(req, "id")
	if bad != nil {
		return bad, nil
	}
	var in flowInput
	if bad := decodeBody(req, &in); bad != nil {
		return bad, nil
	}
	name, errs := in.check()
	if len(errs) > 0 {
		return pluginsdk.FieldErrorResponse("invalid flow / 流程参数无效", errs), nil
	}
	var resp *pluginv1.HTTPResponse
	err := p.configTx(ctx, func(tx *gorm.DB) error {
		cur, version, err := lockFlowSpec(tx, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			resp = notFound("flow")
			return errRollback
		}
		if err != nil {
			return err
		}
		if in.ExpectedVersion != nil && *in.ExpectedVersion != version {
			resp = versionConflict(version)
			return errRollback
		}
		spec, err := checkSpec(tx, in.Spec)
		if err != nil {
			resp = invalidSpec(err)
			return errRollback
		}
		now := p.now().UTC()
		set := map[string]any{"name": name, "updated_at": now}
		if in.Scope != nil {
			set["scope"] = *in.Scope
		}
		if err := tx.Model(&model.Flow{}).Where("id = ?", id).Updates(set).Error; err != nil {
			return err
		}
		if version > 0 && sameSpec(spec, cur) {
			return nil
		}
		return publishSpec(tx, id, version+1, spec, now, callerID(req))
	})
	if resp != nil {
		return resp, nil
	}
	if err != nil {
		return nil, err
	}
	return p.getFlow(ctx, req)
}

// versionConflict is the 409 of a save or a rollback that expected another
// version.
func versionConflict(version int) *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusConflict, "version_conflict",
		fmt.Sprintf("the flow is at version %d / 流程已被他人保存到版本 %d，请刷新", version, version))
}

// lockFlowSpec locks the flow row of id (not deleted) and returns the spec in
// effect as FlowView shows it (specInEffect) and the version.
func lockFlowSpec(tx *gorm.DB, id int64) (*Spec, int, error) {
	var f model.Flow
	err := tx.Clauses(forUpdate()).Select("version, draft, published").Where("id = ? AND deleted_at IS NULL", id).Take(&f).Error
	if err != nil {
		return nil, 0, err
	}
	auto := false
	if f.Version > 0 {
		err = tx.Model(&model.FlowVersion{}).Select("auto_timeout").Where("flow_id = ? AND version = ?", id, f.Version).Take(&auto).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, 0, err
		}
	}
	spec, _, _ := specInEffect(f.Draft, f.Published, auto)
	return spec, f.Version, nil
}

// sameSpec reports whether two specs say the same (as saved: total timeout
// 0 = automatic).
func sameSpec(a, b *Spec) bool {
	x, y := *a, *b
	x.SampleRate, y.SampleRate = 0, 0
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return bytes.Equal(ja, jb)
}

func (p *Plugin) deleteFlow(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	id, bad := parseID(req, "id")
	if bad != nil {
		return bad, nil
	}
	var resp *pluginv1.HTTPResponse
	err := p.configTx(ctx, func(tx *gorm.DB) error {
		var inUse bool
		err := tx.Table(model.Prefix+"flows f").Select(`f.enabled AND (EXISTS (SELECT 1 FROM `+model.Prefix+`flow_groups g WHERE g.flow_id = f.id)
				OR EXISTS (SELECT 1 FROM `+model.Prefix+`flow_accounts a WHERE a.flow_id = f.id))`).
			Where("f.id = ? AND f.deleted_at IS NULL", id).Clauses(forUpdate()).Take(&inUse).Error
		if err == nil && inUse {
			resp = pluginsdk.ErrorResponse(http.StatusConflict, "flow_in_use",
				"an enabled flow bound to groups or accounts cannot be deleted; disable it or unbind it first / 启用且已绑定分组或账号的流程不能删除，请先停用或解绑")
			return errRollback
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		res := tx.Model(&model.Flow{}).Where("id = ? AND deleted_at IS NULL", id).Update("deleted_at", p.now().UTC())
		if res.Error == nil && res.RowsAffected == 0 {
			resp = notFound("flow")
			return errRollback
		}
		if res.Error != nil {
			return res.Error
		}
		if err := tx.Where("flow_id = ?", id).Delete(&model.FlowGroup{}).Error; err != nil {
			return err
		}
		return tx.Where("flow_id = ?", id).Delete(&model.FlowAccount{}).Error
	})
	if resp != nil {
		return resp, nil
	}
	if err != nil {
		return nil, err
	}
	return pluginsdk.DataResponse(map[string]any{"id": id, "deleted": true}), nil
}

// publishSpec puts spec in effect as the given version of flow id (and
// writes it to the draft column too, which 0.15.x nodes show). A
// total_timeout_ms of 0 ("automatic") is resolved from the channel timeouts
// in the published spec only; the version row remembers it (auto_timeout)
// for a rollback. sample_rate is written 100 for the 0.15.x nodes of a
// rolling upgrade or a rollback, which read it from the spec (Spec.SampleRate).
func publishSpec(tx *gorm.DB, id int64, version int, spec *Spec, now time.Time, by *int64) error {
	spec.SampleRate = 100
	draft, _ := json.Marshal(spec)
	auto := spec.TotalTimeoutMs == 0
	if err := fillAutoTimeout(tx, spec); err != nil {
		return err
	}
	raw, _ := json.Marshal(spec)
	err := tx.Model(&model.Flow{}).Where("id = ?", id).Updates(map[string]any{"draft": json.RawMessage(draft), "published": json.RawMessage(raw),
		"version": version, "published_at": now, "published_by": by, "updated_at": now}).Error
	if err != nil {
		return err
	}
	return tx.Create(&model.FlowVersion{FlowID: id, Version: version, Spec: raw, PublishedAt: now, PublishedBy: by, AutoTimeout: auto}).Error
}

// fillAutoTimeout gives a spec without a total timeout the automatic one
// (the sum of each stage's slowest channel).
func fillAutoTimeout(db *gorm.DB, spec *Spec) error {
	if spec.TotalTimeoutMs > 0 {
		return nil
	}
	timeouts, err := auditorTimeouts(db)
	if err != nil {
		return err
	}
	spec.TotalTimeoutMs = spec.DefaultTotalTimeoutMs(func(a int64) int { return timeouts[a] })
	return nil
}

// auditorTimeouts maps live auditors to their channel timeout.
func auditorTimeouts(db *gorm.DB) (map[int64]int, error) {
	var rows []struct {
		ID        int64
		Type      string
		TimeoutMs int
	}
	err := db.Table(model.Prefix + "auditors a").Select("a.id, c.type, c.timeout_ms").Joins("JOIN " + model.Prefix + "channels c ON c.id = a.channel_id").
		Where("a.deleted_at IS NULL").Scan(&rows).Error
	out := make(map[int64]int, len(rows))
	for _, r := range rows {
		out[r.ID] = cmp.Or(max(r.TimeoutMs, 0), defaultChannelTimeoutMs[r.Type])
	}
	return out, err
}

// setFlowEnabled and setFlowScope change a column that takes effect at once,
// without a publish (PUT /flows/:id/enabled, /flows/:id/scope).
func (p *Plugin) setFlowEnabled(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(req.GetBody(), &in); err != nil || in.Enabled == nil {
		return pluginsdk.FieldErrorResponse("invalid body / 参数无效", pluginsdk.FieldErrors{}.Add("enabled", "required", "enabled is required / 请指定 enabled")), nil
	}
	return p.setFlowColumn(ctx, req, "enabled", *in.Enabled)
}

func (p *Plugin) setFlowScope(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in struct {
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(req.GetBody(), &in); err != nil || !validScope(in.Scope) {
		return pluginsdk.FieldErrorResponse("invalid body / 参数无效", pluginsdk.FieldErrors{}.Add("scope", "invalid_scope", "scope must be input, tools or all / 审核范围只能是 input、tools 或 all")), nil
	}
	return p.setFlowColumn(ctx, req, "scope", in.Scope)
}

// setFlowColumn sets column (a constant name) of the flow of the path to v.
func (p *Plugin) setFlowColumn(ctx context.Context, req *pluginv1.HTTPRequest, column string, v any) (*pluginv1.HTTPResponse, error) {
	id, bad := parseID(req, "id")
	if bad != nil {
		return bad, nil
	}
	var resp *pluginv1.HTTPResponse
	err := p.configTx(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&model.Flow{}).Where("id = ? AND deleted_at IS NULL", id).Updates(map[string]any{column: v, "updated_at": p.now().UTC()})
		if res.Error == nil && res.RowsAffected == 0 {
			resp = notFound("flow")
			return errRollback
		}
		return res.Error
	})
	if resp != nil {
		return resp, nil
	}
	if err != nil {
		return nil, err
	}
	return p.getFlow(ctx, req)
}
