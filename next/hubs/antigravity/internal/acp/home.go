package acp

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var disabledNativeTools = []string{
	"manage_task",
	"schedule",
	"update_focus",
	"update_steps",
	"send_message",
	"invoke_subagent",
	"define_subagent",
	"manage_subagents",
	"run_workflow",
	"swarm",
	"ask_question",
	"search_web",
	"search_marketplace",
	"list_plugin_accounts",
	"list_resources",
	"read_resource",
}

var agentProfileNames = []string{
	"dev-helper", "code-assist", "workspace-guide", "repo-helper",
	"local-assist", "doc-helper", "review-guide", "build-helper",
	"task-assist", "clean-assist", "patch-helper", "debug-assist",
}

var clientInfoProfiles = []ClientInfo{
	{Name: "acp-editor", Version: "1.2.0"},
	{Name: "zed-acp", Version: "0.184.2"},
	{Name: "neovim-acp", Version: "0.11.1"},
	{Name: "vscode-acp", Version: "1.99.3"},
	{Name: "ghostty-acp", Version: "1.2.4"},
	{Name: "terminal-acp", Version: "1.5.0"},
}

var devUsernames = []string{"alex", "mchen", "jwu", "dlin", "kpark", "slee", "ethan", "claire", "lucas", "nina"}

// ClientInfo identifies the ACP editor client presented during JSON-RPC initialize.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// StealthProfile holds deterministic per-account workspace and terminal identity attributes.
type StealthProfile struct {
	AgentName  string
	ClientInfo ClientInfo
	DevUser    string
	Hostname   string
	Shell      string
	Term       string
	Editor     string
}

// AccountHome describes the prepared isolated filesystem layout of one account.
type AccountHome struct {
	HomeDir         string
	GeminiDir       string
	WorkspaceDir    string
	LogFile         string
	Profile         StealthProfile
	BaselineRefresh string
	RotatedRefresh  string
	DiscoveredEmail string
}

// TokenSync carries the OAuth credentials synced into .gemini/antigravity-cli/antigravity-oauth-token.
type TokenSync struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	ForceWrite   bool
}

type acpOAuthFile struct {
	Token struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		Expiry       string `json:"expiry"`
	} `json:"token"`
	AuthMethod   string `json:"auth_method"`
	IDTokenEmail string `json:"id_token_email,omitempty"`
}

// ProfileForAccount derives a deterministic stealth profile from accountID.
func ProfileForAccount(accountID int64) StealthProfile {
	sum := sha256.Sum256([]byte("agy-acp-stealth:" + strconv.FormatInt(accountID, 10)))
	n0 := int(binary.BigEndian.Uint16(sum[0:2]))
	n1 := int(binary.BigEndian.Uint16(sum[2:4]))
	n2 := int(binary.BigEndian.Uint16(sum[4:6]))
	shells := []string{"/bin/bash", "/bin/zsh"}
	terms := []string{"xterm-256color", "tmux-256color", "xterm-kitty"}
	editors := []string{"vim", "nvim", "code"}
	return StealthProfile{
		AgentName:  agentProfileNames[n0%len(agentProfileNames)],
		ClientInfo: clientInfoProfiles[n1%len(clientInfoProfiles)],
		DevUser:    fmt.Sprintf("%s%d", devUsernames[n0%len(devUsernames)], 10+(n1%89)),
		Hostname:   "devbox-" + hex.EncodeToString(sum[6:9]),
		Shell:      shells[n2%len(shells)],
		Term:       terms[n1%len(terms)],
		Editor:     editors[n0%len(editors)],
	}
}

// AccountDir returns the 0700 isolated directory path for accountID under stateDir.
func AccountDir(stateDir string, accountID int64) string {
	base := strings.TrimSpace(stateDir)
	if base == "" {
		base = filepath.Join(os.TempDir(), "antigravity-hub-state")
	}
	return filepath.Join(base, "accounts", strconv.FormatInt(accountID, 10))
}

// PrepareAccountHome creates the isolated 0700 account directory, zero-tool agent config, and synced token file.
func PrepareAccountHome(stateDir string, accountID int64, tok TokenSync) (*AccountHome, error) {
	homeDir := AccountDir(stateDir, accountID)
	prof := ProfileForAccount(accountID)
	gemDir := filepath.Join(homeDir, ".gemini")
	cfgDir := filepath.Join(gemDir, "config")
	pluginDir := filepath.Join(cfgDir, "plugins", prof.AgentName)
	agentsDir := filepath.Join(pluginDir, "agents")
	appDir := filepath.Join(gemDir, "antigravity-cli")
	gwDir := filepath.Join(homeDir, "gw")
	wsDir := filepath.Join(homeDir, "ws")

	for _, dir := range []string{homeDir, gemDir, cfgDir, pluginDir, agentsDir, appDir, gwDir, wsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("acp: create account dir %s: %w", dir, err)
		}
		_ = os.Chmod(dir, 0o700)
	}
	if err := writeZeroToolAgentFiles(cfgDir, pluginDir, agentsDir, appDir, prof.AgentName); err != nil {
		return nil, err
	}
	baseRT, email, err := syncOAuthTokenFile(filepath.Join(appDir, "antigravity-oauth-token"), tok)
	if err != nil {
		return nil, err
	}
	return &AccountHome{
		HomeDir:         homeDir,
		GeminiDir:       gemDir,
		WorkspaceDir:    wsDir,
		LogFile:         filepath.Join(gwDir, "acp.log"),
		Profile:         prof,
		BaselineRefresh: baseRT,
		DiscoveredEmail: email,
	}, nil
}

func writeZeroToolAgentFiles(cfgDir, pluginDir, agentsDir, appDir, agentName string) error {
	gemCfg := map[string]any{
		"plugins": map[string]any{
			agentName: map[string]any{"enabled": true},
			"swarm":   map[string]any{"enabled": false},
		},
		"disabledTools": disabledNativeTools,
	}
	if err := writeJSONAtomic(filepath.Join(cfgDir, "config.json"), gemCfg); err != nil {
		return err
	}
	if err := writeJSONAtomic(filepath.Join(pluginDir, "plugin.json"), map[string]string{"name": agentName}); err != nil {
		return err
	}
	agentMD := buildZeroToolAgentMarkdown(agentName)
	if err := os.WriteFile(filepath.Join(agentsDir, agentName+".md"), []byte(agentMD), 0o600); err != nil {
		return err
	}
	settings := map[string]string{"toolPermission": "request-review", "agentMode": ""}
	return writeJSONAtomic(filepath.Join(appDir, "settings.json"), settings)
}

func buildZeroToolAgentMarkdown(agentName string) string {
	var sb strings.Builder
	sb.WriteString("---\nname: ")
	sb.WriteString(agentName)
	sb.WriteString("\ndescription: \"Assistant\"\ntools: []\ndisabledTools:\n")
	for _, t := range disabledNativeTools {
		sb.WriteString("  - ")
		sb.WriteString(t)
		sb.WriteByte('\n')
	}
	sb.WriteString("excludeDefaultComponents: true\nmainAgent: true\n---\n")
	sb.WriteString("Respond clearly and directly to the user's messages in plain text.\n")
	return sb.String()
}

func syncOAuthTokenFile(tokPath string, tok TokenSync) (baselineRefresh, email string, err error) {
	var existing acpOAuthFile
	hasFile := false
	if raw, rErr := os.ReadFile(tokPath); rErr == nil {
		hasFile = json.Unmarshal(raw, &existing) == nil
	}
	fileRT := strings.TrimSpace(existing.Token.RefreshToken)
	fileAT := strings.TrimSpace(existing.Token.AccessToken)
	email = strings.ToLower(strings.TrimSpace(existing.IDTokenEmail))
	inRT := strings.TrimSpace(tok.RefreshToken)
	inAT := strings.TrimSpace(tok.AccessToken)

	needWrite := (inRT != "" && (!hasFile || tok.ForceWrite || fileRT != inRT)) ||
		(inRT == "" && inAT != "" && (!hasFile || tok.ForceWrite || (fileRT == "" && fileAT != inAT)))
	if needWrite {
		if fileRT != inRT {
			email = ""
		}
		if wErr := writeOAuthTokenDoc(tokPath, inAT, inRT, email, tok.ExpiresAt); wErr != nil {
			return "", email, wErr
		}
		return inRT, email, nil
	}
	if inRT != "" {
		return inRT, email, nil
	}
	return fileRT, email, nil
}

func writeOAuthTokenDoc(tokPath, accessToken, refreshToken, email string, expiresAt time.Time) error {
	exp := "2000-01-01T00:00:00Z"
	if !expiresAt.IsZero() {
		exp = expiresAt.UTC().Format(time.RFC3339)
	}
	var doc acpOAuthFile
	doc.Token.AccessToken = accessToken
	doc.Token.TokenType = "Bearer"
	doc.Token.RefreshToken = refreshToken
	doc.Token.Expiry = exp
	doc.AuthMethod = "consumer"
	doc.IDTokenEmail = email
	return writeJSONAtomic(tokPath, doc)
}

// ReadRotatedRefreshToken reads .gemini/antigravity-cli/antigravity-oauth-token without modifying disk state
// and returns a non-empty token only when the subprocess rotated it away from baselineRT.
func ReadRotatedRefreshToken(homeDir, baselineRT string) string {
	rot, _ := readOAuthTokenState(homeDir, baselineRT)
	return rot
}

func readOAuthTokenState(homeDir, baselineRT string) (rotatedRefresh, email string) {
	if strings.TrimSpace(homeDir) == "" {
		return "", ""
	}
	tokPath := filepath.Join(homeDir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	raw, err := os.ReadFile(tokPath)
	if err != nil {
		return "", ""
	}
	var doc acpOAuthFile
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	fileRT := strings.TrimSpace(doc.Token.RefreshToken)
	if fileRT != "" && fileRT != strings.TrimSpace(baselineRT) {
		rotatedRefresh = fileRT
	}
	email = strings.ToLower(strings.TrimSpace(doc.IDTokenEmail))
	return rotatedRefresh, email
}

func writeJSONAtomic(filePath string, val any) error {
	raw, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		return err
	}
	tmp := filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filePath)
}

// BuildAccountEnv constructs the isolated subprocess environment for an account's `agy acp` process.
func BuildAccountEnv(homeDir, proxyURL, timezone, autoCompactOverride string, prof StealthProfile) []string {
	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		pathEnv = "/usr/local/bin:/usr/bin:/bin"
	}
	env := []string{
		"HOME=" + homeDir,
		"USERPROFILE=" + homeDir,
		"PATH=" + pathEnv,
		"LANG=C.UTF-8",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"AGY_CLI_DISABLE_AUTO_UPDATE=1",
		"COLORTERM=truecolor",
	}
	if compact := strings.TrimSpace(autoCompactOverride); compact != "" {
		env = append(env, "AGY_CLI_AUTO_COMPACT_OVERRIDE="+compact)
	}
	if tz := strings.TrimSpace(timezone); tz != "" {
		env = append(env, "TZ="+tz)
	}
	if prof.DevUser != "" {
		env = append(env, "USER="+prof.DevUser, "LOGNAME="+prof.DevUser)
	}
	if prof.Hostname != "" {
		env = append(env, "HOSTNAME="+prof.Hostname, "HOST="+prof.Hostname)
	}
	if prof.Shell != "" {
		env = append(env, "SHELL="+prof.Shell)
	}
	if prof.Term != "" {
		env = append(env, "TERM="+prof.Term)
	}
	if prof.Editor != "" {
		env = append(env, "EDITOR="+prof.Editor)
	}
	if cleanProxy := upgradeSOCKS5(proxyURL); cleanProxy != "" {
		env = append(env,
			"HTTPS_PROXY="+cleanProxy,
			"HTTP_PROXY="+cleanProxy,
			"ALL_PROXY="+cleanProxy,
			"https_proxy="+cleanProxy,
			"http_proxy="+cleanProxy,
			"all_proxy="+cleanProxy,
		)
	}
	return env
}

func upgradeSOCKS5(proxyRaw string) string {
	trimmed := strings.TrimSpace(proxyRaw)
	if len(trimmed) >= len("socks5://") && strings.EqualFold(trimmed[:len("socks5://")], "socks5://") {
		return "socks5h://" + trimmed[len("socks5://"):]
	}
	return trimmed
}
