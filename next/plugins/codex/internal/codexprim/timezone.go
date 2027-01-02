package codexprim

import (
	"strings"
	"time"
	_ "time/tzdata" // the host may have no zone database
)

// Values of the codex-hub time zone settings besides an IANA name.
const (
	TimezoneServer = "server" // global setting: the zone of the hub's server
	TimezoneProxy  = "proxy"  // account: the zone of its proxy's exit address
	TimezoneGlobal = "global" // account: the global setting
)

// validTimezoneName accepts the names codex-hub does: one with a slash, or UTC.
func validTimezoneName(name string) bool {
	if name == "UTC" {
		return true
	}
	if !strings.Contains(name, "/") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

// ValidHubTimezone reports whether v may be the global time zone setting of codex-hub.
func ValidHubTimezone(v string) bool { return v == TimezoneServer || validTimezoneName(v) }

// ValidAccountTimezone reports whether v may be the time zone setting of an account.
func ValidAccountTimezone(v string) bool {
	return v == TimezoneProxy || v == TimezoneGlobal || validTimezoneName(v)
}
