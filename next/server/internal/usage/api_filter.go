package usage

import (
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// noProbes keeps to the users' usage: a plugin's request (an account probe,
// CONTRACTS §163) has no user (user_id 0). It reads user_id, which the hourly
// rollup keeps, so a filtered statistic still reads the rollup.
func noProbes(f *store.Conds) { f.And("u.user_id <> 0") }

// userRows applies noProbes to an operator's statistics unless ?source
// chooses the rows itself (CONTRACTS §66.7, §163). The account side keeps
// the probes: they are usage the account served.
func userRows(c *gin.Context, f *store.Conds) {
	if c.Query("source") == "" {
		noProbes(f)
	}
}

// parseFilter reads the common query parameters for view. self restricts to
// userID; trailAccounts and trailScoped allow the account filters
// (seesAccounts).
func parseFilter(c *gin.Context, self *int64, view trailView) (store.Conds, error) {
	accounts := view == trailAccounts || view == trailScoped
	var f store.Conds
	if self != nil {
		f.And("u.user_id = ?", *self)
	}
	ids := []struct{ q, col string }{{"api_key_id", "u.api_key_id"}, {"group_id", "u.group_id"}}
	if self == nil {
		ids = append(ids, struct{ q, col string }{"user_id", "u.user_id"})
	}
	if accounts {
		ids = append(ids, struct{ q, col string }{"account_id", "u.account_id"})
	} else if self == nil && (c.Query("account_id") != "" || c.Query("account_name") != "") {
		// Filtering by account would tell which requests an account served.
		return nil, core.ErrPermissionDenied.WithMessage("filtering by account requires account:read")
	}
	for _, x := range ids {
		if v := c.Query(x.q); v != "" {
			id, err := strconv.ParseInt(v, 10, 64)
			if err != nil || id <= 0 {
				return nil, core.ErrInvalidArgument.WithMessage("invalid " + x.q)
			}
			f.And(x.col+" = ?", id)
		}
	}
	for _, x := range []struct{ q, col string }{{"model", "u.model"}, {"platform", "u.platform"}, {"billing_status", "u.billing_status"},
		{"client_request_id", "u.client_request_id"}, {"protocol", "u.protocol"}, {"endpoint", "u.endpoint"}, {"error_type", "u.error_type"},
		{"source_plugin", "u.source_plugin"}} {
		if v := c.Query(x.q); v != "" {
			f.And(x.col+" = ?", v)
		}
	}
	// request_id takes either ID a user may hold: ours, or the client's own
	// X-Request-Id (CONTRACTS §14.4), so one search box finds the row.
	// client_request_id has no index, so the client half needs a time range
	// (from) to stay a range scan like the other unindexed filters; without
	// one only our indexed request_id is matched. The account side holds no
	// client's ID and matches ours alone.
	if v := c.Query("request_id"); v != "" {
		if c.Query("from") != "" && view != trailScoped {
			f.And("(u.request_id = ? OR u.client_request_id = ?)", v, v)
		} else {
			f.And("u.request_id = ?", v)
		}
	}
	if self == nil {
		// An account type is identified by (plugin key, type id): two plugins
		// may both declare "apikey".
		pk, at := c.Query("plugin_key"), c.Query("account_type")
		if at != "" && pk == "" {
			return nil, core.InvalidFields(core.FieldError{Field: "account_type", Code: "requires_plugin_key",
				Message: "account_type filters by (plugin_key, account_type); pass plugin_key too"})
		}
		if pk != "" {
			f.And("u.plugin_key = ?", pk)
		}
		if at != "" {
			f.And("u.account_type = ?", at)
		}
	}
	// source: "gateway" keeps the gateway's requests, "plugin" those a
	// plugin made outside it (source_plugin names one), "all" (as none) both;
	// an operator's statistics leave the plugin's out without one (userRows).
	switch c.Query("source") {
	case "", "all":
	case "gateway":
		f.And("u.source_plugin = ''")
	case "plugin":
		f.And("u.source_plugin <> ''")
	default:
		return nil, core.ErrInvalidArgument.WithMessage("source must be gateway, plugin or all")
	}
	if v := c.Query("retried"); v != "" {
		retried, err := strconv.ParseBool(v)
		if err != nil {
			return nil, core.ErrInvalidArgument.WithMessage("invalid retried")
		}
		cond := "u.attempts = 1"
		if retried {
			cond = "u.attempts > 1"
		}
		f.And(cond)
	}
	for _, name := range []string{"success", "stream"} {
		if v := c.Query(name); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, core.ErrInvalidArgument.WithMessage("invalid " + name)
			}
			f.And("u."+name+" = ?", b)
		}
	}
	if v := c.Query("status_code"); v != "" {
		status, err := strconv.Atoi(v)
		if err != nil || (status != 0 && (status < 100 || status > 599)) {
			return nil, core.ErrInvalidArgument.WithMessage("invalid status_code")
		}
		f.And("u.status_code = ?", status)
	}
	if v := c.Query("client_ip"); v != "" {
		ip, err := netip.ParseAddr(v)
		if err != nil || ip.Zone() != "" {
			return nil, core.ErrInvalidArgument.WithMessage("invalid client_ip")
		}
		f.And("u.client_ip = ?", ip.Unmap().String())
	}
	contains := []queryFilter{
		{"model_contains", "u.model ILIKE ? ESCAPE E'\\\\'"},
		{"api_key_name", "EXISTS (SELECT 1 FROM api_keys fk WHERE fk.id=u.api_key_id AND fk.name ILIKE ? ESCAPE E'\\\\')"},
		{"group_name", "EXISTS (SELECT 1 FROM groups fg WHERE fg.id=u.group_id AND fg.name ILIKE ? ESCAPE E'\\\\')"},
	}
	if self == nil {
		contains = append(contains, queryFilter{"user_email", "EXISTS (SELECT 1 FROM users fu WHERE fu.id=u.user_id AND fu.email ILIKE ? ESCAPE E'\\\\')"})
		if accounts {
			contains = append(contains, queryFilter{"account_name", "EXISTS (SELECT 1 FROM accounts fa WHERE fa.id=u.account_id AND fa.name ILIKE ? ESCAPE E'\\\\')"})
		}
		for _, name := range []string{"node_id", "upstream_model", "upstream_protocol"} {
			if v := c.Query(name); v != "" {
				f.And("u."+name+" = ?", v)
			}
		}
		if v := c.Query("conversion"); v != "" {
			cond, ok := conversionFilters[v]
			if !ok {
				return nil, core.InvalidFields(core.FieldError{Field: "conversion", Code: "invalid",
					Message: "conversion must be native, converted, good, fair, discouraged, local or lossy"})
			}
			f.And(cond)
		}
	}
	if err := addContainsFilters(c, &f, contains); err != nil {
		return nil, err
	}
	if err := addTimeRange(c, &f); err != nil {
		return nil, err
	}
	return f, nil
}

// conversionFilters are the conditions of the conversion= filter
// (CONTRACTS §88): by usage_logs.conversion's grade, or lossy for a request
// that lost anything.
var conversionFilters = map[string]string{
	"native":      "(u.conversion IS NULL OR u.conversion->>'grade' = 'native')",
	"converted":   "u.conversion->>'grade' IN ('good', 'fair', 'discouraged')",
	"good":        "u.conversion->>'grade' = 'good'",
	"fair":        "u.conversion->>'grade' = 'fair'",
	"discouraged": "u.conversion->>'grade' = 'discouraged'",
	"local":       "u.conversion->>'grade' = 'local'",
	"lossy":       "(u.conversion->'lost' IS NOT NULL OR u.conversion->'response_lost' IS NOT NULL)",
}

// queryFilter is a condition the query parameter q sets: its value
// takes the condition's ? placeholder.
type queryFilter struct{ q, cond string }

// addContainsFilters adds the ILIKE filters. Each value is trimmed, capped and
// escaped for the pattern, so a user cannot smuggle wildcards.
func addContainsFilters(c *gin.Context, f *store.Conds, contains []queryFilter) error {
	for _, x := range contains {
		v := strings.TrimSpace(c.Query(x.q))
		if v == "" {
			continue
		}
		if len(v) > 256 {
			return core.ErrInvalidArgument.WithMessage("invalid " + x.q)
		}
		f.And(x.cond, "%"+store.Like(v)+"%")
	}
	return nil
}

// addTimeRange adds the RFC 3339 created_at bounds, rejecting an empty or
// inverted range.
func addTimeRange(c *gin.Context, f *store.Conds) error {
	var from time.Time
	for _, x := range []queryFilter{{"from", "u.created_at >= ?"}, {"to", "u.created_at < ?"}} {
		v := c.Query(x.q)
		if v == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return core.ErrInvalidArgument.WithMessage("invalid " + x.q + " (RFC 3339)")
		}
		if x.q == "from" {
			from = t
		} else if !from.IsZero() && !t.After(from) {
			return core.ErrInvalidArgument.WithMessage("to must be after from")
		}
		f.And(x.cond, t)
	}
	return nil
}
