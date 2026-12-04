package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCore answers the three calls of install as the core does (CONTRACTS
// §5.7, §80.2; design #25 §H.4): the review of the package, the step-up
// verification and the install with consent. It keeps what it received.
type fakeCore struct {
	t *testing.T
	// stepUp makes the install ask for a verification first.
	stepUp bool
	// warnings are the install's answer.
	warnings []converterWarning
	// review replaces fakeReview.
	review string
	// refuse is the error body the install is answered with (403).
	refuse string

	calls    []string          // "METHOD path" in order
	consent  json.RawMessage   // multipart field "consent" of the install
	verify   map[string]string // body of POST /me/verify
	proof    string            // X-Verify-Proof of the install that passed
	packages [][]byte          // multipart field "file" of every upload
}

const fakeReview = `{
  "plugin_key": "_acme__codec", "version": "1.2.0", "trust": "verified", "signature_status": "valid", "package_sha256": "abc123",
  "host_permissions": [{"id": "net", "risk": "high", "scope": {"hosts": ["api.acme.test"]}}, {"id": "events.subscribe", "risk": "low", "scope": null}],
  "converters": [{"protocol": "openai.chat", "side": "inbound", "builtin": true, "current_provider": "core", "duplicate": true}],
  "risks": [{"code": "converter", "level": "high", "message": "converts the answers clients receive"}],
  "warnings": [{"code": "converter_duplicate", "message": "core keeps converting openai.chat; this converter is not in effect"}]
}`

func (f *fakeCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "Bearer sak_test" {
		f.fail(w, http.StatusUnauthorized, `{"code": "unauthenticated", "message": "invalid access key"}`)
		return
	}
	switch r.URL.Path {
	case "/api/v1/plugins/review-upload":
		f.readPackage(r)
		io.WriteString(w, `{"data": `+f.reviewJSON()+`}`)
	case "/api/v1/me/verify":
		if err := json.NewDecoder(r.Body).Decode(&f.verify); err != nil {
			f.t.Error(err)
		}
		io.WriteString(w, `{"data": {"proof": "proof-1"}}`)
	case "/api/v1/plugins/upload":
		f.readPackage(r)
		if f.stepUp && r.Header.Get("X-Verify-Proof") == "" {
			f.fail(w, http.StatusForbidden, `{"code": "verification_required", "message": "verification required",
				"details": {"scope": "plugin.grant", "context": "POST /api/v1/plugins/upload"}}`)
			return
		}
		f.proof, f.consent = r.Header.Get("X-Verify-Proof"), json.RawMessage(r.FormValue("consent"))
		if f.refuse != "" {
			f.fail(w, http.StatusForbidden, f.refuse)
			return
		}
		warnings, _ := json.Marshal(append([]converterWarning{}, f.warnings...))
		io.WriteString(w, `{"data": {"review": `+f.reviewJSON()+`, "consent": {"status": "approved"}, "warnings": `+string(warnings)+`}}`)
	default:
		f.fail(w, http.StatusNotFound, `{"code": "not_found", "message": "no such route"}`)
	}
}

func (f *fakeCore) reviewJSON() string {
	if f.review != "" {
		return f.review
	}
	return fakeReview
}

// revokedReview asks for a revoked optional permission (kv), a revoked
// required one (net) and one never revoked.
const revokedReview = `{
  "plugin_key": "_acme__codec", "version": "1.2.0", "trust": "verified", "signature_status": "valid", "package_sha256": "abc123",
  "host_permissions": [
    {"id": "kv", "risk": "low", "scope": null, "optional": true, "revoked": true},
    {"id": "net", "risk": "high", "scope": {"hosts": ["api.acme.test"]}, "optional": false, "revoked": true},
    {"id": "events.subscribe", "risk": "low", "scope": null, "optional": false, "revoked": false}]
}`

// riskyReview brings a high risk the replaced version does not have.
const riskyReview = `{
  "plugin_key": "_acme__codec", "version": "1.2.0", "trust": "verified", "signature_status": "valid", "package_sha256": "abc123",
  "host_permissions": [],
  "risks": [{"code": "converter", "level": "high", "new": true, "message": "converts the answers clients receive"}]
}`

func (f *fakeCore) fail(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	io.WriteString(w, `{"error": `+body+`}`)
}

func (f *fakeCore) readPackage(r *http.Request) {
	file, _, err := r.FormFile("file")
	if err != nil {
		f.t.Errorf("%s: multipart field file: %v", r.URL.Path, err)
		return
	}
	b, _ := io.ReadAll(file)
	f.packages = append(f.packages, b)
}

// install runs the command against core and returns its exit code, stdout
// and stderr.
func (f *fakeCore) install(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	f.t = t
	srv := httptest.NewServer(f)
	defer srv.Close()
	pkg := filepath.Join(t.TempDir(), "codec-1.2.0-linux-amd64.s2plugin")
	writeFile(t, pkg, "package bytes")
	var out, errb bytes.Buffer
	code := run(append([]string{"install", "--server", srv.URL + "/", pkg}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

// consentOf decodes the consent the fake core received.
func (f *fakeCore) consentOf(t *testing.T) map[string]any {
	t.Helper()
	var c map[string]any
	if err := json.Unmarshal(f.consent, &c); err != nil {
		t.Fatalf("consent %q: %v", f.consent, err)
	}
	return c
}

// Without --approve install only shows the core's review: what approving
// grants, the converters the package declares and who converts now.
func TestInstallReviewsWithoutApprove(t *testing.T) {
	t.Setenv(envAccessKey, "sak_test")
	core := &fakeCore{}
	code, out, errs := core.install(t)
	if code != 0 || out != "" || strings.Join(core.calls, ", ") != "POST /api/v1/plugins/review-upload" {
		t.Fatalf("exit %d, stdout %q, calls %v\n%s", code, out, core.calls, errs)
	}
	for _, want := range []string{
		"_acme__codec 1.2.0 (trust verified, signature valid)",
		"host permission net (high)",
		"converter openai.chat:inbound (now provided by core; built-in: replacing it takes --confirm-builtin)",
		"risk converter (high): converts the answers clients receive",
		"warning: converter_duplicate: core keeps converting openai.chat",
		"not installed: pass --approve",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errs)
		}
	}
}

// --approve installs with the consent of the console's "approve all": every
// host permission as asked, on the package reviewed, and no converter answer.
func TestInstallApproves(t *testing.T) {
	t.Setenv(envAccessKey, "sak_test")
	core := &fakeCore{}
	code, out, errs := core.install(t, "--approve")
	if code != 0 || out != "_acme__codec 1.2.0\n" {
		t.Fatalf("exit %d, stdout %q\n%s", code, out, errs)
	}
	if got := strings.Join(core.calls, ", "); got != "POST /api/v1/plugins/review-upload, POST /api/v1/plugins/upload" {
		t.Fatalf("calls = %s", got)
	}
	if len(core.packages) != 2 || string(core.packages[0]) != "package bytes" || string(core.packages[1]) != "package bytes" {
		t.Fatalf("packages = %q", core.packages)
	}
	want := `{"grants":[{"permission":"net","scope":{"hosts":["api.acme.test"]}},{"permission":"events.subscribe"}],"denied":[],"package_sha256":"abc123"}`
	if string(core.consent) != want {
		t.Fatalf("consent = %s\nwant      %s", core.consent, want)
	}
}

// --replace-converter <protocol>:inbound is the consent's
// converter_choices {"<protocol>/inbound": "replace"} (design #25 §H.4).
// Without --confirm-builtin the consent does not confirm a built-in
// protocol: the core keeps its own converter and says so, which install
// prints.
func TestInstallReplaceConverter(t *testing.T) {
	t.Setenv(envAccessKey, "sak_test")
	core := &fakeCore{warnings: []converterWarning{{Code: "builtin_replace_unconfirmed", Message: "replacing the built-in converter of openai.chat was not confirmed"}}}
	code, _, errs := core.install(t, "--approve", "--replace-converter", "openai.chat:inbound", "--replace-converter", "acme.talk:inbound")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	c := core.consentOf(t)
	choices, _ := json.Marshal(c["converter_choices"])
	if string(choices) != `{"acme.talk/inbound":"replace","openai.chat/inbound":"replace"}` {
		t.Fatalf("converter_choices = %s", choices)
	}
	if _, confirmed := c["confirm_builtin"]; confirmed {
		t.Fatalf("confirm_builtin sent without --confirm-builtin: %s", core.consent)
	}
	if !strings.Contains(errs, "warning: builtin_replace_unconfirmed: replacing the built-in converter of openai.chat was not confirmed") {
		t.Fatalf("the core's warning is not printed:\n%s", errs)
	}

	for name, args := range map[string][]string{
		"outbound side": {"--replace-converter", "openai.chat:outbound"},
		"no side":       {"--replace-converter", "openai.chat"},
		"no protocol":   {"--replace-converter", ":inbound"},
		"api key form":  {"--replace-converter", "openai.chat/inbound"},
	} {
		core := &fakeCore{}
		if code, _, errs := core.install(t, append([]string{"--approve"}, args...)...); code == 0 || !strings.Contains(errs, "want <protocol>:inbound") || len(core.calls) != 0 {
			t.Errorf("%s: exit %d, calls %v\n%s", name, code, core.calls, errs)
		}
	}
}

// --confirm-builtin is the consent's confirm_builtin: true, the second
// confirmation replacing a built-in protocol's converter takes. Alone it
// confirms nothing and is refused before the core is called.
func TestInstallConfirmBuiltin(t *testing.T) {
	t.Setenv(envAccessKey, "sak_test")
	core := &fakeCore{}
	code, _, errs := core.install(t, "--approve", "--replace-converter", "openai.chat:inbound", "--confirm-builtin")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	c := core.consentOf(t)
	choices, _ := json.Marshal(c["converter_choices"])
	if c["confirm_builtin"] != true || string(choices) != `{"openai.chat/inbound":"replace"}` {
		t.Fatalf("consent = %s", core.consent)
	}
	if strings.Contains(errs, "warning:") {
		t.Fatalf("warnings without any from the core:\n%s", errs)
	}

	core = &fakeCore{}
	if code, _, errs := core.install(t, "--approve", "--confirm-builtin"); code == 0 || !strings.Contains(errs, "--confirm-builtin confirms a --replace-converter") || len(core.calls) != 0 {
		t.Fatalf("--confirm-builtin alone: exit %d, calls %v\n%s", code, core.calls, errs)
	}
}

// The install spends a step-up proof (CONTRACTS §80.2): the refusal is
// answered with the two-factor code, or without one the password, and the
// install sent again with the proof and the same consent.
func TestInstallAnswersStepUp(t *testing.T) {
	t.Setenv(envAccessKey, "sak_test")
	for name, tc := range map[string]struct {
		args     []string
		password string
		want     map[string]string
	}{
		"two-factor code": {args: []string{"--verify-code", "123456"}, password: "secret", want: map[string]string{"method": "totp", "code": "123456"}},
		"password":        {password: "secret", want: map[string]string{"method": "password", "password": "secret"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(envPassword, tc.password)
			core := &fakeCore{stepUp: true}
			code, _, errs := core.install(t, append([]string{"--approve", "--replace-converter", "openai.chat:inbound", "--confirm-builtin"}, tc.args...)...)
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, errs)
			}
			want := "POST /api/v1/plugins/review-upload, POST /api/v1/plugins/upload, POST /api/v1/me/verify, POST /api/v1/plugins/upload"
			if got := strings.Join(core.calls, ", "); got != want {
				t.Fatalf("calls = %s", got)
			}
			tc.want["scope"], tc.want["context"] = "plugin.grant", "POST /api/v1/plugins/upload"
			if got, _ := json.Marshal(core.verify); string(got) != string(mustJSON(t, tc.want)) {
				t.Fatalf("verify = %s, want %s", got, mustJSON(t, tc.want))
			}
			if core.proof != "proof-1" || core.consentOf(t)["confirm_builtin"] != true {
				t.Fatalf("proof %q, consent %s", core.proof, core.consent)
			}
		})
	}

	t.Setenv(envPassword, "")
	core := &fakeCore{stepUp: true}
	if code, _, errs := core.install(t, "--approve"); code == 0 || !strings.Contains(errs, "verification_required") || !strings.Contains(errs, "--verify-code") {
		t.Fatalf("no answer to the verification: exit %d\n%s", code, errs)
	}
}

// The core's refusals reach the operator as it words them, field errors
// included; no access key is a usage error.
func TestInstallErrors(t *testing.T) {
	t.Setenv(envAccessKey, "sak_other")
	core := &fakeCore{}
	if code, _, errs := core.install(t, "--approve"); code == 0 || !strings.Contains(errs, "unauthenticated: invalid access key") {
		t.Fatalf("refused access key: exit %d\n%s", code, errs)
	}
	t.Setenv(envAccessKey, "")
	core = &fakeCore{}
	if code, _, errs := core.install(t); code == 0 || !strings.Contains(errs, envAccessKey+" is not set") || len(core.calls) != 0 {
		t.Fatalf("no access key: exit %d, calls %v\n%s", code, core.calls, errs)
	}
	// The flags that say how to approve are refused without --approve,
	// before the core is asked anything.
	t.Setenv(envAccessKey, "sak_test")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--grant", "kv"}, "--grant says how to approve the install"},
		{[]string{"--ack-answer-risk"}, "--ack-answer-risk says how to approve the install"},
		{[]string{"--ack-answer-risk", "--grant", "kv"}, "--grant and --ack-answer-risk say how to approve the install"},
	} {
		core = &fakeCore{}
		if code, out, errs := core.install(t, c.args...); code == 0 || out != "" || !strings.Contains(errs, c.want) || len(core.calls) != 0 {
			t.Fatalf("%v without --approve: exit %d, calls %v\n%s", c.args, code, core.calls, errs)
		}
	}
	// A grant the operator may not give names the permission it takes and
	// the host permissions it is for.
	denied := &apiError{Code: "permission_denied", Message: "granting [net] requires plugin:grant:high"}
	if err := json.Unmarshal([]byte(`{"permission": "plugin:grant:high", "host_permissions": ["net", "exec"]}`), &denied.Details); err != nil {
		t.Fatal(err)
	}
	if got := denied.Error(); got != "permission_denied: granting [net] requires plugin:grant:high\n  permission: plugin:grant:high\n  host_permissions: net, exec" {
		t.Fatalf("apiError = %q", got)
	}
	e := &apiError{Code: "invalid_argument", Message: "converter_choices do not match the converters the version declares"}
	if err := json.Unmarshal([]byte(`{"fields": [{"field": "converter_choices.acme.talk/inbound", "code": "unknown", "message": "the version declares no such converter"}]}`), &e.Details); err != nil {
		t.Fatal(err)
	}
	if got := e.Error(); got != "invalid_argument: converter_choices do not match the converters the version declares\n  converter_choices.acme.talk/inbound: the version declares no such converter" {
		t.Fatalf("apiError = %q", got)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A host permission an administrator revoked is not granted by --approve,
// as the console leaves it unticked: an optional one is denied, a required
// one stops the install before the core is called. --grant names the ones
// to grant again. The review marks them.
func TestInstallRevokedHostPermissions(t *testing.T) {
	t.Setenv(envAccessKey, "sak_test")
	core := &fakeCore{review: revokedReview}
	if code, _, errs := core.install(t); code != 0 || !strings.Contains(errs, "host permission kv (low; revoked: granted again only with --grant kv)") ||
		!strings.Contains(errs, "host permission events.subscribe (low)\n") {
		t.Fatalf("review: exit %d\n%s", code, errs)
	}

	core = &fakeCore{review: revokedReview}
	code, _, errs := core.install(t, "--approve", "--grant", "net")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	want := `{"grants":[{"permission":"net","scope":{"hosts":["api.acme.test"]}},{"permission":"events.subscribe"}],"denied":["kv"],"package_sha256":"abc123"}`
	if string(core.consent) != want {
		t.Fatalf("consent = %s\nwant      %s", core.consent, want)
	}

	core = &fakeCore{review: revokedReview}
	if code, _, errs = core.install(t, "--approve", "--grant", "net", "--grant", "kv"); code != 0 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	c := core.consentOf(t)
	if grants, _ := json.Marshal(c["grants"]); string(grants) != `[{"permission":"kv"},{"permission":"net","scope":{"hosts":["api.acme.test"]}},{"permission":"events.subscribe"}]` || len(c["denied"].([]any)) != 0 {
		t.Fatalf("consent with --grant kv = %s", core.consent)
	}

	const reviewed = "POST /api/v1/plugins/review-upload"
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"required and revoked": {args: []string{"--grant", "kv"}, want: "host permission net is required and was revoked: grant it again with --grant net"},
		"not asked for":        {args: []string{"--grant", "net", "--grant", "db.schema"}, want: "--grant db.schema: the version asks for no such host permission"},
	} {
		core := &fakeCore{review: revokedReview}
		if code, out, errs := core.install(t, append([]string{"--approve"}, tc.args...)...); code == 0 || out != "" || !strings.Contains(errs, tc.want) || strings.Join(core.calls, ", ") != reviewed {
			t.Errorf("%s: exit %d, stdout %q, calls %v\n%s", name, code, out, core.calls, errs)
		}
	}
}

// Approving a version that brings a high risk takes --ack-answer-risk:
// without it install stops before the core is asked to install. With it
// the core decides, and its refusal of an operator without
// plugin:grant:high (403 answer_risk_forbidden) is printed as it words it,
// with the permission and the risks of its details.
func TestInstallAnswerRisk(t *testing.T) {
	t.Setenv(envAccessKey, "sak_test")
	core := &fakeCore{review: riskyReview}
	if code, _, errs := core.install(t); code != 0 || !strings.Contains(errs, "risk converter (high, new: approving takes --ack-answer-risk): converts the answers clients receive") {
		t.Fatalf("review: exit %d\n%s", code, errs)
	}

	core = &fakeCore{review: riskyReview}
	code, out, errs := core.install(t, "--approve")
	if code == 0 || out != "" || !strings.Contains(errs, "high risk (converter): approving it takes --ack-answer-risk") || strings.Join(core.calls, ", ") != "POST /api/v1/plugins/review-upload" {
		t.Fatalf("no --ack-answer-risk: exit %d, stdout %q, calls %v\n%s", code, out, core.calls, errs)
	}

	core = &fakeCore{review: riskyReview}
	if code, out, errs = core.install(t, "--approve", "--ack-answer-risk"); code != 0 || out != "_acme__codec 1.2.0\n" || string(core.consent) != `{"grants":[],"denied":[],"package_sha256":"abc123"}` {
		t.Fatalf("--ack-answer-risk: exit %d, stdout %q, consent %s\n%s", code, out, core.consent, errs)
	}

	core = &fakeCore{review: riskyReview, refuse: `{"code": "answer_risk_forbidden",
		"message": "approving a plugin that writes or converts the answers sent to clients requires plugin:grant:high",
		"details": {"permission": "plugin:grant:high", "risks": ["converter"]}}`}
	code, out, errs = core.install(t, "--approve", "--ack-answer-risk")
	want := "answer_risk_forbidden: approving a plugin that writes or converts the answers sent to clients requires plugin:grant:high\n  permission: plugin:grant:high\n  risks: converter\n"
	if code == 0 || out != "" || !strings.Contains(errs, want) || strings.Contains(errs, "approved _acme__codec") {
		t.Fatalf("refused by the core: exit %d, stdout %q\n%s", code, out, errs)
	}
}
