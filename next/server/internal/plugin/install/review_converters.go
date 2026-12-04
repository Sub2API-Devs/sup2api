package install

import (
	"context"
	"maps"
	"net/http"
	"slices"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/converters"
)

// What a version does to answers and conversions, as its review shows it
// (design #25 §H.4): who is answerable for the answers of its account
// types, the converters it declares, and the risks of both.

// ReviewAnswerMode says who is answerable for the answers of an account
// type on a platform: manifest.AnswerPlugin when the plugin writes those of
// any endpoint itself, else manifest.AnswerPassthrough.
type ReviewAnswerMode struct {
	AccountType string `json:"account_type"`
	Platform    string `json:"platform"`
	Answer      string `json:"answer"`
}

// Codes and the level of a ReviewRisk.
const (
	RiskAnswerPlugin = "answer_plugin"
	RiskConverter    = "converter"
	RiskHigh         = "high"
)

// ReviewRisk is something the version does that an administrator must
// know before approving it. New: the version it replaces does not do it
// (always on a first install); the console makes the administrator
// acknowledge the new risks of level high one by one.
type ReviewRisk struct {
	Code    string `json:"code"`
	Level   string `json:"level"`
	New     bool   `json:"new"`
	Message string `json:"message"`
}

// AnswerModes lists the answer modes of account types, in declaration
// order; never nil.
func AnswerModes(types []manifest.AccountType) []ReviewAnswerMode {
	out := []ReviewAnswerMode{}
	for _, at := range types {
		for _, ap := range at.Platforms {
			mode := ReviewAnswerMode{AccountType: at.ID, Platform: ap.Platform, Answer: manifest.AnswerPassthrough}
			if ap.Answer == manifest.AnswerPlugin || slices.Contains(slices.Collect(maps.Values(ap.AnswerByEndpoint)), manifest.AnswerPlugin) {
				mode.Answer = manifest.AnswerPlugin
			}
			out = append(out, mode)
		}
	}
	return out
}

// riskCodes are the codes of the risks of m, in the order they are shown.
func riskCodes(m *manifest.Manifest) []string {
	var out []string
	if slices.ContainsFunc(AnswerModes(m.AccountTypes), func(a ReviewAnswerMode) bool { return a.Answer == manifest.AnswerPlugin }) {
		out = append(out, RiskAnswerPlugin)
	}
	if len(m.Converters) > 0 {
		out = append(out, RiskConverter)
	}
	return out
}

// risks lists the risks of m; prior is the manifest of the version it
// replaces, nil for a first install. Never nil.
func risks(ctx context.Context, m, prior *manifest.Manifest) []ReviewRisk {
	var had []string
	if prior != nil {
		had = riskCodes(prior)
	}
	messages := map[string]string{
		RiskAnswerPlugin: core.Text(ctx, "writes the answers sent to clients itself, and decides the usage that is billed", "生成给客户端的回答，并决定计费用量"),
		RiskConverter:    core.Text(ctx, "converts requests and writes the answers sent to clients", "转换请求，并生成给客户端的回答"),
	}
	out := []ReviewRisk{}
	for _, code := range riskCodes(m) {
		out = append(out, ReviewRisk{Code: code, Level: RiskHigh, New: !slices.Contains(had, code), Message: messages[code]})
	}
	return out
}

// ErrAnswerRiskForbidden refuses an approval of a version that starts
// writing or converting answers by an operator without plugin:grant:high
// (design #25 §H.4); details name the risks and the permission.
var ErrAnswerRiskForbidden = core.NewError(http.StatusForbidden, "answer_risk_forbidden",
	"approving a plugin that writes or converts the answers sent to clients requires "+PermGrantHigh)

// newHighRisks are the codes of the risks of level high the replaced
// version does not have.
func newHighRisks(rs []ReviewRisk) []string {
	var out []string
	for _, k := range rs {
		if k.New && k.Level == RiskHigh {
			out = append(out, k.Code)
		}
	}
	return out
}

// newHighRisk reports a risk of level high the replaced version does not
// have: an upgrade bringing one is not approved without an administrator
// (carryOverConsent), and approving it takes plugin:grant:high
// (checkAnswerRisks).
func (r *Review) newHighRisk() bool { return len(newHighRisks(r.Risks)) > 0 }

// priorManifest is the manifest of the version upgradeFrom of plugin key
// that a new one replaces; nil for a first install ("").
func priorManifest(ctx context.Context, q *gorm.DB, key, upgradeFrom string) (*manifest.Manifest, error) {
	if upgradeFrom == "" {
		return nil, nil
	}
	return LoadManifest(ctx, q, key, upgradeFrom)
}

// checkAnswerRisks verifies the operator may approve what version of the
// plugin starts doing to answers: a risk of level high the version it
// replaces does not have (as its review shows it, Review.Risks) takes
// plugin:grant:high, else ErrAnswerRiskForbidden. Risks the replaced
// version has were approved with it; built-in plugins ship with the image.
// Only an approval checks it: enabling or upgrading to an approved version
// goes by that approval.
func (s *Service) checkAnswerRisks(ctx context.Context, tx *gorm.DB, actorID int64, version string, c *consentable) error {
	if isSystem(ctx) {
		return nil
	}
	upgradeFrom := ""
	if c.upgrade {
		var err error
		if upgradeFrom, err = s.runningVersion(ctx, tx, c.manifest.ID(), version); err != nil {
			return err
		}
	}
	prior, err := priorManifest(ctx, tx, c.manifest.ID(), upgradeFrom)
	if err != nil {
		return err
	}
	codes := newHighRisks(risks(ctx, c.manifest, prior))
	if len(codes) == 0 {
		return nil
	}
	ok, err := s.d.Authz.Can(ctx, actorID, PermGrantHigh)
	if err != nil || ok {
		return err
	}
	return ErrAnswerRiskForbidden.WithDetails(map[string]any{"permission": PermGrantHigh, "risks": codes})
}

// noteConverters fills the answer modes, the risks (against the version
// upgradeFrom, "" for a first install), the converters the version
// declares and the warnings of keeping every provider there is now.
func (s *Service) noteConverters(ctx context.Context, q *gorm.DB, r *Review, m *manifest.Manifest, upgradeFrom string) error {
	prior, err := priorManifest(ctx, q, m.ID(), upgradeFrom)
	if err != nil {
		return err
	}
	r.AnswerModes, r.Risks = AnswerModes(m.AccountTypes), risks(ctx, m, prior)
	r.Converters, r.Warnings = []converters.Offer{}, []converters.Warning{}
	if s.d.Converters == nil {
		return nil
	}
	offers, err := s.d.Converters.Offers(ctx, m.ID(), m.Version, m)
	if err != nil {
		return err
	}
	r.Converters, r.Warnings = offers, converters.Warnings(ctx, m.ID(), offers, converters.Choices{})
	return nil
}

// keepConverterChoices checks the answers c of a consent to version of m
// against the converters it declares, keeps them on the version for when
// it runs (converters.StoreChoices) and returns what they leave out of
// effect; never nil.
func (s *Service) keepConverterChoices(ctx context.Context, tx *gorm.DB, m *manifest.Manifest, c converters.Choices, actorID int64) ([]converters.Warning, error) {
	if s.d.Converters == nil || len(m.Converters) == 0 && len(c.ConverterChoices) == 0 {
		return []converters.Warning{}, nil
	}
	offers, err := s.d.Converters.Offers(ctx, m.ID(), m.Version, m)
	if err != nil {
		return nil, err
	}
	if fe := converters.CheckChoices(offers, c); len(fe) > 0 {
		return nil, core.InvalidFields(fe...).WithMessage("converter_choices do not match the converters the version declares")
	}
	if err := s.d.Converters.StoreChoices(ctx, tx, m.ID(), m.Version, c, actorID); err != nil {
		return nil, err
	}
	return converters.Warnings(ctx, m.ID(), offers, c), nil
}

// ConverterChoices is what the answers in force for version of plugin key
// leave out of effect of the converters it declares. Answers given in c
// (an enable or an upgrade carrying them) are checked and kept on the
// version first, over those of its consent; without any, those kept on
// the version stand, confirmed when c confirms. Never nil.
func (s *Service) ConverterChoices(ctx context.Context, key, version string, c converters.Choices, actorID int64) ([]converters.Warning, error) {
	if s.d.Converters == nil || version == "" {
		return []converters.Warning{}, nil
	}
	m, err := LoadManifest(ctx, s.d.DB.Gorm, key, version)
	if err != nil {
		return nil, err
	}
	if len(c.ConverterChoices) > 0 {
		return s.keepConverterChoices(ctx, s.d.DB.Gorm, m, c, actorID)
	}
	if len(m.Converters) == 0 {
		return []converters.Warning{}, nil
	}
	kept, err := s.d.Converters.StoredChoices(ctx, key, version)
	if err != nil {
		return nil, err
	}
	// A confirmation alone confirms the answers that wait.
	if c.ConfirmBuiltin && !kept.ConfirmBuiltin && len(kept.ConverterChoices) > 0 {
		kept.ConfirmBuiltin = true
		return s.keepConverterChoices(ctx, s.d.DB.Gorm, m, kept, actorID)
	}
	offers, err := s.d.Converters.Offers(ctx, key, version, m)
	if err != nil {
		return nil, err
	}
	return converters.Warnings(ctx, key, offers, kept), nil
}
