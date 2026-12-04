package converters

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/notify"
)

// The core tells the plugin administrators three things about converters
// (design #25 §H.5), each a notification with its kind:
//
//   - converter_inactive: an install left converters that are not in
//     effect (NoteInactive);
//   - converter_reverted: a side went back to its owner (Reconcile);
//   - converter_unhealthy: a plugin's converter keeps failing
//     (NoteUnhealthy), once a day for a converter; or a node does not
//     convert with the converter of an enabled plugin an administrator
//     chose, so the owner's stands in there (NoteAbsent), once a day for
//     a protocol, node and reason.
//
// They go to the users holding plugin:manage over every channel that takes
// e-mail addresses; with no such channel or no such user, or when they
// cannot be queued, they are kept for the console's record only. A
// notification that cannot be sent never fails what caused it.

// A converter is unhealthy when, within an hour, it failed at least
// UnhealthyFailures times and in at least UnhealthyRatio of its calls
// (design #25 §M.2: constants chosen without data, to be tuned).
const (
	UnhealthyFailures = 20
	UnhealthyRatio    = 0.05
	// unhealthyEvery is how often one converter is reported.
	unhealthyEvery = 24 * 60 * 60
)

// healthEvery is how often a node looks at the health of the plugin
// converters it calls.
const healthEvery = time.Minute

// Unhealthy reports whether a converter with failures out of calls in the
// last hour is unhealthy.
func Unhealthy(failures, calls int) bool {
	return failures >= UnhealthyFailures && float64(failures) >= UnhealthyRatio*float64(calls)
}

// NoteInactive tells the administrators that installing plugin left
// converters that are not in effect: sides are those of its candidates in
// convert.StateInactive.
func (s *Service) NoteInactive(ctx context.Context, plugin string, sides []convert.Candidate) {
	if len(sides) == 0 {
		return
	}
	var en, zh strings.Builder
	fmt.Fprintf(&en, "Plugin %s was installed with converters that are not in effect:\n", plugin)
	fmt.Fprintf(&zh, "插件 %s 安装后，以下转换器没有生效：\n", plugin)
	for _, c := range sides {
		fmt.Fprintf(&en, "- %s (%s): %s\n", c.Protocol, c.Side, c.Reason)
		fmt.Fprintf(&zh, "- %s（%s）：%s\n", c.Protocol, c.Side, c.Reason)
	}
	en.WriteString("Review them on the protocols page.\n")
	zh.WriteString("可以在“协议与转换”页查看和启用。\n")
	s.announce(ctx, core.Notification{
		Kind: core.NotificationKindConverterInactive, Severity: core.SeverityInfo,
		Subject: fmt.Sprintf("Converters of plugin %s are not in effect / 插件 %s 的转换器未生效", plugin, plugin),
		Body:    en.String() + "\n" + zh.String(),
	})
}

// noteReverted tells the administrators about the choices Reconcile took
// back, in one notification.
func (s *Service) noteReverted(ctx context.Context, changes []Change) {
	var en, zh strings.Builder
	en.WriteString("The inbound converter of these protocols went back to the protocol's owner:\n")
	zh.WriteString("以下协议的入站转换器已自动回退到协议的所有者：\n")
	for _, c := range changes {
		to := c.To
		if to == "" {
			to = "-"
		}
		fmt.Fprintf(&en, "- %s: %s -> %s (%s)\n", c.Protocol, c.From, to, c.Reason)
		fmt.Fprintf(&zh, "- %s：%s -> %s（%s）\n", c.Protocol, c.From, to, c.Reason)
	}
	s.announce(ctx, core.Notification{
		Kind: core.NotificationKindConverterReverted, Severity: core.SeverityWarning,
		Subject: "Protocol converters reverted to their owners / 协议转换器已自动回退",
		Body:    en.String() + "\n" + zh.String(),
	})
}

// NoteUnhealthy tells the administrators that the converter p of a plugin
// had failures out of calls in the last hour, when that is Unhealthy and
// it was not told within a day. It reports whether the converter is
// unhealthy.
func (s *Service) NoteUnhealthy(ctx context.Context, p convert.Provider, failures, calls int) bool {
	if p.Plugin == convert.ProviderCore || !Unhealthy(failures, calls) {
		return false
	}
	s.announce(ctx, core.Notification{
		Kind: core.NotificationKindConverterUnhealthy, Severity: core.SeverityWarning,
		Subject: fmt.Sprintf("Converter of %s by plugin %s keeps failing / 插件 %s 的 %s 转换器持续失败", p.Protocol, p.Plugin, p.Plugin, p.Protocol),
		Body: fmt.Sprintf("The %s converter of %s provided by plugin %s (%s) failed %d of %d calls in the last hour.\n\n"+
			"插件 %s（%s）提供的 %s %s 转换器近 1 小时 %d 次调用中失败 %d 次。\n",
			p.Side, p.Protocol, p.Plugin, p.Version, failures, calls,
			p.Plugin, p.Version, p.Protocol, p.Side, calls, failures),
		DedupeKey:     strings.Join([]string{core.NotificationKindConverterUnhealthy, p.Plugin, p.Protocol, string(p.Side)}, ":"),
		DedupeSeconds: unhealthyEvery,
	})
	return true
}

// absentWhy says, in English and Chinese, why a node does not convert
// with the converter chosen: by the convert.Fallback* of the side.
var absentWhy = map[string][2]string{
	convert.FallbackNotLoaded: {"the plugin is not loaded there, or its process died",
		"插件没有加载，或进程已退出"},
	convert.FallbackDuplicate: {"the plugin gives the inbound converter of this protocol twice, so neither counts",
		"插件重复提供了这个协议的入站转换器，两份都不算"},
	convert.FallbackRejected: {"the plugin speaks an IR version the core cannot call (" + ReasonIRVersion + ")",
		"插件的 IR 版本与核心不兼容（" + ReasonIRVersion + "）"},
}

// NoteAbsent tells the administrators that this node does not convert
// with the inbound converter of protocol they chose of plugin, which is
// enabled, and that the owner's stands in there meanwhile. why is the
// convert.Fallback* of the side.
func (s *Service) NoteAbsent(ctx context.Context, protocol, plugin, why string) {
	node := cmp.Or(s.d.Node, "-")
	text, ok := absentWhy[why]
	if !ok {
		text = absentWhy[convert.FallbackNotLoaded]
	}
	s.announce(ctx, core.Notification{
		Kind: core.NotificationKindConverterUnhealthy, Severity: core.SeverityWarning,
		Subject: fmt.Sprintf("Converter of %s by plugin %s is not in effect on node %s / 节点 %s 上插件 %s 的 %s 转换器没有生效", protocol, plugin, node, node, plugin, protocol),
		Body: fmt.Sprintf("Plugin %s was chosen to parse %s and is enabled, but node %s does not convert with it: %s (%s). "+
			"The protocol owner's converter is used on that node meanwhile.\n\n"+
			"插件 %s 被选为 %s 的入站转换器并且已启用，但节点 %s 上没有用它转换：%s（%s）。这个节点暂时改用协议所有者的转换器。\n",
			plugin, protocol, node, text[0], why, plugin, protocol, node, text[1], why),
		// The reason is in the key: an absence for another reason is another
		// notification, within the day of the first as well.
		DedupeKey:     strings.Join([]string{core.NotificationKindConverterUnhealthy, "absent", node, protocol, why}, ":"),
		DedupeSeconds: unhealthyEvery,
	})
}

// announce sends n to the plugin administrators, or keeps it for the
// record when nobody can be sent it or it cannot be queued. Best effort.
func (s *Service) announce(ctx context.Context, n core.Notification) {
	ctx = context.WithoutCancel(ctx)
	sent, err := s.send(ctx, n)
	reason := ""
	if err != nil {
		slog.WarnContext(ctx, "converters: notification not sent", "kind", n.Kind, "err", err)
		reason = "the notification could not be queued: " + err.Error()
	}
	if (sent && err == nil) || s.d.Recorder == nil {
		return
	}
	if _, err := s.d.Recorder.RecordNotification(ctx, core.NotificationSourceCore, n, reason); err != nil {
		slog.WarnContext(ctx, "converters: notification not recorded", "kind", n.Kind, "err", err)
	}
}

// send queues n for the holders of PermManage on every channel taking
// e-mail addresses, and reports whether there was anyone to send it to.
func (s *Service) send(ctx context.Context, n core.Notification) (bool, error) {
	if s.d.Notifier == nil || s.d.Holders == nil {
		return false, nil
	}
	var channels []string
	for _, b := range s.d.Notifier.NotificationChannels() {
		if b.Channel.RecipientFormat() == manifest.RecipientEmail {
			channels = append(channels, b.Channel.ID)
		}
	}
	if len(channels) == 0 {
		return false, nil
	}
	admins, err := s.d.Holders.HolderEmails(ctx, PermManage)
	if err != nil || len(admins) == 0 {
		return false, err
	}
	key := n.DedupeKey
	for _, n.Channel = range channels {
		for i, part := range slices.Collect(slices.Chunk(admins, notify.MaxRecipients)) {
			n.Recipients = part
			if key != "" {
				n.DedupeKey = fmt.Sprintf("%s:%s:%d", key, n.Channel, i)
			}
			if _, err := s.d.Notifier.Notify(ctx, core.NotificationSourceCore, n); err != nil {
				return true, err
			}
		}
	}
	return true, nil
}
