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
	trName, _ := e.ResolveTransport(e.Settings())
	if trName == "" {
		trName = "acp"
	}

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
			Transport:  trName,
			Model:      targetModel,
			LatencyMs:  latency,
			ErrorCode:  he.Code,
			Message:    he.Message,
			VerifyURL:  he.VerifyURL,
			AppealURL:  he.AppealURL,
		}
	}

	profPatch := e.refreshMissingProfile(ctx, acc)
	planType, planLabel, projectID := mergeDiscoveredMeta(acc, profPatch)
	e.persist(ctx, acc, "probe success", func(ctx context.Context) error {
		defer e.InvalidatePeerCache()
		return e.accounts.ClearIssuesAndActivate(ctx, acc.ID, profPatch, true)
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
		PlanType:      planType,
		PlanLabel:     cmp.Or(planLabel, TierLabelFor(planType)),
		ProjectID:     projectID,
	}
}

func (e *Engine) refreshMissingProfile(ctx context.Context, acc AccountRecord) *DiscoveredProfile {
	if acc.PlanType != "" && acc.ProjectID != "" {
		return nil
	}
	tok, err := e.ensureAccessToken(ctx, acc)
	if err != nil || tok == "" {
		return nil
	}
	disc, verify, _ := e.DiscoverGoogleAccount(ctx, acc.ID, tok, acc.ProxyURL)
	if verify.Required {
		return nil
	}
	return &disc
}

func mergeDiscoveredMeta(acc AccountRecord, patch *DiscoveredProfile) (planType, planLabel, projectID string) {
	planType, planLabel, projectID = acc.PlanType, acc.PlanLabel, acc.ProjectID
	if patch != nil {
		planType = cmp.Or(patch.PlanType, planType)
		planLabel = cmp.Or(patch.PlanLabel, planLabel)
		projectID = cmp.Or(patch.ProjectID, projectID)
	}
	return planType, planLabel, projectID
}

// QueryUsage fetches live 5h/7d/per-model quota windows, updates accounts.quota_json & weekly_reset_unix, and returns UsageResponse.
func (e *Engine) QueryUsage(ctx context.Context, acc AccountRecord) (*UsageResponse, *QuotaDTO, error) {
	if !e.isCurrent(acc) {
		return nil, nil, e.toHubError(staleAccountError(acc.ID), "")
	}
	settings := e.Settings()
	if err := checkRequiredProxy(acc, settings); err != nil {
		return nil, nil, err
	}
	rawModelQuota, rawSummary, profPatch, err := e.fetchUpstreamQuotaDocs(ctx, acc, settings)
	if err != nil {
		return nil, nil, err
	}
	prevQuota := ParseStoredQuotaJSON(acc.QuotaJSON)
	quotaDTO, weeklyUnix := ParseUpstreamQuotaPayloads(rawModelQuota, rawSummary, prevQuota, time.Now().UTC())
	rawJSON, _ := json.Marshal(quotaDTO)
	e.persist(ctx, acc, "quota", func(ctx context.Context) error {
		defer e.InvalidatePeerCache()
		return e.accounts.SaveAccountQuota(ctx, acc.ID, string(rawJSON), weeklyUnix, profPatch)
	})
	acc.QuotaJSON, acc.WeeklyResetUnix = string(rawJSON), weeklyUnix

	planType, planLabel, projectID := mergeDiscoveredMeta(acc, profPatch)
	usage := &UsageResponse{
		Windows:   quotaDTO.Windows,
		Models:    quotaDTO.Models,
		PlanType:  planType,
		PlanLabel: cmp.Or(planLabel, TierLabelFor(planType)),
		ProjectID: projectID,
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

func (e *Engine) fetchUpstreamQuotaDocs(ctx context.Context, acc AccountRecord, settings HubSettings) ([]byte, []byte, *DiscoveredProfile, error) {
	trName, trErr := e.ResolveTransport(settings)
	if trErr != nil {
		return nil, nil, nil, trErr
	}
	if trName == "acp" {
		return e.fetchACPUsageDoc(ctx, acc, settings)
	}

	profPatch := e.refreshMissingProfile(ctx, acc)
	_, _, discoveredProj := mergeDiscoveredMeta(acc, profPatch)
	project := e.resolveEffectiveProject(discoveredProj, settings)

	qPayload := map[string]any{}
	if project != "" {
		qPayload["project"] = project
	}
	qResp, err := e.doV1InternalWithAuth(ctx, acc, "retrieveUserQuota", qPayload, false)
	if err != nil {
		return nil, nil, nil, e.handleTransportFailure(ctx, acc, err, false)
	}
	qBytes, _ := readResponseBodyMaybeGzip(qResp, 2*1024*1024)
	_ = qResp.Body.Close()

	sBytes := e.tryFetchQuotaSummary(ctx, acc)
	if (qResp.StatusCode < 200 || qResp.StatusCode >= 300) && len(sBytes) == 0 {
		return nil, nil, nil, e.handleHTTPFailure(ctx, GenerateInput{Account: acc}, qResp, qBytes, false)
	}
	if qResp.StatusCode < 200 || qResp.StatusCode >= 300 {
		qBytes = nil
	}
	return qBytes, sBytes, profPatch, nil
}

func (e *Engine) fetchACPUsageDoc(ctx context.Context, acc AccountRecord, settings HubSettings) ([]byte, []byte, *DiscoveredProfile, error) {
	var out []byte
	err := e.withACPRecovery(ctx, &acc, func(tokens acp.TokenSync) error {
		raw, home, err := e.acpPool.RunUsageCommand(ctx, acp.TurnInput{
			AccountID:    acc.ID,
			AgyBin:       settings.AgyBin,
			ProxyURL:     acc.ProxyURL,
			RequireProxy: settings.RequireProxy,
			Timezone:     e.resolveAccountTimezone(acc),
			Tokens:       tokens,
			CredVersion:  credVersion(acc.Generation),
		})
		if home != nil && !isACPAuthRevoked(err) {
			email := ""
			if err == nil {
				email = home.DiscoveredEmail
			}
			e.persistACPRotatedTokens(ctx, acc, home.RotatedRefresh, email)
		}
		out = raw
		return err
	})
	if err != nil {
		return nil, nil, nil, e.handleACPFailure(ctx, acc, "", err, false)
	}
	return nil, out, nil, nil
}

func isACPAuthRevoked(err error) bool {
	var ae *acp.ACPError
	return errors.As(err, &ae) && ae.AuthRevoked
}

func (e *Engine) tryFetchQuotaSummary(ctx context.Context, acc AccountRecord) []byte {
	sResp, sErr := e.doV1InternalWithAuth(ctx, acc, "retrieveUserQuotaSummary", map[string]any{}, false)
	if sErr != nil {
		return nil
	}
	var sBytes []byte
	if sResp.StatusCode >= 200 && sResp.StatusCode < 300 {
		sBytes, _ = readResponseBodyMaybeGzip(sResp, 2*1024*1024)
	}
	_ = sResp.Body.Close()
	return sBytes
}

func (e *Engine) resolveAccountTimezone(acc AccountRecord) string {
	if rep := ParseStoredEgressJSON(acc.EgressJSON); rep != nil {
		return ResolveIANATimezone(rep.Timezone, rep.Country, acc.ID)
	}
	return ResolveIANATimezone("", "", acc.ID)
}
