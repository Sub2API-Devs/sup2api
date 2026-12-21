package clientsim

import (
	"cmp"
	"context"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// coldBootService returns the telemetry service when the account may run a background
// client process: telemetry is enabled, the host is bound and the account has a token.
func (s *Simulator) coldBootService(accountID int64, accessToken string) *bgtelemetry.Service {
	svc := s.svc.Load()
	if svc == nil || s.Host() == nil || accountID <= 0 || strings.TrimSpace(accessToken) == "" || !s.settings().EffectiveTelemetryEnabled() {
		return nil
	}
	return svc
}

// turnAuthFor resolves the background client auth and persona of an account.
func (s *Simulator) turnAuthFor(accountID int64, accountType string, creds account.Credentials, planType string) bgtelemetry.TurnAuthInput {
	acctClaim, plan := resolveClaimsWithJWTFallback(creds)
	agent := creds.ResolveAgent(s.settings())
	return bgtelemetry.TurnAuthInput{
		AccountType:      accountType,
		AccessToken:      creds.AccessToken,
		ChatGPTAccountID: acctClaim,
		InstallationID:   creds.EffectiveInstallationID(accountID),
		PlanType:         cmp.Or(codexprim.NormalizePlanType(planType), plan),
		FedRAMP:          account.IsFedRAMP(creds.IDToken),
		UserAgent:        agent.UserAgent,
		Originator:       agent.Originator,
	}
}

// wakeClientProcess asynchronously cold-boots (or keeps alive) the background client
// process for a /responses request the official CLI only sends from a running process
// (connection test, modelcheck probe), without touching session pools or thread state.
func (s *Simulator) wakeClientProcess(ctx context.Context, acc *pluginv1.Account, accountID int64, creds account.Credentials) {
	if svc := s.coldBootService(accountID, creds.AccessToken); svc != nil {
		svc.WakeAccountProcess(ctx, accountID, s.turnAuthFor(accountID, acc.GetType(), creds, ""), FormatAccountProxyURL(acc))
	}
}

// OnQuotaAccountTouch hands the credentials of a wham/usage read to the initial cold-boot
// coordination: armed (just created / re-authorized) accounts wake, idle ones never do.
func (s *Simulator) OnQuotaAccountTouch(ctx context.Context, acc *pluginv1.Account, creds account.Credentials, planType string) {
	if svc := s.coldBootService(acc.GetId(), creds.AccessToken); svc != nil {
		svc.OnQuotaAccountTouch(ctx, acc.GetId(), s.turnAuthFor(acc.GetId(), acc.GetType(), creds, planType), FormatAccountProxyURL(acc))
	}
}

// isProbeOrTestRequest reports modelcheck probes and connection tests.
func isProbeOrTestRequest(env wiredisguise.InboundEnvelope) bool {
	kind := strings.TrimSpace(env.RequestKind)
	return env.IsProbe || strings.EqualFold(kind, "probe") || strings.EqualFold(kind, "test")
}

// accountEventSchedulable reports whether a lifecycle event leaves the account usable:
// status absent, active or cooldown, and schedulable not explicitly false.
func accountEventSchedulable(payload string) bool {
	switch strings.ToLower(strings.TrimSpace(gjson.Get(payload, "status").String())) {
	case "", "active", "cooldown":
	default:
		return false
	}
	sch := gjson.Get(payload, "schedulable")
	return !sch.Exists() || sch.Type == gjson.Null || sch.Bool()
}

// initialBootArms collects the accounts a lifecycle event batch arms for the initial cold
// boot; a later disable or delete in the same batch disarms them before anything wakes.
type initialBootArms map[int64]int64

func (a initialBootArms) arm(accountID, occurredAtMs int64) { a[accountID] = occurredAtMs }

func (a initialBootArms) disarm(ctx context.Context, svc *bgtelemetry.Service, accountID int64) {
	delete(a, accountID)
	svc.ClearPendingInitialBoot(ctx, accountID)
}

func (s *Simulator) flushInitialBootArms(ctx context.Context, svc *bgtelemetry.Service, arms initialBootArms) {
	if len(arms) == 0 || !s.settings().EffectiveTelemetryEnabled() {
		return
	}
	for accountID, occurredAtMs := range arms {
		svc.ArmInitialAccountBoot(ctx, accountID, occurredAtMs)
	}
}
