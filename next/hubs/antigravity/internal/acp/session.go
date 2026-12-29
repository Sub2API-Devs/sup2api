package acp

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// effortLevels are the thinking levels agy knows, from lowest to highest.
var effortLevels = []string{"low", "medium", "high", "xhigh"}

type acpSession struct {
	id    string
	model string // what the session really runs
}

type configOption struct {
	ID           string `json:"id"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
	} `json:"options"`
}

func (o configOption) values() []string {
	out := make([]string, 0, len(o.Options))
	for _, v := range o.Options {
		if v.Value != "" {
			out = append(out, v.Value)
		}
	}
	return out
}

// BinaryAvailable reports whether agyBin points to an existing executable file.
func BinaryAvailable(agyBin string) bool {
	p := strings.TrimSpace(agyBin)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	return st.Mode()&0o111 != 0
}

// RunUsageCommand executes `agy -p /usage --output-format json` inside the account's isolated HOME.
func RunUsageCommand(ctx context.Context, agyBin, stateDir string, accountID int64, proxyURL, timezone string, tok TokenSync) ([]byte, *AccountHome, error) {
	return RunUsageCommandWithPolicy(ctx, agyBin, stateDir, accountID, proxyURL, false, timezone, tok)
}

// RunUsageCommandWithPolicy is RunUsageCommand for a Hub that may require an account proxy.
func RunUsageCommandWithPolicy(ctx context.Context, agyBin, stateDir string, accountID int64, proxyURL string, requireProxy bool, timezone string, tok TokenSync) ([]byte, *AccountHome, error) {
	if err := checkRequiredProxy(requireProxy, proxyURL); err != nil {
		return nil, nil, err
	}
	home, err := PrepareAccountHome(stateDir, accountID, tok)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, agyBin, "-p", "/usage", "--output-format", "json", "--agent", home.Profile.AgentName)
	cmd.Dir = home.WorkspaceDir
	cmd.Env = BuildAccountEnv(home.HomeDir, proxyURL, timezone, "", home.Profile)
	configureSubprocess(cmd)
	out, err := cmd.CombinedOutput()
	rotRT, discEmail := readOAuthTokenState(home.HomeDir, home.BaselineRefresh)
	home.RotatedRefresh = rotRT
	if discEmail != "" {
		home.DiscoveredEmail = discEmail
	}
	if err != nil && !looksLikeJSONObject(out) {
		// gw/acp.log belongs to the `agy acp` worker, whose turns may be failing for their own reasons right now.
		msg := cmp.Or(strings.TrimSpace(string(out)), err.Error())
		return nil, home, classifyText(msg, logScope{})
	}
	return out, home, nil
}

func looksLikeJSONObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && json.Valid(trimmed)
}

func newRandomResponseID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// openSession starts a session that is guaranteed to run rawModel. The caller closes it.
func (p *Pool) openSession(ctx context.Context, w *worker, rawModel, explicitEffort string) (acpSession, error) {
	setupCtx, cancel := context.WithTimeout(ctx, p.streamIdle)
	defer cancel()
	sess, err := openConfiguredSession(setupCtx, w, rawModel, explicitEffort)
	if err != nil && setupCtx.Err() != nil && ctx.Err() == nil {
		return acpSession{}, &ACPError{Status: 504, Message: "ACP worker did not open a session in time"}
	}
	return sess, err
}

func openConfiguredSession(ctx context.Context, w *worker, rawModel, explicitEffort string) (acpSession, error) {
	raw, err := w.call(ctx, "", "session/new", map[string]any{"cwd": w.home.WorkspaceDir, "mcpServers": []any{}})
	if err != nil {
		return acpSession{}, err
	}
	var reply struct {
		SessionID     string         `json:"sessionId"`
		ConfigOptions []configOption `json:"configOptions"`
	}
	if json.Unmarshal(raw, &reply) != nil || strings.TrimSpace(reply.SessionID) == "" {
		return acpSession{}, &ACPError{Status: 502, Message: "ACP session/new returned empty sessionId"}
	}
	model, err := configureSession(ctx, w, reply.SessionID, rawModel, explicitEffort, reply.ConfigOptions)
	if err != nil {
		w.closeSession(reply.SessionID)
		return acpSession{}, err
	}
	return acpSession{id: reply.SessionID, model: model}, nil
}

// configureSession selects the requested model. A model the account does not offer, or that cannot be selected, is an
// error: the session would otherwise answer with its default model under the requested model's name.
func configureSession(ctx context.Context, w *worker, sid, rawModel, explicitEffort string, opts []configOption) (string, error) {
	base, effort := splitModelAndEffort(rawModel, explicitEffort)
	modelOpt, levelOpt := findOption(opts, "model"), findOption(opts, "thought_level")
	chosen := base
	if offered := modelOpt.values(); len(offered) > 0 {
		var ok bool
		if chosen, effort, ok = matchOfferedModel(base, effort, offered); !ok {
			return "", &ACPError{Status: 404, Message: "Model not available for this account: " + rawModel}
		}
		if chosen != modelOpt.CurrentValue {
			if err := w.setOption(ctx, sid, "model", chosen); err != nil {
				return "", err
			}
		}
	}
	if levels := levelOpt.values(); effort != "" && len(levels) > 0 {
		effort = nearestEffort(effort, levels)
	}
	if effort != "" {
		// Models without selectable levels reject this; the answer is then still the requested model's.
		if err := w.setOption(ctx, sid, "thought_level", effort); err != nil && ctx.Err() != nil {
			return "", err
		}
	}
	return chosen, nil
}

func (w *worker) setOption(ctx context.Context, sid, id, value string) error {
	_, err := w.call(ctx, sid, "session/set_config_option", map[string]any{"sessionId": sid, "configId": id, "value": value})
	return err
}

func findOption(opts []configOption, id string) configOption {
	for _, o := range opts {
		if o.ID == id {
			return o
		}
	}
	return configOption{}
}

func splitModelAndEffort(rawModel, explicitEffort string) (string, string) {
	s := strings.TrimSpace(strings.TrimPrefix(rawModel, "models/"))
	effort := explicitEffort
	for _, lv := range slices.Backward(effortLevels) { // "xhigh" before "high"
		if strings.HasSuffix(strings.ToLower(s), "-"+lv) {
			s = s[:len(s)-len(lv)-1]
			effort = lv
			break
		}
	}
	return cmp.Or(s, "gemini-2.5-flash"), effort
}

// matchOfferedModel finds base among the models the account offers. Some are offered only per level, as
// "<base>-high"; remaining is the effort the chosen name does not already include.
func matchOfferedModel(base, effort string, offered []string) (chosen, remaining string, ok bool) {
	bySlug := make(map[string]string, len(offered))
	for _, m := range offered {
		bySlug[modelSlug(m)] = m
	}
	slug := modelSlug(base)
	if effort != "" {
		if hit := bySlug[slug+"-"+effort]; hit != "" {
			return hit, "", true
		}
	}
	if hit := bySlug[slug]; hit != "" {
		return hit, effort, true
	}
	var tiers []string
	for _, lv := range effortLevels {
		if bySlug[slug+"-"+lv] != "" {
			tiers = append(tiers, lv)
		}
	}
	if len(tiers) == 0 {
		return "", "", false
	}
	return bySlug[slug+"-"+nearestEffort(cmp.Or(effort, "high"), tiers)], "", true
}

// modelSlug makes "gemini-3.8-flash" and "gemini-3-8-flash" compare equal.
func modelSlug(model string) string {
	return strings.NewReplacer(".", "-", "_", "-").Replace(strings.ToLower(strings.TrimSpace(model)))
}

// nearestEffort returns the highest offered level that does not exceed effort, else the lowest one offered.
func nearestEffort(effort string, offered []string) string {
	if slices.Contains(offered, effort) {
		return effort
	}
	want := slices.Index(effortLevels, effort)
	best := ""
	for i, lv := range effortLevels {
		if slices.Contains(offered, lv) && (best == "" || i <= want) {
			best = lv
		}
	}
	return cmp.Or(best, effort)
}
