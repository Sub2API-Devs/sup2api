package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

const (
	processMasterKey = "synthetic-process-test-master-key"
	leaseKey         = "codex_hub:singleton_lease"
)

// The real process: configuration, migration, helper supervision, console and API, then a stop by SIGTERM.
func TestProcessStartsServesAndStops(t *testing.T) {
	bin := t.TempDir()
	hubBin, cliBin := filepath.Join(bin, "codex-hub"+testExeSuffix), filepath.Join(bin, "fakecli"+testExeSuffix)
	for out, pkg := range map[string]string{hubBin: ".", cliBin: "../../internal/bridge/bridgetest/fakecli"} {
		if msg, err := exec.Command("go", "build", "-o", out, pkg).CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, msg)
		}
	}
	mr := miniredis.RunT(t)
	addr := freeAddr(t)
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	schema := "cxhub_proc_" + hex.EncodeToString(suffix[:])
	dropSchemaAfter(t, schema)

	env := append(os.Environ(),
		"CODEX_HUB_LISTEN="+addr,
		"DATABASE_URL="+testpg.URL(t),
		"REDIS_URL=redis://"+mr.Addr(),
		"CODEX_HUB_SCHEMA="+schema,
		"CODEX_HUB_MASTER_KEY="+processMasterKey,
		"CODEX_HUB_ADMIN_PASSWORD=synthetic-admin-password",
		"CODEX_HUB_CLI_BIN="+cliBin,
		"CODEX_HUB_STATE_DIR="+t.TempDir(),
	)
	var log bytes.Buffer
	hub := exec.Command(hubBin)
	configureTestCommand(hub)
	hub.Env, hub.Stdout, hub.Stderr = env, &log, &log
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- hub.Wait() }()
	defer hub.Process.Kill()

	base := "http://" + addr
	deadline := time.Now().Add(30 * time.Second)
	for {
		if status, _ := request(base+"/healthz", ""); status == http.StatusOK {
			break
		}
		select {
		case err := <-exited:
			t.Fatalf("the hub ended before it was healthy: %v\n%s", err, log.String())
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			_ = hub.Process.Kill()
			<-exited
			t.Fatalf("the hub never became healthy\n%s", log.String())
		}
	}
	if status, body := request(base+"/", ""); status != http.StatusOK || !strings.Contains(body, `<div id="app">`) {
		t.Errorf("GET / = %d %s, want the console", status, body)
	}
	if status, body := request(base+"/api/v1/admin/login", `{"username":"admin","password":"synthetic-admin-password"}`); status != http.StatusOK || !strings.Contains(body, `"s2h_`) {
		t.Errorf("login = %d %s", status, body)
	}
	if !mr.DB(1).Exists(leaseKey) {
		t.Errorf("%s is not held while the hub runs", leaseKey)
	}

	// A second instance must refuse to start next to the first one.
	second := exec.Command(hubBin)
	second.Env = append(env, "CODEX_HUB_LISTEN="+freeAddr(t))
	if out, err := second.CombinedOutput(); err == nil || !strings.Contains(string(out), "CODEX_HUB_IGNORE_SINGLETON_LEASE") {
		t.Errorf("second instance: %v\n%s", err, out)
	}

	if err := sendGracefulStop(hub); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("exit after SIGTERM: %v\n%s", err, log.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the hub did not stop after SIGTERM")
	}
	if mr.DB(1).Exists(leaseKey) {
		t.Errorf("%s is still held after a clean stop: the next start would have to wait for it", leaseKey)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// request GETs url, or POSTs body when there is one. Status 0 means the server did not answer.
func request(url, body string) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return 0, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Sprint(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func dropSchemaAfter(t *testing.T, schema string) {
	t.Helper()
	c, err := crypto.NewCipher(processMasterKey)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(store.Options{DatabaseURL: testpg.URL(t), Schema: schema, MaxConns: 1, Cipher: c})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = pgdbtool.DropSchema(context.Background(), st.DB(), schema)
		_ = st.Close()
	})
}
