package codex

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

// The client headers (User-Agent, originator) every request of an account
// sends to OpenAI: the upstream (HTTP and WebSocket), the account test, the
// token refresh, the usage resets and the authorizations. Each is the
// account's own value (credentials user_agent / originator), else the
// plugin settings' value, else the built-in official Codex CLI identity
// (UserAgent, Originator). Untrusted client request headers are never echoed.

// agentFields are the credential fields of the account's own values.
var agentFields = []string{"user_agent", "originator"}

// agent is the User-Agent and originator one account sends.
type agent struct {
	UserAgent  string
	Originator string
}

// agent resolves the client headers of the account with credentials c.
func (p *Plugin) agent(c credentials) agent {
	s := p.settings.Load()
	return agent{
		UserAgent:  cmp.Or(c.UserAgent, s.UserAgent, UserAgent),
		Originator: cmp.Or(c.Originator, s.Originator, Originator),
	}
}

// Settings are the plugin settings: the client headers of the accounts that
// set none, "" for the built-in official Codex CLI values.
type Settings struct {
	UserAgent  string `json:"user_agent"`
	Originator string `json:"originator"`
}

// Configure implements pluginsdk.Configurer.
func (p *Plugin) Configure(_ context.Context, cfg pluginsdk.Config) error {
	s, err := parseSettings(cfg)
	if err != nil {
		return err
	}
	p.settings.Store(s)
	return nil
}

// ValidateSettings implements pluginsdk.SettingsValidator.
func (p *Plugin) ValidateSettings(_ context.Context, cfg pluginsdk.Config) (json.RawMessage, error) {
	_, err := parseSettings(cfg)
	return nil, err
}

var settingsRules = fieldcheck.Fields{
	"user_agent": fieldcheck.String(),
	"originator": fieldcheck.String(),
}

func parseSettings(cfg pluginsdk.Config) (*Settings, error) {
	var m credMap
	if err := fieldcheck.DecodeSettings(cfg, settingsRules, &m); err != nil {
		return nil, err
	}
	m.trimStrings()
	if k, code, msg := m.agentError(); k != "" {
		return nil, pluginsdk.FieldErrors{}.Add(k, code, msg).Err()
	}
	ua, _ := m.str("user_agent")
	originator, _ := m.str("originator")
	return &Settings{UserAgent: ua, Originator: originator}, nil
}
