package core

import (
	"context"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// Notifications (CONTRACTS §74.4): a provider plugin declares channels
// ("notify.channel.v1", e.g. the mailer's "email"); the core queues what
// plugins (HostService.Notify) and the core itself send, and delivers it
// through the channel's provider. Senders only know channel ids.

// NotificationChannelPlugin delivers the notifications of the channels a
// plugin declares.
type NotificationChannelPlugin interface {
	DeliverNotification(context.Context, *pluginv1.DeliverNotificationRequest) (*pluginv1.DeliverNotificationResponse, error)
}

// NotificationChannelBinding is one channel of an enabled plugin. Channel ids
// are unique across a generation: the first claimant wins.
type NotificationChannelBinding struct {
	Plugin  PluginInfo
	Channel manifest.NotificationChannel
	Client  NotificationChannelPlugin
}

// NotificationGeneration is implemented by generations that know channels.
type NotificationGeneration interface {
	NotificationChannels() []NotificationChannelBinding
}

// NotificationSourceCore is the source of notifications the core sends.
const NotificationSourceCore = "core"

// Notification severities.
const (
	SeverityInfo     = protocol.SeverityInfo
	SeverityWarning  = protocol.SeverityWarning
	SeverityCritical = protocol.SeverityCritical
)

// Notification is one message to send.
type Notification struct {
	Channel    string
	Recipients []string
	Subject    string
	Body       string // plain text
	Severity   string // SeverityInfo when empty
	// DedupeKey drops a second notification with the same key from the same
	// source within DedupeSeconds (0 = the default window).
	DedupeKey     string
	DedupeSeconds int
	// Kind names what a notification of the core is about (a
	// NotificationKind* constant), for the console's record; empty for any
	// other notification.
	Kind string
}

// Kinds of the core's notifications about protocol converters (design #25
// §H.5).
const (
	// NotificationKindConverterInactive: an install left a converter that
	// is not in effect.
	NotificationKindConverterInactive = "converter_inactive"
	// NotificationKindConverterReverted: a protocol's inbound side went
	// back to its owner's converter.
	NotificationKindConverterReverted = "converter_reverted"
	// NotificationKindConverterUnhealthy: a plugin's converter keeps
	// failing.
	NotificationKindConverterUnhealthy = "converter_unhealthy"
	// NotificationKindBillingGaveUp: the billing of a usage row failed for
	// its own sake as often as allowed and is left to an administrator
	// (CONTRACTS §63.7, POST /usage/:id/rebill).
	NotificationKindBillingGaveUp = "billing_gave_up"
)

// NotifyResult is the queued notification, or the earlier one a duplicate
// was folded into.
type NotifyResult struct {
	ID           int64
	Deduplicated bool
}

// Notifier (owner: notify) queues notifications and lists the channels.
type Notifier interface {
	// Notify validates and queues n for source (a plugin key or
	// NotificationSourceCore). Unknown channels, bad recipients and an
	// exceeded rate limit are errors.
	Notify(ctx context.Context, source string, n Notification) (NotifyResult, error)
	NotificationChannels() []NotificationChannelBinding
}

// NotificationRecorder (owner: notify) keeps the notifications nobody can
// be sent, or that could not be queued.
type NotificationRecorder interface {
	// RecordNotification keeps a notification of source that was not
	// queued, for the console's record only: nothing is delivered. reason
	// is why, "" when no channel can take it. n's channel and recipients
	// are not read. A dedupe key folds it into a record of the same key
	// within the window.
	RecordNotification(ctx context.Context, source string, n Notification, reason string) (NotifyResult, error)
}
