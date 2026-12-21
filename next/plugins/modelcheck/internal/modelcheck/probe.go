package modelcheck

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

const (
	// probeRetention is how long finished interactive probe rows stay in the
	// table for polling before new probes trim them.
	probeRetention = time.Hour
	// maxModelLen bounds a custom model ID submitted to POST /probe.
	maxModelLen = 200
)

type probeBody struct {
	AccountID int64  `json:"account_id"`
	Model     string `json:"model"`
	Verifier  string `json:"verifier,omitempty"`
}

type probeCancelBody struct {
	AccountID int64   `json:"account_id"`
	IDs       []int64 `json:"ids"`
}

type probeCancelMessage struct {
	IDs []int64 `json:"ids"`
}

type probeDetail struct {
	TopModel          string               `json:"top_model"`
	TopProbability    float64              `json:"top_probability"`
	ProbabilityStatus string               `json:"probability_status"`
	TopCandidates     []verifier.Candidate `json:"top_candidates"`
	ValidSamples      int                  `json:"valid_samples"`
	ReferenceBuiltAt  string               `json:"reference_built_at"`
	Message           string               `json:"message"`
	CheckedAt         *time.Time           `json:"checked_at,omitempty"`
	Trace             *verifier.Trace      `json:"trace,omitempty"`
}

type probeItem struct {
	ID        int64  `json:"id"`
	AccountID int64  `json:"account_id"`
	Model     string `json:"model"`
	Verifier  string `json:"verifier"`
	Protocol  string `json:"protocol"`
	State     string `json:"state"`
	LatencyMs int64  `json:"latency_ms"`
	probeDetail
}

func probeItemOf(r model.Probe) probeItem {
	d := probeDetail{TopCandidates: []verifier.Candidate{}}
	if len(r.Detail) > 0 {
		_ = json.Unmarshal(r.Detail, &d)
	}
	if d.TopCandidates == nil {
		d.TopCandidates = []verifier.Candidate{}
	}
	return probeItem{
		ID:          r.ID,
		AccountID:   r.AccountID,
		Model:       r.Model,
		Verifier:    r.Verifier,
		Protocol:    r.Protocol,
		State:       r.State,
		LatencyMs:   r.LatencyMs,
		probeDetail: d,
	}
}

func validProbeModel(s string) bool {
	if s == "" || len(s) > maxModelLen || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// postProbe starts an interactive diagnostic verification of one (account,
// model) pair and returns its probe row immediately so the console modal can
// poll across cluster nodes without hitting the 30 s plugin HTTP timeout or
// reverse-proxy limits. Unlike POST /run, it works regardless of whether the
// global verification switch, account status switches or group rules cover the
// account, and never triggers auto_disable_on_mismatch.
func (p *Plugin) postProbe(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var body probeBody
	if err := pluginsdk.DecodeJSON(req, &body); err != nil {
		return pluginsdk.BadRequest("", "invalid_json", err.Error()), nil
	}
	if body.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id must be a positive account id"), nil
	}
	modelName := strings.TrimSpace(body.Model)
	if modelName == "" {
		return pluginsdk.BadRequest("model", "required", "model is required"), nil
	}
	if !validProbeModel(modelName) {
		return pluginsdk.BadRequest("model", "invalid", "model must not contain whitespace or control characters"), nil
	}
	verifierID := strings.TrimSpace(body.Verifier)
	if verifierID != "" && !p.verifiers.Has(verifierID) {
		return pluginsdk.BadRequest("verifier", "invalid", "unknown verifier "+verifierID), nil
	}

	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	cat, err := p.catalog(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	acct := cat.byID[body.AccountID]
	if acct == nil {
		return pluginsdk.ErrorResponse(http.StatusNotFound, "not_found", "account not found"), nil
	}
	ra := ruleAccount(acct)
	if len(ra.NativeProtocols) == 0 {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "no_native_protocol",
			"the account has no native chat protocol / 该账号不支持原生对话协议，无法进行指纹检测"), nil
	}
	if !ra.Supports(modelName) {
		return pluginsdk.ErrorResponse(http.StatusBadRequest, "model_not_supported",
			"the account does not serve this model on a native chat protocol / 该账号不在原生对话协议上提供此模型"), nil
	}

	if verifierID == "" {
		if mt, ok := cfg.Config.Target(ra).Find(modelName); ok && mt.Verifier != "" {
			verifierID = mt.Verifier
		} else if cfg.Config.Verifier != "" {
			verifierID = cfg.Config.Verifier
		} else {
			verifierID = rules.Default().Verifier
		}
	}

	now := p.now().UTC()
	_ = s.trimProbes(ctx, now.Add(-probeRetention))
	row := model.Probe{
		AccountID: body.AccountID,
		Model:     modelName,
		Verifier:  verifierID,
		Protocol:  ra.NativeProtocols[0],
		State:     model.StateRunning,
		Detail:    json.RawMessage("{}"),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.createProbe(ctx, &row); err != nil {
		return unavailable(err), nil
	}
	p.launchProbe(row)
	return pluginsdk.DataResponse(probeItemOf(row)), nil
}

// getProbes reads the live state and trace of the listed interactive probes of
// one account.
func (p *Plugin) getProbes(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	accountID, bad := queryID(req, "account_id")
	if bad != nil {
		return bad, nil
	}
	if accountID == 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id is required"), nil
	}
	ids := []int64{}
	for _, part := range strings.Split(pluginsdk.Query(req, "ids"), ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return pluginsdk.BadRequest("ids", "invalid", "ids must be positive ids separated by commas"), nil
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > maxAccountIDs {
		return pluginsdk.BadRequest("ids", "too_many", "at most 500 probe ids"), nil
	}
	if len(ids) == 0 {
		return pluginsdk.DataResponse(map[string]any{"items": []probeItem{}}), nil
	}
	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	rows, err := s.probes(ctx, accountID, ids)
	if err != nil {
		return unavailable(err), nil
	}
	now := p.now().UTC()
	staleCutoff := now.Add(-(runWindow + time.Minute))
	items := make([]probeItem, len(rows))
	for i, r := range rows {
		if r.State == model.StateRunning && r.CreatedAt.Before(staleCutoff) {
			r.State = model.StateError
			raw, _ := json.Marshal(probeDetail{Message: "probe timed out"})
			r.Detail = raw
			_ = s.finishProbe(ctx, r.ID, model.StateError, r.Protocol, max(now.Sub(r.CreatedAt).Milliseconds(), 0), raw, now)
		}
		items[i] = probeItemOf(r)
	}
	return pluginsdk.DataResponse(map[string]any{"items": items}), nil
}

// postProbeCancel marks the listed running probes of an account canceled and
// aborts their in-flight upstream calls on whichever cluster node started them.
func (p *Plugin) postProbeCancel(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var body probeCancelBody
	if err := pluginsdk.DecodeJSON(req, &body); err != nil {
		return pluginsdk.BadRequest("", "invalid_json", err.Error()), nil
	}
	if body.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id must be a positive account id"), nil
	}
	if len(body.IDs) > maxAccountIDs {
		return pluginsdk.BadRequest("ids", "too_many", "at most 500 probe ids"), nil
	}
	var ids []int64
	for _, id := range body.IDs {
		if id > 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return pluginsdk.DataResponse(map[string]any{"canceled": int64(0)}), nil
	}
	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	canceled, err := s.cancelProbes(ctx, body.AccountID, ids, p.now().UTC())
	if err != nil {
		return unavailable(err), nil
	}
	p.cancelProbesLocal(ids)
	if raw, err := json.Marshal(probeCancelMessage{IDs: ids}); err == nil && p.host != nil {
		if err := p.host.Publish(ctx, TopicProbeCancel, raw); err != nil {
			p.log.Warn("modelcheck: broadcast probe cancel failed", "error", err.Error())
		}
	}
	return pluginsdk.DataResponse(map[string]any{"canceled": canceled}), nil
}

func (p *Plugin) onProbeCancel(_ context.Context, msg pluginsdk.Broadcast) error {
	var body probeCancelMessage
	if len(msg.Payload) > 0 && json.Unmarshal(msg.Payload, &body) == nil {
		p.cancelProbesLocal(body.IDs)
	}
	return nil
}

func (p *Plugin) cancelProbesLocal(ids []int64) {
	p.probeMu.Lock()
	var cancels []context.CancelFunc
	for _, id := range ids {
		if cancel, ok := p.probes[id]; ok {
			delete(p.probes, id)
			cancels = append(cancels, cancel)
		}
	}
	p.probeMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (p *Plugin) cancelAllProbes() {
	p.probeMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(p.probes))
	for id, cancel := range p.probes {
		delete(p.probes, id)
		cancels = append(cancels, cancel)
	}
	p.probeMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (p *Plugin) launchProbe(row model.Probe) {
	pctx, cancel := context.WithTimeout(context.Background(), runWindow)
	p.probeMu.Lock()
	p.probes[row.ID] = cancel
	p.probeWg.Add(1)
	p.probeMu.Unlock()

	go func() {
		defer func() {
			p.probeMu.Lock()
			delete(p.probes, row.ID)
			p.probeMu.Unlock()
			cancel()
			p.probeWg.Done()
		}()
		p.executeProbe(pctx, row)
	}()
}

func (p *Plugin) executeProbe(ctx context.Context, row model.Probe) {
	started := time.Now()
	mt := rules.ModelTarget{Model: row.Model, Verifier: row.Verifier}
	done := p.verify(ctx, mt, row.AccountID)
	latencyMs := max(time.Since(started).Milliseconds(), 0)

	wctx, wcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wcancel()
	s, err := p.store(wctx)
	if err != nil {
		return
	}
	now := p.now().UTC()
	if ctx.Err() == context.Canceled {
		_, _ = s.cancelProbes(wctx, row.AccountID, []int64{row.ID}, now)
		return
	}

	candidates := []verifier.Candidate{}
	if len(done.result.TopCandidates) > 0 {
		_ = json.Unmarshal(done.result.TopCandidates, &candidates)
	}
	protocol := done.result.Protocol
	if protocol == "" {
		protocol = row.Protocol
	}
	detailRaw, _ := json.Marshal(probeDetail{
		TopModel:          done.result.TopModel,
		TopProbability:    done.result.TopProbability,
		ProbabilityStatus: done.result.ProbabilityStatus,
		TopCandidates:     candidates,
		ValidSamples:      done.result.ValidSamples,
		ReferenceBuiltAt:  done.result.ReferenceBuiltAt,
		Message:           done.result.Message,
		CheckedAt:         done.result.CheckedAt,
		Trace:             done.trace,
	})
	stored, err := s.finishProbeIfRunning(wctx, row.ID, done.result.State, protocol, latencyMs, detailRaw, now)
	if err != nil || !stored {
		// Canceled meanwhile: leave history and rule results untouched.
		return
	}
	if done.run != nil {
		if err := s.saveRun(wctx, *done.run); err != nil {
			p.log.Warn("modelcheck: store interactive probe history failed", "account_id", row.AccountID, "model", row.Model, "error", err.Error())
		}
	}
	// When the (account, model) is also covered by the active rules, refresh
	// its result badge without running reconcile (interactive probes are
	// diagnostic and never trigger auto_disable_on_mismatch).
	cfg, cerr := s.loadConfig(wctx)
	cat, aerr := p.catalog(wctx)
	if cerr == nil && aerr == nil {
		if acct := cat.byID[row.AccountID]; acct != nil && cfg.Config.Target(ruleAccount(acct)).Has(row.Model) {
			if err := s.saveResult(wctx, done.result); err == nil {
				p.publish(wctx)
			}
		}
	}
}

// ---------------------------------------------------------------- store methods

func (s store) createProbe(ctx context.Context, row *model.Probe) error {
	return s.with(ctx).Create(row).Error
}

func (s store) probes(ctx context.Context, accountID int64, ids []int64) ([]model.Probe, error) {
	var rows []model.Probe
	err := s.with(ctx).Where("account_id = ? AND id IN ?", accountID, ids).Order("id").Find(&rows).Error
	return rows, err
}

func (s store) finishProbe(ctx context.Context, id int64, state, protocol string, latencyMs int64, detail json.RawMessage, now time.Time) error {
	return s.with(ctx).Model(&model.Probe{}).Where("id = ?", id).Updates(map[string]any{
		"state": state, "protocol": protocol, "latency_ms": latencyMs, "detail": detail, "updated_at": now,
	}).Error
}

func (s store) finishProbeIfRunning(ctx context.Context, id int64, state, protocol string, latencyMs int64, detail json.RawMessage, now time.Time) (bool, error) {
	res := s.with(ctx).Model(&model.Probe{}).Where("id = ? AND state = ?", id, model.StateRunning).Updates(map[string]any{
		"state": state, "protocol": protocol, "latency_ms": latencyMs, "detail": detail, "updated_at": now,
	})
	return res.RowsAffected > 0, res.Error
}

func (s store) cancelProbes(ctx context.Context, accountID int64, ids []int64, now time.Time) (int64, error) {
	res := s.with(ctx).Model(&model.Probe{}).Where("account_id = ? AND id IN ? AND state = ?", accountID, ids, model.StateRunning).
		Updates(map[string]any{"state": model.StateCanceled, "updated_at": now})
	return res.RowsAffected, res.Error
}

func (s store) trimProbes(ctx context.Context, before time.Time) error {
	return s.with(ctx).Where("state <> ? AND updated_at < ?", model.StateRunning, before).Delete(&model.Probe{}).Error
}
