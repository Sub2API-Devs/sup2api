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
	home, err := PrepareAccountHome(stateDir, accountID, tok)
	if err != nil {
		return nil, nil, err
	}
	startOffset := CurrentLogSize(home.HomeDir)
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
		msg := cmp.Or(strings.TrimSpace(string(out)), err.Error())
		return nil, home, asACPError(err, home.HomeDir, startOffset, msg)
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

func openConfiguredSession(ctx context.Context, w *worker, rawModel, explicitEffort string) (string, string, *ACPError) {
	startOffset := CurrentLogSize(w.home.HomeDir)
	raw, err := w.call(ctx, "session/new", map[string]any{"cwd": w.home.WorkspaceDir, "mcpServers": []any{}})
	if err != nil {
		return "", "", asACPError(err, w.home.HomeDir, startOffset, "")
	}
	var sess struct {
		SessionID     string `json:"sessionId"`
		ConfigOptions []struct {
			ID           string `json:"id"`
			CurrentValue string `json:"currentValue"`
			Options      []struct {
				Value string `json:"value"`
			} `json:"options"`
		} `json:"configOptions"`
	}
	if json.Unmarshal(raw, &sess) != nil || strings.TrimSpace(sess.SessionID) == "" {
		return "", "", &ACPError{Status: 502, Message: "ACP session/new returned empty sessionId"}
	}
	baseModel, effort := splitModelAndEffort(rawModel, explicitEffort)
	chosenModel := applySessionModelOption(ctx, w, sess.SessionID, baseModel, effort, sess.ConfigOptions)
	if effort != "" {
		_, _ = w.call(ctx, "session/set_config_option", map[string]any{"sessionId": sess.SessionID, "configId": "thought_level", "value": effort})
	}
	return sess.SessionID, cmp.Or(chosenModel, rawModel), nil
}

func applySessionModelOption(
	ctx context.Context,
	w *worker,
	sid, baseModel, effort string,
	opts []struct {
		ID           string `json:"id"`
		CurrentValue string `json:"currentValue"`
		Options      []struct {
			Value string `json:"value"`
		} `json:"options"`
	},
) string {
	for _, opt := range opts {
		if opt.ID != "model" || len(opt.Options) == 0 {
			continue
		}
		offered := make([]string, 0, len(opt.Options))
		for _, o := range opt.Options {
			offered = append(offered, o.Value)
		}
		chosen := pickOfferedModel(baseModel, effort, offered)
		if chosen != "" && chosen != opt.CurrentValue {
			_, _ = w.call(ctx, "session/set_config_option", map[string]any{"sessionId": sid, "configId": "model", "value": chosen})
		}
		return chosen
	}
	return baseModel
}

func splitModelAndEffort(rawModel, explicitEffort string) (string, string) {
	s := strings.TrimSpace(strings.TrimPrefix(rawModel, "models/"))
	effort := explicitEffort
	for _, lv := range []string{"xhigh", "high", "medium", "low"} {
		if strings.HasSuffix(strings.ToLower(s), "-"+lv) {
			s = s[:len(s)-len(lv)-1]
			effort = lv
			break
		}
	}
	return cmp.Or(s, "gemini-2.5-flash"), effort
}

func pickOfferedModel(base, effort string, offered []string) string {
	if effort != "" && slices.Contains(offered, base+"-"+effort) {
		return base + "-" + effort
	}
	return base
}

func asACPError(err error, homeDir string, sinceOffset int64, overrideMsg string) *ACPError {
	if ae, ok := err.(*ACPError); ok {
		return ae
	}
	if logErr := InspectLogDelta(homeDir, sinceOffset); logErr != nil {
		return logErr
	}
	return ClassifyACPTextError(cmp.Or(overrideMsg, err.Error()), homeDir, sinceOffset)
}
