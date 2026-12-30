package acp

import (
	"context"
	"errors"
	"syscall"
	"testing"
)

func (p *Pool) wantNoWorker(t *testing.T, accountID int64) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.workers[accountID] != nil {
		t.Error("a worker without a proxy is in service")
	}
}

// A worker that has just finished its start finds the proxy required, though nobody has got to cancel its run.
func TestColdStartJoinsNoPoolThatRequiresAProxy(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	await, release := cli.Hold("initialize")
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := p.ExecuteTurn(context.Background(), officialInput(cli, 1, ""), nil)
		done <- err
	}()
	await()
	p.mu.Lock()
	p.requireProxy = true
	p.mu.Unlock()
	release()
	wantACPError(t, <-done, 502, "PROXY_UNREACHABLE")
	p.wantNoWorker(t, 1)
	pid := cli.Calls("acp")[0].PID
	waitFor(t, "the process to end", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
	if n := len(cli.Calls("prompt")); n != 0 {
		t.Errorf("%d prompts were sent without a proxy", n)
	}
}

// Wherever the switch meets a start, nothing without a proxy is left once it returns.
func TestRequireProxyMeetsColdStarts(t *testing.T) {
	t.Parallel()
	p, cli := newOfficialPool(t)
	for round := range int64(12) {
		p.SetRequireProxy(false)
		await, release := cli.Hold("initialize")
		done := make(chan error, 1)
		go func() {
			_, err := p.ExecuteTurn(context.Background(), officialInput(cli, 100+round, ""), nil)
			done <- err
		}()
		if round == 0 {
			await() // the marker stays for the later rounds
		}
		go release()
		p.SetRequireProxy(true)
		p.wantNoWorker(t, 100+round)
		if err := <-done; err == nil {
			t.Error("the turn went on without a proxy")
		}
		p.wantNoWorker(t, 100+round)
	}
	for _, call := range cli.Calls("acp") {
		if !errors.Is(syscall.Kill(call.PID, 0), syscall.ESRCH) {
			t.Errorf("process %d is still there", call.PID)
		}
	}
}
