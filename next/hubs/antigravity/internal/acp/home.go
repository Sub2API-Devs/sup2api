package acp

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var disabledNativeTools = []string{
	"manage_task",
	"schedule",
	"read_file",
	"view_file",
	"write_file",
	"write_to_file",
	"edit_file",
	"replace_file_content",
	"multi_replace_file_content",
	"run_command",
	"command_status",
	"bash",
	"grep_search",
	"find_by_name",
	"list_dir",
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
	AccountState
}

// ProfileForAccount derives a deterministic stealth profile from accountID.
func ProfileForAccount(accountID int64) StealthProfile {
	return profileFor(strconv.FormatInt(accountID, 10))
}

func profileFor(seed string) StealthProfile {
	sum := sha256.Sum256([]byte("agy-acp-stealth:" + seed))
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
	return filepath.Join(stateRoot(stateDir), "accounts", strconv.FormatInt(accountID, 10))
}

func stateRoot(stateDir string) string {
	if base := strings.TrimSpace(stateDir); base != "" {
		return base
	}
	return filepath.Join(os.TempDir(), "antigravity-hub-state")
}

// stagingRoot holds the homes of logins and checks, each for one agy run.
func stagingRoot(stateDir string) string { return filepath.Join(stateRoot(stateDir), "oauth-staging") }

// stagingHome lays out a new home below stagingRoot. The caller calls remove when no process uses it any longer.
func (p *Pool) stagingHome(name string) (home *AccountHome, remove func(), err error) {
	dir := filepath.Join(stagingRoot(p.stateDir), name)
	remove = func() { _ = os.RemoveAll(dir) }
	home, err = prepareHomeDir(dir, profileFor(name)) // creates it with mode 0700
	if err != nil {
		remove()
		return nil, nil, err
	}
	return home, remove, nil
}

// PrepareAccountHome creates the isolated 0700 account directory, zero-tool agent config, and synced token file. All of
// it can be built from the database, so an account whose directory is gone just gets a new one.
func PrepareAccountHome(stateDir string, accountID int64, tok TokenSync) (*AccountHome, error) {
	home, err := prepareHomeDir(AccountDir(stateDir, accountID), ProfileForAccount(accountID))
	if err != nil {
		return nil, err
	}
	home.BaselineRefresh, home.DiscoveredEmail, err = syncOAuthTokenFile(home.HomeDir, tok)
	if err != nil {
		return nil, err
	}
	return home, nil
}

// prepareHomeDir lays out homeDir as the HOME of an agy process without tools or credentials.
func prepareHomeDir(homeDir string, prof StealthProfile) (*AccountHome, error) {
	gemDir := filepath.Join(homeDir, ".gemini")
	cfgDir := filepath.Join(gemDir, "config")
	pluginDir := filepath.Join(cfgDir, "plugins", prof.AgentName)
	agentsDir := filepath.Join(pluginDir, "agents")
	appDir := filepath.Join(gemDir, "antigravity-cli")
	gwDir := filepath.Join(homeDir, "gw")
	wsDir := filepath.Join(homeDir, "ws")
	tmpDir := filepath.Join(homeDir, "tmp")

	for _, dir := range []string{homeDir, gemDir, cfgDir, pluginDir, agentsDir, appDir, gwDir, wsDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("acp: create account dir %s: %w", dir, err)
		}
		_ = os.Chmod(dir, 0o700)
	}
	if err := writeZeroToolAgentFiles(cfgDir, pluginDir, agentsDir, appDir, prof.AgentName); err != nil {
		return nil, err
	}
	return &AccountHome{
		HomeDir:      homeDir,
		GeminiDir:    gemDir,
		WorkspaceDir: wsDir,
		LogFile:      filepath.Join(gwDir, "acp.log"),
		Profile:      prof,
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
	if err := writeFileAtomic(filepath.Join(agentsDir, agentName+".md"), []byte(agentMD)); err != nil {
		return err
	}
	// agy 1.6 reads telemetryEnabled only from this file: as a --settings key it is an error, and `agy -p` has no
	// --disable-telemetry. What `agy -p` still reports goes through the account's proxy like everything else.
	settings := map[string]any{"toolPermission": "request-review", "agentMode": "", "telemetryEnabled": false}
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
		"TMPDIR=" + filepath.Join(homeDir, "tmp"),
		"TMP=" + filepath.Join(homeDir, "tmp"),
		"TEMP=" + filepath.Join(homeDir, "tmp"),
		"XDG_CONFIG_HOME=" + filepath.Join(homeDir, ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(homeDir, ".cache"),
		"XDG_STATE_HOME=" + filepath.Join(homeDir, ".local", "state"),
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
