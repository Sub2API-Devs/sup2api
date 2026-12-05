package converters

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// The protocols and conversion page (design #25 §H.3). The accounts of a
// protocol (GET /protocols/:protocol/accounts) are the account module's.

// PermRead is the permission of reading the protocols and their
// converters.
const PermRead = "plugin:read"

// RegisterRoutes mounts the routes of the protocols page.
func (s *Service) RegisterRoutes(r *httpapi.Router) {
	r.Perm("GET", "/protocols", PermRead, s.listProtocols)
	r.Perm("GET", "/protocols/matrix", PermRead, s.matrix)
	r.Perm("GET", "/protocols/events", PermRead, s.events)
	r.Perm("PUT", "/protocols/:protocol/converters/inbound", PermManage, s.putInbound)
}

// Codes of a ProtocolView's warnings.
const (
	WarnNoInbound = "no_inbound_converter"
	WarnOwnerGone = "owner_gone"
	WarnUnhealthy = "converter_unhealthy"
	WarnStale     = "stale_accounts"
)

// Health (owner: gateway) reports how a plugin's converter did in the last
// hour. Without one every converter is healthy.
type Health interface {
	ConverterHealth(p convert.Provider) HealthView
}

// HealthView is the last hour of a plugin's converter; zero for the
// core's.
type HealthView struct {
	Failures int     `json:"failures_1h"`
	P99Ms    float64 `json:"p99_ms"`
	// Calls is what Failures is out of (Unhealthy).
	Calls int `json:"-"`
}

// ActiveView is the provider in effect on a side.
type ActiveView struct {
	Provider string                 `json:"provider"`
	Version  string                 `json:"version"`
	State    convert.CandidateState `json:"state"`
}

// CandidateView is a provider of a side that is not in effect. Reason is
// one of convert's Reason* or ReasonDisabled; CanActivate says an
// administrator may switch the side to it.
type CandidateView struct {
	ActiveView
	Reason      string `json:"reason"`
	CanActivate bool   `json:"can_activate"`
}

// ChoiceView is who an administrator chose for the inbound side: the
// owner, with nulls, while nobody chose.
type ChoiceView struct {
	Provider string     `json:"provider"`
	ChosenBy *string    `json:"chosen_by"`
	ChosenAt *time.Time `json:"chosen_at"`
}

// SideView is one side of a protocol. Active is null when nobody provides
// it; Choice is the inbound side's, Replaceable the outbound side's.
type SideView struct {
	Active      *ActiveView     `json:"active"`
	Candidates  []CandidateView `json:"candidates"`
	Choice      *ChoiceView     `json:"choice,omitempty"`
	Replaceable *bool           `json:"replaceable,omitempty"`
}

// WarningView is one thing about a protocol that needs an administrator.
type WarningView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ProtocolView is one protocol of GET /protocols.
type ProtocolView struct {
	Protocol string             `json:"protocol"`
	Label    core.LocalizedText `json:"label"`
	Platform string             `json:"platform"`
	// Owner is "core" or the key of the plugin declaring the protocol's
	// platform; "" when no installed plugin declares it.
	Owner    string                `json:"owner"`
	Domain   string                `json:"domain"`
	Inbound  SideView              `json:"inbound"`
	Outbound SideView              `json:"outbound"`
	Accounts core.ProtocolAccounts `json:"accounts"`
	Health   HealthView            `json:"health"`
	Warnings []WarningView         `json:"warnings"`
}

// sideView is st as the page shows it.
func sideView(st *convert.SideStatus) SideView {
	v := SideView{Candidates: []CandidateView{}}
	if st == nil {
		return v
	}
	for _, c := range st.Candidates {
		a := ActiveView{Provider: c.Plugin, Version: c.Version, State: c.State}
		if c.State != convert.StateInactive {
			v.Active = &a
			continue
		}
		v.Candidates = append(v.Candidates, CandidateView{ActiveView: a, Reason: c.Reason, CanActivate: activatable(c)})
	}
	return v
}

// activatable reports a candidate an administrator may switch its side
// to: an inbound converter of a running plugin, given once, that is not
// the one chosen already (it waits for its plugin to be enabled).
func activatable(c convert.Candidate) bool {
	return c.Side.Replaceable() && !slices.Contains([]string{ReasonDisabled, convert.ReasonDuplicate, convert.ReasonChosenNotEnabled}, c.Reason)
}

// protocolViews assembles GET /protocols: the protocols with a converter
// on either side, in the order of the generation's endpoints, then those
// no running platform declares.
func (s *Service) protocolViews(ctx context.Context) ([]ProtocolView, error) {
	sides, err := s.Status(ctx)
	if err != nil {
		return nil, err
	}
	choices, err := s.choiceViews(ctx)
	if err != nil {
		return nil, err
	}
	accounts := map[string]core.ProtocolAccounts{}
	if s.d.Usage != nil {
		if accounts, err = s.d.Usage.ProtocolAccounts(ctx); err != nil {
			return nil, err
		}
	}
	var g core.Generation
	if s.d.Registry != nil {
		g = s.d.Registry.Current()
	}
	out := []ProtocolView{}
	for _, p := range protocolOrder(g, sideProtocols(sides)) {
		in, outb := findSide(sides, p, convert.SideInbound), findSide(sides, p, convert.SideOutbound)
		v := ProtocolView{Protocol: p, Label: core.ProtocolLabel(g, p), Domain: core.ProtocolDomainIn(g, p),
			Inbound: sideView(in), Outbound: sideView(outb), Accounts: accounts[p]}
		v.Owner = ownerIn(in, outb)
		if g != nil {
			if pb, ok := g.PlatformForProtocol(p); ok {
				v.Platform = pb.Platform.ID
			}
		}
		choice, chosen := choices[p]
		if !chosen {
			choice = ChoiceView{Provider: v.Owner}
		}
		v.Inbound.Choice, v.Outbound.Replaceable = &choice, new(bool)
		v.Health = s.health(in)
		v.Warnings = warnings(ctx, v)
		out = append(out, v)
	}
	return out, nil
}

// ownerIn is the owner the statuses of a protocol's sides tell.
func ownerIn(sides ...*convert.SideStatus) string {
	for _, st := range sides {
		if st != nil && st.Owner != "" {
			return st.Owner
		}
	}
	return ""
}

// protocolOrder puts protocols in the order of the page: those of g's
// endpoints in their order, then the others as given, each once.
func protocolOrder(g core.Generation, protocols []string) []string {
	out := []string{}
	if g != nil {
		for _, e := range g.Endpoints() {
			if p := e.Endpoint.Protocol; slices.Contains(protocols, p) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	for _, p := range protocols {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// sideProtocols are the protocols of sides, in their order.
func sideProtocols(sides []convert.SideStatus) []string {
	out := make([]string, len(sides))
	for i, st := range sides {
		out[i] = st.Protocol
	}
	return out
}

// findSide is the status of a side in sides, nil when it has no converter.
func findSide(sides []convert.SideStatus, protocol string, side convert.Side) *convert.SideStatus {
	if i := slices.IndexFunc(sides, func(st convert.SideStatus) bool { return st.Protocol == protocol && st.Side == side }); i >= 0 {
		return &sides[i]
	}
	return nil
}

// health is the health of the plugin converter in effect on the inbound
// side in; zero for the core's and without a Health.
func (s *Service) health(in *convert.SideStatus) HealthView {
	if s.d.Health == nil || in == nil || in.Active == "" || in.Active == convert.ProviderCore {
		return HealthView{}
	}
	i := slices.IndexFunc(in.Candidates, func(c convert.Candidate) bool { return c.Plugin == in.Active })
	if i < 0 {
		return HealthView{}
	}
	return s.d.Health.ConverterHealth(in.Candidates[i].Provider)
}

// warnings lists what about v needs an administrator; never nil.
func warnings(ctx context.Context, v ProtocolView) []WarningView {
	out := []WarningView{}
	add := func(code, en, zh string) { out = append(out, WarningView{Code: code, Message: core.Text(ctx, en, zh)}) }
	if v.Inbound.Active == nil {
		add(WarnNoInbound, "no converter parses requests of this protocol now", "这个协议当前没有生效的入站转换器")
		if slices.ContainsFunc(v.Inbound.Candidates, func(c CandidateView) bool { return c.CanActivate }) {
			add(WarnOwnerGone, "the owner of the protocol provides no converter; another provider can be switched to", "协议的所有者没有提供转换器，可以切换到候选的提供者")
		}
	}
	if Unhealthy(v.Health.Failures, v.Health.Calls) {
		add(WarnUnhealthy, "the plugin converter in effect keeps failing", "生效的插件转换器持续失败")
	}
	if v.Accounts.Stale > 0 {
		add(WarnStale, "some accounts have this protocol ticked while no conversion serves it", "有账号勾选了这个协议，但当前没有可用的转换器")
	}
	return out
}

// choiceRowView is a choice with the e-mail of who made it.
type choiceRowView struct {
	Protocol string    `gorm:"column:protocol"`
	Provider string    `gorm:"column:provider_plugin_key"`
	ChosenAt time.Time `gorm:"column:chosen_at"`
	Email    *string   `gorm:"column:email"`
}

// chosenBy selects the choices with the e-mail of who made each.
func chosenBy(db *gorm.DB) *gorm.DB {
	return db.Table("protocol_converter_choices AS c").
		Select("c.protocol, c.provider_plugin_key, c.chosen_at, u.email").
		Joins("LEFT JOIN users u ON u.id = c.chosen_by")
}

// choiceViews reads the choices by protocol.
func (s *Service) choiceViews(ctx context.Context) (map[string]ChoiceView, error) {
	var rows []choiceRowView
	if err := chosenBy(store.G(ctx, s.d.DB.Gorm)).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]ChoiceView, len(rows))
	for _, r := range rows {
		out[r.Protocol] = ChoiceView{Provider: r.Provider, ChosenBy: r.Email, ChosenAt: &r.ChosenAt}
	}
	return out, nil
}

func (s *Service) listProtocols(c *gin.Context) {
	views, err := s.protocolViews(c.Request.Context())
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	httpapi.OK(c, gin.H{"protocols": views})
}

// MatrixCell is one conversion of GET /protocols/matrix. Domain is the
// client protocol's (core.ProtocolDomain: chat, images, embeddings,
// count_tokens, other), what the page groups the matrix by.
type MatrixCell struct {
	Client           string `json:"client"`
	Upstream         string `json:"upstream"`
	Domain           string `json:"domain"`
	Grade            string `json:"grade"`
	InboundProvider  string `json:"inbound_provider"`
	OutboundProvider string `json:"outbound_provider"`
	// Kind is "form" for a form conversion (core.Conversion.Form, CONTRACTS
	// §155): one API in its other stream mode, the core's, lossless, no
	// conversion between protocols. Absent for any other.
	Kind string `json:"kind,omitempty"`
}

// MatrixProtocol is one protocol of GET /protocols/matrix with its domain.
type MatrixProtocol struct {
	Protocol string `json:"protocol"`
	Domain   string `json:"domain"`
}

// matrix serves GET /protocols/matrix: every pair that converts under the
// converters in effect, {protocols, domains, cells}, the cells by client
// then upstream protocol; domains gives each of protocols its domain.
func (s *Service) matrix(c *gin.Context) {
	ctx := c.Request.Context()
	sel, _, err := s.selection(ctx, nil)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	reg, sides, err := convert.Bind(sel)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	var g core.Generation
	if s.d.Registry != nil {
		g = s.d.Registry.Current()
	}
	cells := []MatrixCell{}
	protocols := sideProtocols(sides)
	for _, p := range reg.Pairs() {
		conv, _ := reg.Conversion(p.From, p.To)
		cells = append(cells, MatrixCell{Client: p.From, Upstream: p.To, Domain: core.ProtocolDomainIn(g, p.From), Grade: conv.Grade,
			InboundProvider: conv.Inbound.Provider, OutboundProvider: conv.Outbound.Provider, Kind: conv.Kind()})
		protocols = append(protocols, p.From, p.To)
	}
	ordered := protocolOrder(g, protocols)
	domains := make([]MatrixProtocol, len(ordered))
	for i, p := range ordered {
		domains[i] = MatrixProtocol{Protocol: p, Domain: core.ProtocolDomainIn(g, p)}
	}
	httpapi.OK(c, gin.H{"protocols": ordered, "domains": domains, "cells": cells})
}

// putInbound serves PUT /protocols/:protocol/converters/inbound: body
// {provider, confirm_builtin, dry_run}. It hands the inbound side to
// provider ("core" or a plugin's key; the protocol's owner takes the
// choice back) and answers the protocol as GET /protocols lists it. With
// dry_run it changes nothing and answers {impact}.
func (s *Service) putInbound(c *gin.Context) {
	var in struct {
		Provider       string `json:"provider"`
		ConfirmBuiltin bool   `json:"confirm_builtin"`
		DryRun         bool   `json:"dry_run"`
	}
	if !httpapi.BindJSON(c, &in) {
		return
	}
	ctx := audit.WithClientIP(c.Request.Context(), c.ClientIP())
	protocol := c.Param("protocol")
	sides, err := s.Status(ctx)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	st := findSide(sides, protocol, convert.SideInbound)
	switch {
	case st == nil:
		httpapi.Fail(c, core.ErrNotFound.WithMessage("no converter parses this protocol"))
		return
	case in.DryRun:
		impact, err := s.impact(ctx, protocol)
		if err != nil {
			httpapi.Fail(c, err)
			return
		}
		httpapi.OK(c, gin.H{"impact": impact})
		return
	case !slices.ContainsFunc(st.Candidates, func(cd convert.Candidate) bool {
		return cd.Plugin == in.Provider && (cd.State != convert.StateInactive || activatable(cd))
	}):
		httpapi.Fail(c, core.InvalidFields(core.FieldError{Field: "provider", Code: "not_found",
			Message: core.Text(ctx, "no converter of this provider can serve the protocol", "这个提供者没有可以启用的该协议转换器")}))
		return
	}
	actor, _ := core.UserID(ctx)
	if _, err := s.Choose(ctx, ChooseInput{Protocol: protocol, Provider: in.Provider, ConfirmBuiltin: in.ConfirmBuiltin, Actor: actor}); err != nil {
		httpapi.Fail(c, err)
		return
	}
	views, err := s.protocolViews(ctx)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	i := slices.IndexFunc(views, func(v ProtocolView) bool { return v.Protocol == protocol })
	if i < 0 {
		httpapi.Fail(c, core.ErrNotFound.WithMessage("no converter parses this protocol"))
		return
	}
	httpapi.OK(c, views[i])
}

// EventView is one change of a protocol's converter (GET
// /protocols/events): an audit row of AuditTarget. Actor is the e-mail of
// who made it, null for the core's reverts.
type EventView struct {
	ID       int64        `json:"id"`
	At       time.Time    `json:"at"`
	Action   string       `json:"action"`
	Protocol string       `json:"protocol"`
	Side     convert.Side `json:"side"`
	From     string       `json:"from"`
	To       string       `json:"to"`
	Actor    *string      `json:"actor"`
	Reason   string       `json:"reason,omitempty"`
}

// maxEvents bounds an answer of GET /protocols/events.
const maxEvents = 200

// eventRows selects the changes of converters, the newest first, at most
// maxEvents: of one protocol's inbound side when protocol is not empty,
// after since when it is not zero.
func eventRows(db *gorm.DB, protocol string, since time.Time) *gorm.DB {
	q := db.Table("audit_logs AS a").
		Select("a.id, a.created_at, a.detail, u.email").
		Joins("LEFT JOIN users u ON u.id = a.user_id").
		Where("a.target_type = ?", AuditTarget).
		Order("a.id DESC").Limit(maxEvents)
	if protocol != "" {
		q = q.Where("a.target_id = ?", Change{Protocol: protocol, Side: convert.SideInbound}.target())
	}
	if !since.IsZero() {
		q = q.Where("a.created_at > ?", since)
	}
	return q
}

// events serves GET /protocols/events: {items}, the newest first;
// ?protocol keeps one protocol's, ?since (RFC 3339) the later ones.
func (s *Service) events(c *gin.Context) {
	var since time.Time
	if raw := c.Query("since"); raw != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, raw); err != nil {
			httpapi.Fail(c, core.InvalidFields(core.FieldError{Field: "since", Code: "invalid", Message: "since is an RFC 3339 time"}))
			return
		}
	}
	var rows []struct {
		model.AuditLog
		Email *string `gorm:"column:email"`
	}
	if err := eventRows(store.G(c.Request.Context(), s.d.DB.Gorm), c.Query("protocol"), since).Find(&rows).Error; err != nil {
		httpapi.Fail(c, err)
		return
	}
	items := make([]EventView, len(rows))
	for i, r := range rows {
		var ch Change
		_ = json.Unmarshal(r.Detail, &ch)
		items[i] = EventView{ID: r.ID, At: r.CreatedAt, Action: ch.Action, Protocol: ch.Protocol, Side: ch.Side,
			From: ch.From, To: ch.To, Actor: r.Email, Reason: ch.Reason}
	}
	httpapi.OK(c, gin.H{"items": items})
}
