package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// ProbeAccount executes a real upstream model probe and auto-clears verification/ban/error states on 200 OK (§2.2 #13).
func (e *Engine) ProbeAccount(ctx context.Context, acc AccountRecord, model, prompt string) ProbeResult {
	targetModel := cmp.Or(strings.TrimSpace(strings.TrimPrefix(model, "models/")), "gemini-2.5-flash")
	targetPrompt := cmp.Or(strings.TrimSpace(prompt), "Reply with OK")

	reqBody, _ := json.Marshal(map[string]any{
		"contents":         []map[string]any{{"role": "user", "parts": []map[string]any{{"text": targetPrompt}}}},
		"generationConfig": map[string]any{"maxOutputTokens": 128, "temperature": 0},
	})
	start := time.Now()
	out, err := e.ExecuteGenerate(ctx, GenerateInput{
		Account:       acc,
		Model:         targetModel,
		UpstreamModel: targetModel,
		RawBody:       reqBody,
		IsProbe:       true,
	})
	latency := max(time.Since(start).Milliseconds(), 1)
	if err != nil {
		he := e.toHubError(err, acc.ProxyURL, acc.Tokens.AccessToken, acc.Tokens.RefreshToken)
		return ProbeResult{
			OK:         false,
			Status:     "error",
			StatusCode: he.HTTPStatus,
			Transport:  transportACP,
			Model:      targetModel,
			LatencyMs:  latency,
			ErrorCode:  he.Code,
			Message:    he.Message,
			VerifyURL:  he.VerifyURL,
			AppealURL:  he.AppealURL,
		}
	}

	found := out.Account
	e.persist(ctx, acc, "probe success", func(ctx context.Context) error {
		defer e.InvalidatePeerCache()
		return e.accounts.ClearIssuesAndActivate(ctx, acc.ID, true)
	})
	acp.TruncateLogFile(acp.AccountDir(e.stateDir, acc.ID))
	return ProbeResult{
		OK:            true,
		Status:        "ok",
		StatusCode:    http.StatusOK,
		Transport:     out.Transport,
		Model:         targetModel,
		ResponseModel: cmp.Or(out.Summary.ModelVersion, targetModel),
		LatencyMs:     latency,
		OutputText:    out.Summary.OutputText,
		InputTokens:   out.Summary.InputTokens,
		OutputTokens:  out.Summary.OutputTokens,
		PlanType:      found.PlanType,
		PlanLabel:     cmp.Or(found.PlanLabel, TierLabelFor(found.PlanType)),
		ProjectID:     found.ProjectID,
	}
}

// QueryUsage fetches live 5h/7d/per-model quota windows, updates accounts.quota_json & weekly_reset_unix, and returns UsageResponse.
func (e *Engine) QueryUsage(ctx context.Context, acc AccountRecord) (*UsageResponse, *QuotaDTO, error) {
	if !e.isCurrent(acc) {
		return nil, nil, e.toHubError(staleAccountError(acc.ID), "")
	}
	settings := e.Settings()
	if err := checkRequiredProxy(acc.ProxyURL, settings); err != nil {
		return nil, nil, err
	}
	rawUsage, err := e.fetchUsageDoc(ctx, &acc, settings)
	if err != nil {
		return nil, nil, err
	}
	prevQuota := ParseStoredQuotaJSON(acc.QuotaJSON)
	quotaDTO, weeklyUnix := ParseUsageDoc(rawUsage, prevQuota, time.Now().UTC())
	rawJSON, _ := json.Marshal(quotaDTO)
	e.persist(ctx, acc, "quota", func(ctx context.Context) error {
		defer e.InvalidatePeerCache()
		return e.accounts.SaveAccountQuota(ctx, acc.ID, string(rawJSON), weeklyUnix)
	})
	acc.QuotaJSON, acc.WeeklyResetUnix = string(rawJSON), weeklyUnix

	usage := &UsageResponse{
		Windows:   quotaDTO.Windows,
		Models:    quotaDTO.Models,
		PlanType:  acc.PlanType,
		PlanLabel: cmp.Or(acc.PlanLabel, TierLabelFor(acc.PlanType)),
		ProjectID: acc.ProjectID,
		FetchedAt: quotaDTO.FetchedAt,
	}
	if refusal := e.checkAccountPolicy(ctx, acc, settings); refusal != nil {
		usage.PreflightBlocked, usage.PreflightReason = true, refusal.Message
	}
	return usage, &quotaDTO, nil
}

// checkAccountPolicy applies the rules that hold for every model: egress policy and family-group protection.
func (e *Engine) checkAccountPolicy(ctx context.Context, acc AccountRecord, settings HubSettings) *hubcore.HubError {
	peers := e.Peers(ctx)
	if err := checkEgressPolicy(acc, settings, peers.Egress); err != nil {
		return err
	}
	return checkBannedFamilyGroup(acc, ParseStoredQuotaJSON(acc.QuotaJSON), settings, peers.Weekly, time.Now())
}

// fetchUsageDoc runs `agy -p /usage` for acc and updates it with what agy found out about it.
func (e *Engine) fetchUsageDoc(ctx context.Context, acc *AccountRecord, settings HubSettings) ([]byte, error) {
	if err := e.checkBridge(); err != nil {
		return nil, err
	}
	var out []byte
	err := e.withACPRecovery(ctx, acc, func(tokens acp.TokenSync, _ uint64) error {
		raw, home, err := e.acpPool.RunUsageCommand(ctx, acp.TurnInput{
			AccountID:    acc.ID,
			AgyBin:       settings.AgyBin,
			ProxyURL:     acc.ProxyURL,
			RequireProxy: settings.RequireProxy,
			Timezone:     e.resolveAccountTimezone(*acc),
			Tokens:       tokens,
			CredVersion:  credVersion(acc.Generation),
		})
		out = raw
		if err == nil {
			e.persistAccountState(ctx, acc, home.AccountState)
		} else if home != nil && !isACPAuthRevoked(err) {
			e.persistAccountState(ctx, acc, acp.AccountState{RotatedRefresh: home.RotatedRefresh})
		}
		return err
	})
	if err != nil {
		return nil, e.handleACPFailure(ctx, *acc, "", err, false)
	}
	return out, nil
}

func isACPAuthRevoked(err error) bool {
	var ae *acp.ACPError
	return errors.As(err, &ae) && ae.AuthRevoked
}

func (e *Engine) resolveAccountTimezone(acc AccountRecord) string {
	if rep := ParseStoredEgressJSON(acc.EgressJSON); rep != nil {
		return ResolveIANATimezone(rep.Timezone, rep.Country, acc.ID)
	}
	return ResolveIANATimezone("", "", acc.ID)
}
