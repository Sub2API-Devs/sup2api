package acp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
)

// usageRun is a running /usage command. It can rewrite the account's token file, so it ends when the account changes.
type usageRun struct {
	cancel context.CancelCauseFunc
	done   chan struct{} // closed when the process has exited
}

// RunUsageCommand executes `agy -p /usage --output-format json` inside the account's isolated HOME. in needs no Model
// and no Request.
func (p *Pool) RunUsageCommand(ctx context.Context, in TurnInput) ([]byte, *AccountHome, error) {
	if err := checkRequiredProxy(in.RequireProxy, in.ProxyURL); err != nil {
		return nil, nil, err
	}
	slot := p.slot(in.AccountID)
	runCtx, cancel := context.WithCancelCause(ctx)
	run := &usageRun{cancel: cancel, done: make(chan struct{})}
	p.mu.Lock()
	slot.usages[run] = struct{}{} // before the version check, so that no change can slip in between
	p.mu.Unlock()
	defer func() {
		close(run.done)
		cancel(nil)
		p.mu.Lock()
		delete(slot.usages, run)
		p.mu.Unlock()
	}()

	home, err := p.prepareHome(slot, in)
	if err != nil {
		return nil, nil, err
	}
	out, err := runUsage(runCtx, home, in)
	var changed *ACPError
	if errors.As(context.Cause(runCtx), &changed) {
		return nil, nil, changed
	}
	return out, home, err
}

func runUsage(ctx context.Context, home *AccountHome, in TurnInput) ([]byte, error) {
	cmd := exec.CommandContext(ctx, in.AgyBin, "-p", "/usage", "--output-format", "json", "--agent", home.Profile.AgentName)
	cmd.Dir = home.WorkspaceDir
	cmd.Env = BuildAccountEnv(home.HomeDir, in.ProxyURL, in.Timezone, "", home.Profile)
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
		return nil, classifyText(msg, logScope{})
	}
	return out, nil
}

func looksLikeJSONObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && json.Valid(trimmed)
}
