package engine

import (
	"crypto/sha256"
	"encoding/binary"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var ianaTZPattern = regexp.MustCompile(`^[A-Za-z0-9_+-]+(?:/[A-Za-z0-9_+-]+){0,2}$`)

var countryTimezones = map[string][]string{
	"US": {"America/New_York", "America/Chicago", "America/Denver", "America/Los_Angeles"},
	"CA": {"America/Toronto", "America/Vancouver", "America/Edmonton", "America/Montreal"},
	"GB": {"Europe/London"},
	"UK": {"Europe/London"},
	"IE": {"Europe/Dublin"},
	"DE": {"Europe/Berlin"},
	"FR": {"Europe/Paris"},
	"NL": {"Europe/Amsterdam"},
	"CH": {"Europe/Zurich"},
	"SE": {"Europe/Stockholm"},
	"NO": {"Europe/Oslo"},
	"FI": {"Europe/Helsinki"},
	"DK": {"Europe/Copenhagen"},
	"BE": {"Europe/Brussels"},
	"AT": {"Europe/Vienna"},
	"PL": {"Europe/Warsaw"},
	"IT": {"Europe/Rome"},
	"ES": {"Europe/Madrid"},
	"PT": {"Europe/Lisbon"},
	"JP": {"Asia/Tokyo"},
	"KR": {"Asia/Seoul"},
	"SG": {"Asia/Singapore"},
	"HK": {"Asia/Hong_Kong"},
	"TW": {"Asia/Taipei"},
	"MO": {"Asia/Macau"},
	"AU": {"Australia/Sydney", "Australia/Melbourne", "Australia/Brisbane", "Australia/Perth"},
	"NZ": {"Pacific/Auckland"},
	"IN": {"Asia/Kolkata"},
	"MY": {"Asia/Kuala_Lumpur"},
	"TH": {"Asia/Bangkok"},
	"VN": {"Asia/Ho_Chi_Minh"},
	"PH": {"Asia/Manila"},
	"ID": {"Asia/Jakarta"},
	"BR": {"America/Sao_Paulo"},
	"MX": {"America/Mexico_City"},
	"AR": {"America/Argentina/Buenos_Aires"},
	"CL": {"America/Santiago"},
	"AE": {"Asia/Dubai"},
	"IL": {"Asia/Jerusalem"},
	"TR": {"Europe/Istanbul"},
	"ZA": {"Africa/Johannesburg"},
	"CN": {"Asia/Shanghai"},
}

// IsValidIANATimezone checks whether tz is a valid IANA timezone identifier recognized by Go's tz database.
func IsValidIANATimezone(tz string) bool {
	s := strings.TrimSpace(tz)
	if s == "" || len(s) > 64 || strings.EqualFold(s, "Local") || !ianaTZPattern.MatchString(s) {
		return false
	}
	_, err := time.LoadLocation(s)
	return err == nil
}

// ResolveIANATimezone picks rawTZ when valid, or deterministically maps countryCode + accountID to a country timezone.
func ResolveIANATimezone(rawTZ, countryCode string, accountID int64) string {
	if IsValidIANATimezone(rawTZ) {
		return strings.TrimSpace(rawTZ)
	}
	cc := strings.ToUpper(strings.TrimSpace(countryCode))
	list := countryTimezones[cc]
	if len(list) == 0 {
		return ""
	}
	if len(list) == 1 {
		return list[0]
	}
	seed := cc
	if accountID > 0 {
		seed = strconv.FormatInt(accountID, 10)
	}
	sum := sha256.Sum256([]byte("egress-tz:" + seed))
	idx := int(binary.BigEndian.Uint32(sum[0:4]) % uint32(len(list)))
	return list[idx]
}
