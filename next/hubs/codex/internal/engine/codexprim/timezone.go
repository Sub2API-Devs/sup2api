package codexprim

import (
	"os"
	"strings"
	"time"
	_ "time/tzdata" // the host may have no zone database
)

// Values of the time zone settings besides an IANA name.
const (
	TimezoneServer = "server" // hub setting: the zone of this server
	TimezoneProxy  = "proxy"  // account: the zone of its proxy's exit address
	TimezoneGlobal = "global" // account: the hub setting
)

// utc is sent as Etc/UTC, the name the official client falls back to.
var utc = time.FixedZone("Etc/UTC", 0)

// LoadTimezone returns the zone of an IANA name, which has a slash or is UTC. String of the result is the name to send.
func LoadTimezone(name string) (*time.Location, bool) {
	if name == "UTC" || name == "Etc/UTC" {
		return utc, true
	}
	if !strings.Contains(name, "/") {
		return nil, false
	}
	loc, err := time.LoadLocation(name)
	return loc, err == nil
}

// ValidHubTimezone reports whether v may be stored as the hub setting.
func ValidHubTimezone(v string) bool {
	_, ok := LoadTimezone(v)
	return ok || v == TimezoneServer
}

// ValidAccountTimezone reports whether v may be stored as the setting of an account.
func ValidAccountTimezone(v string) bool {
	_, ok := LoadTimezone(v)
	return ok || v == TimezoneProxy || v == TimezoneGlobal
}

// AccountTimezone is what the zone of an account depends on. ProxyZone is the zone found for its proxy, "" when unknown.
type AccountTimezone struct {
	Setting   string
	HasProxy  bool
	ProxyZone string
}

// Resolve returns the zone of a. hubSetting is the setting of the hub and server the zone of this server. An account
// that follows its proxy is in UTC while that zone is unknown, never in the zone of the hub.
func (a AccountTimezone) Resolve(hubSetting string, server *time.Location) *time.Location {
	name := a.Setting
	switch {
	case name == TimezoneGlobal && hubSetting == TimezoneServer:
		return server
	case name == TimezoneGlobal:
		name = hubSetting
	case name == TimezoneProxy && a.HasProxy:
		name = a.ProxyZone
	}
	if loc, ok := LoadTimezone(name); ok {
		return loc
	}
	return utc
}

// ServerTimezone returns the zone of this server: TZ, else the zone /etc/localtime links to, else UTC.
func ServerTimezone() *time.Location { return serverTimezone(os.Getenv("TZ"), "/etc/localtime") }

func serverTimezone(tz, localtime string) *time.Location {
	if loc, ok := LoadTimezone(tz); ok {
		return loc
	}
	target, _ := os.Readlink(localtime)
	_, name, _ := strings.Cut(target, "zoneinfo/")
	if loc, ok := LoadTimezone(name); ok {
		return loc
	}
	return utc
}
