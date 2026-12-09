package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// Every platform entry of every account type says who writes the answer:
// the host relays the upstream's, on every endpoint.
func TestManifestAnswersPassthrough(t *testing.T) {
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	entries := 0
	for _, at := range m.AccountTypes {
		for _, ap := range at.Platforms {
			entries++
			if ap.Answer != manifest.AnswerPassthrough || ap.PluginAnswers() || len(ap.AnswerHeaders) > 0 {
				t.Errorf("%s on %s: answer %q, by endpoint %v, headers %v", at.ID, ap.Platform, ap.Answer, ap.AnswerByEndpoint, ap.AnswerHeaders)
			}
		}
	}
	if entries == 0 {
		t.Fatal("no account type platform entry")
	}
}
