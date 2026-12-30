package acp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
)

// RunUsageCommand executes `agy -p /usage --output-format json` inside the account's isolated HOME. in needs no Model
// and no Request.
func (p *Pool) RunUsageCommand(ctx context.Context, in TurnInput) ([]byte, *AccountHome, error) {
	if err := checkRequiredProxy(in.RequireProxy, in.ProxyURL); err != nil {
		return nil, nil, err
	}
	slot := p.slot(in.AccountID)
	runCtx, finish, err := p.beginRun(ctx, slot, in.ProxyURL)
	if err != nil {
		return nil, nil, err
	}
	defer finish()
	home, err := p.prepareHome(slot, in)
	if err != nil {
		return nil, nil, err
	}
	out, err := runUsage(runCtx, home, in)
	if ended := endedByPool(runCtx); ended != nil {
		return nil, nil, ended
	}
	return out, home, err
}

func runUsage(ctx context.Context, home *AccountHome, in TurnInput) ([]byte, error) {
	out, err := usageCommand(ctx, in.AgyBin, home, in.ProxyURL, in.Timezone).CombinedOutput()
	disk := readDiskToken(home.HomeDir)
	home.RotatedRefresh = disk.rotatedFrom(home.BaselineRefresh)
	home.DiscoveredEmail = cmp.Or(disk.email, home.DiscoveredEmail)
	home.AccessToken, home.ExpiresAt, home.ProjectID = disk.access, disk.expiry, readCloudProject(home.HomeDir)
	doc, failure := parseUsageOutput(out)
	if failure == "" && (doc || err == nil) {
		return out, nil
	}
	// gw/acp.log belongs to the `agy acp` worker, whose turns may be failing for their own reasons right now.
	return nil, classifyText(cmp.Or(failure, strings.TrimSpace(string(out)), errText(err)), logScope{})
}

// usageCommand builds the one agy command that answers without a model turn. It takes no --settings: agy 1.6 exits
// with `unknown setting "telemetryEnabled"`, so telemetry is switched off in settings.json.
func usageCommand(ctx context.Context, agyBin string, home *AccountHome, proxyURL, timezone string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, agyBin, "-p", "/usage", "--output-format", "json", "--agent", home.Profile.AgentName)
	cmd.Dir = home.WorkspaceDir
	cmd.Env = BuildAccountEnv(home.HomeDir, proxyURL, timezone, "", home.Profile)
	configureSubprocess(cmd)
	return cmd
}

// parseUsageOutput reports whether out is a JSON document, and the error in it: agy also reports failures as JSON.
func parseUsageOutput(out []byte) (isDocument bool, failure string) {
	var doc struct {
		Status string `json:"status"`
		Error  any    `json:"error"`
	}
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &doc) != nil {
		return false, ""
	}
	if !strings.EqualFold(doc.Status, "ERROR") {
		return true, ""
	}
	text, isText := doc.Error.(string)
	if !isText {
		text = string(trimmed)
	}
	return true, cmp.Or(strings.TrimSpace(text), "agy reported an error without a message")
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
