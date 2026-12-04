// Package converters keeps the administrators' choices of who provides the
// inbound side of a protocol (protocol_converter_choices, design #25 §D.3
// and §E.2), takes a choice back when its provider can no longer provide,
// and tells the plugin administrators about converters that need them.
//
// Who is in effect is decided by convert.Select from what the database
// says: the choices, who owns each protocol, and whether the plugin of a
// choice is enabled. A choice is in effect on a node while its plugin is
// enabled and the node has loaded its converter; otherwise the owner
// provides there, so a choice never leaves a protocol unconverted (T10b).
// Taking a choice back follows the database as well (the plugin is gone,
// disabled, or its version in use no longer declares the side), never what
// a node happens to run.
package converters

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// Audit actions and their target (audit_logs): the target id is
// "<protocol>/<side>", the detail a Change.
const (
	AuditChoose = "converter.choose"
	AuditRevert = "converter.revert"
	AuditTarget = "protocol_converter"
)

// What a Change was (Change.Action).
const (
	ActionChoose = "choose" // chosen while installing or upgrading the provider
	ActionSwitch = "switch" // switched by an administrator afterwards
	ActionRevert = "revert" // taken back by the core
)

// Why the core took a choice back (Change.Reason).
const (
	ReasonUninstalled = "plugin_uninstalled"
	ReasonDisabled    = "plugin_disabled"
	ReasonUndeclared  = "no_longer_declared" // the version in use declares no such converter
)

// PermManage is the permission of the administrators the core tells about
// converters.
const PermManage = "plugin:manage"

// MessageType is the type of the plugin:events message telling every node
// the choices changed.
const MessageType = "converters"

// ErrBuiltinUnconfirmed: replacing the converter of a protocol of the core
// takes a second confirmation.
var ErrBuiltinUnconfirmed = core.NewError(http.StatusConflict, "builtin_replace_unconfirmed",
	"replacing the converter of a built-in protocol needs confirm_builtin")

// ErrNotDeclared: the plugin declares no inbound converter of the protocol.
var ErrNotDeclared = core.NewError(http.StatusConflict, "converter_not_declared",
	"the plugin declares no inbound converter of this protocol")

// lockKey serializes the writers of protocol_converter_choices.
const lockKey = "protocol_converter_choices"

// Choice is a row of protocol_converter_choices.
type Choice struct {
	convert.Choice
	// Owner is the protocol's owner when the choice was made; "" when no
	// installed plugin declared the protocol then.
	Owner    string
	ChosenBy int64
	ChosenAt time.Time
}

// Change is one change of who provides a side: the detail of its audit
// row.
type Change struct {
	Protocol string       `json:"protocol"`
	Side     convert.Side `json:"side"`
	From     string       `json:"from"`
	To       string       `json:"to"`
	Action   string       `json:"action"`
	Reason   string       `json:"reason,omitempty"`
}

func (c Change) target() string { return c.Protocol + "/" + string(c.Side) }

// Deps are the collaborators of Service; all but DB may be nil.
type Deps struct {
	DB *store.DB
	// Registry tells when the plugins this node runs change, and orders
	// and labels the protocols of the protocols page.
	Registry core.PluginRegistry
	// Node names this node in what it tells about itself.
	Node string
	// Bus tells the other nodes the choices changed.
	Bus core.Bus
	// Notifier, Recorder and Holders send the notifications (notice.go).
	Notifier core.Notifier
	Recorder core.NotificationRecorder
	Holders  core.PermissionHolders
	// Usage counts the accounts a change of converter touches.
	Usage core.ProtocolUsage
	// Health reports how the plugins' converters do; nil is what this
	// node counted itself (ConverterHealth).
	Health Health
	// CallTimeout is the time a plugin's converter is given for one call
	// (the gateway's converter_call_timeout_ms), read at every call; nil
	// is no limit.
	CallTimeout func(context.Context) time.Duration
}

// Service owns protocol_converter_choices.
type Service struct {
	d Deps

	held atomic.Pointer[held]
	// refreshMu serializes Refresh, so what a later Refresh read is never
	// replaced by what an earlier one did.
	refreshMu sync.Mutex
	// afterRead, of tests, runs between a Refresh reading the database and
	// keeping what it read.
	afterRead func()
	// live is what this node converts with (live.go); bindMu serializes
	// binding it and guards absent, calls counts the calls of the plugins'
	// converters.
	live   atomic.Pointer[live]
	bindMu sync.Mutex
	absent map[string]absence
	calls  convert.Health

	mu        sync.Mutex
	listeners []func()
	wake      chan struct{}
	// reconcile: the next pass of the loop reconciles, not only reads;
	// reconciled counts the passes that did.
	reconcile  atomic.Bool
	reconciled atomic.Int64
	// settle is how long the loop waits after a message for the ones that
	// follow it.
	settle time.Duration
	cancel context.CancelFunc
	done   chan struct{}
	unsub  func()
}

// held is what this node last read of the database (Refresh).
type held struct {
	// choices are sorted by protocol; one whose provider is not enabled
	// has Standby.
	choices []convert.Choice
	// owners maps the platforms the plugins declare to their plugin.
	owners map[string]string
}

func (h *held) equal(o *held) bool {
	return slices.Equal(h.choices, o.choices) && maps.Equal(h.owners, o.owners)
}

// settleEvents is how long the loop waits after a plugin:events message
// before it reconciles: a rollout sends several in a row.
const settleEvents = 200 * time.Millisecond

func New(d Deps) *Service {
	s := &Service{d: d, wake: make(chan struct{}, 1), settle: settleEvents}
	s.held.Store(&held{})
	s.live.Store(&live{registry: convert.Default()})
	if s.d.Health == nil {
		s.d.Health = s
	}
	if d.Registry != nil {
		// The plugins of the node changed: bind with what it holds, and
		// have the loop read the database, which may know more by now (a
		// plugin just installed owns its protocols there).
		d.Registry.OnChange(func(g core.Generation) {
			s.rebind(g)
			s.poke(false)
		})
		s.OnChange(s.rebindCurrent)
	}
	return s
}

// UseAccounts sets who counts the accounts a change of converter touches
// (Deps.Usage), for a module built after this one; before Start.
func (s *Service) UseAccounts(u core.ProtocolUsage) { s.d.Usage = u }

// UseCallTimeout sets the time a plugin's converter is given for one call
// (Deps.CallTimeout), for a module built after this one; before Start.
func (s *Service) UseCallTimeout(f func(context.Context) time.Duration) { s.d.CallTimeout = f }

// callTimeout is Deps.CallTimeout as it is set when a converter is called:
// the converters are bound before the gateway is built.
func (s *Service) callTimeout(ctx context.Context) time.Duration {
	if s.d.CallTimeout == nil {
		return 0
	}
	return s.d.CallTimeout(ctx)
}

// Choices are the choices as this node last read them (Refresh), sorted by
// protocol: what convert.Select takes.
func (s *Service) Choices() []convert.Choice { return s.held.Load().choices }

// OnChange calls fn after what this node holds of the database changed.
func (s *Service) OnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

// Bind decides who provides each side of each protocol on this node: the
// core's converters and those its plugins gave, under the choices and the
// owners this node last read (Refresh). Nothing of it follows the order
// the node loaded its plugins in. rejected are the plugins of the node
// whose converters cannot be called (convert.Selection.Rejected).
func (s *Service) Bind(plugins []convert.Unit, rejected map[string]string) (*convert.Registry, []convert.SideStatus, error) {
	h := s.held.Load()
	return convert.Bind(convert.Selection{
		Units:    append(convert.Builtin(), plugins...),
		Owner:    ownerOf(h.owners),
		Choices:  h.choices,
		Rejected: rejected,
	})
}

// List reads the choices, sorted by protocol.
func (s *Service) List(ctx context.Context) ([]Choice, error) {
	var rows []model.ProtocolConverterChoice
	if err := choiceRows(store.G(ctx, s.d.DB.Gorm)).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Choice, len(rows))
	for i, r := range rows {
		out[i] = Choice{Choice: convert.Choice{Protocol: r.Protocol, Side: convert.Side(r.Side), Provider: r.ProviderPluginKey},
			Owner: r.Owner, ChosenBy: r.ChosenBy, ChosenAt: r.ChosenAt}
	}
	return out, nil
}

// choiceRows are the choices in List's order.
func choiceRows(db *gorm.DB) *gorm.DB {
	return db.Model(&model.ProtocolConverterChoice{}).Order("protocol, side")
}

// Refresh reads the choices, their providers' status and the owners again
// and tells the listeners when any changed.
func (s *Service) Refresh(ctx context.Context) error {
	changed, err := s.read(ctx)
	if err != nil || !changed {
		return err
	}
	s.mu.Lock()
	fns := slices.Clone(s.listeners)
	s.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
	return nil
}

// read reads the database into held and reports whether that changed it.
// One read at a time: the loop, the health task and whoever changed the
// choices all refresh, and what was read last is what stays.
func (s *Service) read(ctx context.Context) (changed bool, err error) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	rows, err := s.List(ctx)
	if err != nil {
		return false, err
	}
	plugins, err := readCluster(store.G(ctx, s.d.DB.Gorm))
	if err != nil {
		return false, err
	}
	if s.afterRead != nil {
		s.afterRead()
	}
	next := &held{choices: plugins.choices(rows), owners: plugins.owners()}
	if next.equal(s.held.Load()) {
		return false, nil
	}
	s.held.Store(next)
	return true, nil
}

// ChooseInput is one choice of an administrator.
type ChooseInput struct {
	Protocol string
	// Provider is the plugin whose inbound converter is to be in effect;
	// the protocol's owner takes the choice back.
	Provider string
	// Version is the provider's version the converter must be declared in;
	// "" is the version in use (the one being rolled out, else the active
	// one).
	Version string
	// ConfirmBuiltin confirms replacing the converter of a protocol of the
	// core.
	ConfirmBuiltin bool
	// Installing: the choice comes with installing or upgrading Provider
	// (ActionChoose) rather than from the protocols page (ActionSwitch).
	Installing bool
	Actor      int64
}

// Choose hands the inbound side of a protocol to in.Provider, or back to
// the protocol's owner when in.Provider is the owner. It returns the
// change, nil when nothing changed. Only the inbound side can be chosen
// (design #25 §D.3).
func (s *Service) Choose(ctx context.Context, in ChooseInput) (*Change, error) {
	var ch *Change
	err := s.d.DB.Tx(ctx, func(tx *gorm.DB) error {
		if err := store.XactLock(ctx, tx, lockKey); err != nil {
			return err
		}
		var err error
		ch, err = s.choose(ctx, tx, in)
		return err
	})
	if err != nil || ch == nil {
		return nil, err
	}
	s.changed(ctx)
	return ch, nil
}

// choose is Choose within tx, which holds lockKey; telling the nodes
// (changed) is the caller's.
func (s *Service) choose(ctx context.Context, tx *gorm.DB, in ChooseInput) (*Change, error) {
	if in.Protocol == "" || in.Provider == "" {
		return nil, core.ErrInvalidArgument.WithMessage("a protocol and a provider are required")
	}
	db := store.G(ctx, tx)
	plugins, err := readCluster(db)
	if err != nil {
		return nil, err
	}
	owner, _ := ownerOf(plugins.owners())(in.Protocol)
	ch := &Change{Protocol: in.Protocol, Side: convert.SideInbound, To: in.Provider, Action: ActionSwitch}
	if in.Installing {
		ch.Action = ActionChoose
	}
	var cur model.ProtocolConverterChoice
	if err := choiceRow(db, in.Protocol).Take(&cur).Error; err != nil && !store.IsNoRows(err) {
		return nil, err
	}
	if ch.From = cmp.Or(cur.ProviderPluginKey, owner); ch.From == ch.To {
		return nil, nil
	}
	if in.Provider == owner {
		if err := choiceRow(db, in.Protocol).Delete(&model.ProtocolConverterChoice{}).Error; err != nil {
			return nil, err
		}
		return ch, audit.Audit(ctx, tx, in.Actor, AuditChoose, AuditTarget, ch.target(), ch)
	}
	if err := s.checkProvider(db, in); err != nil {
		return nil, err
	}
	if owner == convert.ProviderCore && !in.ConfirmBuiltin {
		return nil, ErrBuiltinUnconfirmed
	}
	row := model.ProtocolConverterChoice{Protocol: in.Protocol, Side: string(convert.SideInbound),
		ProviderPluginKey: in.Provider, Owner: owner, ChosenBy: in.Actor}
	if err := upsertChoice(db, &row).Error; err != nil {
		return nil, err
	}
	return ch, audit.Audit(ctx, tx, in.Actor, AuditChoose, AuditTarget, ch.target(), ch)
}

// checkProvider fails unless in.Provider is a plugin that is not disabled
// and declares an inbound converter of the protocol in the version asked.
func (s *Service) checkProvider(db *gorm.DB, in ChooseInput) error {
	var p providerRow
	err := providerOf(db, in.Provider, in.Version).Take(&p).Error
	switch {
	case store.IsNoRows(err):
		return core.ErrNotFound.WithMessage("plugin not found")
	case err != nil:
		return err
	case p.Status == statusDisabled:
		return core.ErrConflict.WithMessage("the plugin is disabled")
	case !declares(p.Converters, in.Protocol, convert.SideInbound):
		return ErrNotDeclared
	}
	return nil
}

// choiceRow is the choice of a protocol's inbound side.
func choiceRow(db *gorm.DB, protocol string) *gorm.DB {
	return db.Model(&model.ProtocolConverterChoice{}).Where("protocol = ? AND side = ?", protocol, string(convert.SideInbound))
}

// upsertChoice writes row over the choice of its protocol and side.
func upsertChoice(db *gorm.DB, row *model.ProtocolConverterChoice) *gorm.DB {
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "protocol"}, {Name: "side"}},
		DoUpdates: clause.Set{
			{Column: clause.Column{Name: "provider_plugin_key"}, Value: row.ProviderPluginKey},
			{Column: clause.Column{Name: "owner"}, Value: row.Owner},
			{Column: clause.Column{Name: "chosen_by"}, Value: row.ChosenBy},
			{Column: clause.Column{Name: "chosen_at"}, Value: gorm.Expr("now()")},
		},
	}).Create(row)
}

// statusDisabled, statusEnabled and statusUpgrading are plugins.status values (package
// install owns them; importing it here would be a cycle once it calls
// Choose).
const (
	statusDisabled  = "disabled"
	statusEnabled   = "enabled"
	statusUpgrading = "upgrading"
)

// providerRow is a plugin as a provider: its status and the converters its
// version declares (the manifest's "converters", design #25 §D.2).
type providerRow struct {
	Status     string          `gorm:"column:status"`
	Converters json.RawMessage `gorm:"column:converters"`
}

// providerOf reads the providerRow of plugin key at version; "" is the
// version in use as the protocols page shows it (providerPlugins): the
// active one, else the one being rolled out.
func providerOf(db *gorm.DB, key, version string) *gorm.DB {
	return db.Table("plugins AS p").
		Select("p.status, v.manifest -> 'converters' AS converters").
		Joins("LEFT JOIN plugin_versions v ON v.plugin_key = p.key AND v.version = COALESCE(NULLIF(?, ''), p.active_version, p.desired_version)", version).
		Where("p.key = ?", key)
}

// declares reports whether converters, a manifest's "converters" as
// stored, has a converter of the protocol's side. The stored manifest is
// read as written rather than through package manifest: a choice outlives
// the versions of the contract.
func declares(converters json.RawMessage, protocol string, side convert.Side) bool {
	var list []declared
	if len(converters) == 0 || json.Unmarshal(converters, &list) != nil {
		return false
	}
	return slices.ContainsFunc(list, func(c declared) bool {
		return c.Protocol == protocol && (side == convert.SideInbound && c.Inbound || side == convert.SideOutbound && c.Outbound)
	})
}

// declared is one entry of a manifest's "converters".
type declared struct {
	Protocol string `json:"protocol"`
	Inbound  bool   `json:"inbound"`
	Outbound bool   `json:"outbound"`
	Grade    string `json:"grade"`
}

// changed tells this node and the others that the choices changed.
func (s *Service) changed(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	if err := s.Refresh(ctx); err != nil {
		slog.WarnContext(ctx, "converters: read the choices", "err", err)
	}
	if s.d.Bus == nil {
		return
	}
	b, _ := json.Marshal(map[string]string{"type": MessageType})
	if err := s.d.Bus.Publish(ctx, core.ChannelPluginEvents, b); err != nil {
		slog.WarnContext(ctx, "converters: publish the change of choices", "err", err)
	}
}
