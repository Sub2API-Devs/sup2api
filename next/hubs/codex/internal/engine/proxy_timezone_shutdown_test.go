package engine

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

// Shutdown must not wait for a lookup whose peer never answers, whichever part of the answer is missing and however
// many accounts queue for a slot.
func TestShutdownEndsHangingTimezoneLookups(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter){
		"no answer": func(http.ResponseWriter) {},
		"no end of the body": func(w http.ResponseWriter) {
			subhubtest.SetResponseMeta(w, http.StatusOK, "HTTP/1.1", http.Header{})
			_, _ = io.WriteString(w, `{"success":true,`)
			w.(http.Flusher).Flush()
		},
	} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			defer close(release) // before the bridge stops, which waits for its calls
			const accounts = 3 * proxyTimezoneConcurrency
			mem := NewMemoryAccountBackend()
			for id := int64(1); id <= accounts; id++ {
				mem.Put(AccountRuntimeInfo{ID: id, Timezone: codexprim.TimezoneProxy, ProxyURL: zoneProxyA})
			}
			asked := make(chan struct{}, accounts)
			br, _ := newScriptedBridge(t, func(w http.ResponseWriter, _ subhubtest.Call) {
				answer(w)
				asked <- struct{}{}
				<-release
			})
			eng, err := New(Config{
				Endpoints: Endpoints{Auth: "https://auth.openai.com", ChatGPT: "https://chatgpt.com"}, Bridge: br, Accounts: mem,
				InitialSettings: []byte(`{"telemetry_enabled":false}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			for range proxyTimezoneConcurrency {
				<-asked
			}
			done := make(chan error, 1)
			go func() { done <- eng.Shutdown(context.Background()) }()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second): // well below proxyTimezoneTimeout
				t.Fatal("Shutdown waits for the lookups")
			}
			if acc, _ := mem.GetAccount(context.Background(), 1); acc.ProxyTimezoneFP != "" || len(asked) != 0 {
				t.Errorf("stored %+v, %d more lookups", acc, len(asked))
			}
		})
	}
}
