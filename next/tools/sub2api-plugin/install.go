package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Environment of install: the access key the core is called with, and the
// password that answers a step-up when the key's user has no second factor.
// Neither is a flag: a flag shows in the process list.
const (
	envAccessKey = "SUB2API_ACCESS_KEY"
	envPassword  = "SUB2API_PASSWORD"
)

// replaceableSide is the one side of a protocol an administrator may give
// to another provider (design #25 §D.3): the key of a choice is
// "<protocol>/inbound", the CLI writes it "<protocol>:inbound".
const replaceableSide = "inbound"

// converterChoices are the answers an install carries for the converters
// the version declares (design #25 §H.4): the fields of the consent the
// core reads them from.
type converterChoices struct {
	ConverterChoices map[string]string `json:"converter_choices,omitempty"`
	ConfirmBuiltin   bool              `json:"confirm_builtin,omitempty"`
}

// parseConverterChoices reads --replace-converter (<protocol>:inbound, any
// number) and --confirm-builtin.
func parseConverterChoices(replace []string, confirmBuiltin bool) (converterChoices, error) {
	c := converterChoices{ConfirmBuiltin: confirmBuiltin}
	for _, r := range replace {
		protocol, side, ok := strings.Cut(r, ":")
		if !ok || protocol == "" || side != replaceableSide {
			return c, fmt.Errorf("--replace-converter %q: want <protocol>:%s", r, replaceableSide)
		}
		if c.ConverterChoices == nil {
			c.ConverterChoices = map[string]string{}
		}
		c.ConverterChoices[protocol+"/"+side] = "replace"
	}
	if confirmBuiltin && len(replace) == 0 {
		return c, errors.New("--confirm-builtin confirms a --replace-converter of a built-in protocol; none is given")
	}
	return c, nil
}

// approvalOnly refuses a flag that only says how to approve (given names
// the ones passed) when --approve is not: a review alone would leave it
// unsaid, and the operator believing the permission granted or the risk
// acknowledged.
func approvalOnly(approve bool, given ...string) error {
	if approve || len(given) == 0 {
		return nil
	}
	verb := "says"
	if len(given) > 1 {
		verb = "say"
	}
	return fmt.Errorf("%s %s how to approve the install; without --approve nothing is installed", strings.Join(given, " and "), verb)
}

// packageReview is what install reads of the core's review of a package.
type packageReview struct {
	PluginKey       string `json:"plugin_key"`
	Version         string `json:"version"`
	Trust           string `json:"trust"`
	SignatureStatus string `json:"signature_status"`
	PackageSHA256   string `json:"package_sha256"`
	HostPermissions []struct {
		ID       string         `json:"id"`
		Risk     string         `json:"risk"`
		Scope    map[string]any `json:"scope"`
		Optional bool           `json:"optional"`
		// Revoked: an administrator revoked it; only --grant restores it.
		Revoked bool `json:"revoked"`
	} `json:"host_permissions"`
	Converters []struct {
		Protocol        string `json:"protocol"`
		Side            string `json:"side"`
		Builtin         bool   `json:"builtin"`
		CurrentProvider string `json:"current_provider"`
	} `json:"converters"`
	Risks []struct {
		Code  string `json:"code"`
		Level string `json:"level"`
		// New: the version this one replaces does not have the risk.
		New     bool   `json:"new"`
		Message string `json:"message"`
	} `json:"risks"`
	Warnings []converterWarning `json:"warnings"`
}

// converterWarning is a converter of the version that is not in effect, or
// an answer the core did not take (converter_duplicate,
// builtin_replace_unconfirmed).
type converterWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// grant approves one host permission with the scope the version asks for.
type grant struct {
	Permission string         `json:"permission"`
	Scope      map[string]any `json:"scope,omitempty"`
}

// installConsent is multipart field "consent" of POST /plugins/upload
// (CONTRACTS §5.7): the host permissions of the review granted as asked
// (a revoked one only when --grant names it, as the console leaves it
// unticked), the converter answers and the package the review was made on.
type installConsent struct {
	Grants []grant  `json:"grants"`
	Denied []string `json:"denied"`
	converterChoices
	PackageSHA256 string `json:"package_sha256"`
}

// riskHigh is the level of a risk whose approval is acknowledged apart.
const riskHigh = "high"

// newHighRisks are the codes of the risks of level high the replaced
// version does not have: the core's rule for what approving takes
// plugin:grant:high for (CONTRACTS §148.4).
func (r *packageReview) newHighRisks() []string {
	var out []string
	for _, k := range r.Risks {
		if k.New && k.Level == riskHigh {
			out = append(out, k.Code)
		}
	}
	return out
}

// consent is the approval of the review: restore names the revoked host
// permissions to grant again (--grant), ackAnswerRisk acknowledges the new
// high risks (--ack-answer-risk). What the core would refuse, or the
// console would not let through, is an error here, before the install.
func (r *packageReview) consent(c converterChoices, restore []string, ackAnswerRisk bool) (installConsent, error) {
	out := installConsent{Grants: []grant{}, Denied: []string{}, converterChoices: c, PackageSHA256: r.PackageSHA256}
	if risks := r.newHighRisks(); len(risks) > 0 && !ackAnswerRisk {
		return out, fmt.Errorf("the version brings a high risk (%s): approving it takes --ack-answer-risk, and an access key with plugin:grant:high", strings.Join(risks, ", "))
	}
	asked := map[string]bool{}
	for _, p := range r.HostPermissions {
		asked[p.ID] = true
		switch {
		case !p.Revoked || slices.Contains(restore, p.ID):
			out.Grants = append(out.Grants, grant{Permission: p.ID, Scope: p.Scope})
		case p.Optional:
			out.Denied = append(out.Denied, p.ID)
		default:
			return out, fmt.Errorf("host permission %s is required and was revoked: grant it again with --grant %s", p.ID, p.ID)
		}
	}
	for _, id := range restore {
		if !asked[id] {
			return out, fmt.Errorf("--grant %s: the version asks for no such host permission", id)
		}
	}
	return out, nil
}

// print writes what approving the package grants and what its converters
// meet, for the operator to read before --approve.
func (r *packageReview) print(w io.Writer) {
	fmt.Fprintf(w, "%s %s (trust %s, sha256 %s)\n", r.PluginKey, r.Version, r.Trust, r.PackageSHA256)
	for _, p := range r.HostPermissions {
		note := ""
		if p.Revoked {
			note = "; revoked: granted again only with --grant " + p.ID
		}
		fmt.Fprintf(w, "  host permission %s (%s%s)\n", p.ID, p.Risk, note)
	}
	for _, c := range r.Converters {
		provider, note := "nobody", ""
		if c.CurrentProvider != "" {
			provider = c.CurrentProvider
		}
		if c.Builtin {
			note = "; built-in: replacing it takes --confirm-builtin"
		}
		fmt.Fprintf(w, "  converter %s:%s (now provided by %s%s)\n", c.Protocol, c.Side, provider, note)
	}
	for _, k := range r.Risks {
		level := k.Level
		if k.New && k.Level == riskHigh {
			level += ", new: approving takes --ack-answer-risk"
		}
		fmt.Fprintf(w, "  risk %s (%s): %s\n", k.Code, level, k.Message)
	}
}

func printConverterWarnings(w io.Writer, warnings []converterWarning) {
	for _, cw := range warnings {
		fmt.Fprintf(w, "warning: %s: %s\n", cw.Code, cw.Message)
	}
}

// cmdInstall has a core review a package and, with --approve, installs it
// with the operator's consent, as the console's review page gives it: the
// host permissions the version asks for (a revoked one only with --grant),
// the answers for its converters (--replace-converter, --confirm-builtin)
// and, for a new high risk, its acknowledgement (--ack-answer-risk). The
// version is approved, not enabled: enabling or upgrading to it is a
// rollout of its own.
func cmdInstall(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("install", stderr)
	server := fs.String("server", "", "base URL of the core, e.g. https://console.example.com")
	approve := fs.Bool("approve", false, "install with consent to the host permissions the review lists, except the revoked ones (without it: print the review only)")
	var restore multiFlag
	fs.Var(&restore, "grant", "<host permission>: grant again a permission an administrator revoked; repeatable")
	ackAnswerRisk := fs.Bool("ack-answer-risk", false, "acknowledge the new high risks of the review (the plugin writes or converts the answers clients receive); the access key needs plugin:grant:high")
	var replace multiFlag
	fs.Var(&replace, "replace-converter", "<protocol>:inbound: let the plugin's converter take over the inbound side of the protocol; repeatable")
	confirmBuiltin := fs.Bool("confirm-builtin", false, "confirm replacing the converter of a built-in protocol (otherwise the core keeps its own and warns)")
	verifyCode := fs.String("verify-code", "", "two-factor code answering the step-up verification of the install (without a second factor: the password in "+envPassword+")")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *server == "" {
		return errors.New("usage: install --server <url> [--approve] [--grant <host permission>]... [--ack-answer-risk] [--replace-converter <protocol>:inbound]... [--confirm-builtin] [--verify-code <code>] <file.s2plugin>")
	}
	choices, err := parseConverterChoices(replace, *confirmBuiltin)
	if err != nil {
		return err
	}
	var approving []string
	if len(restore) > 0 {
		approving = append(approving, "--grant")
	}
	if *ackAnswerRisk {
		approving = append(approving, "--ack-answer-risk")
	}
	if err := approvalOnly(*approve, approving...); err != nil {
		return err
	}
	api := &coreAPI{base: strings.TrimRight(*server, "/") + "/api/v1", key: os.Getenv(envAccessKey), code: *verifyCode, password: os.Getenv(envPassword)}
	if api.key == "" {
		return errors.New(envAccessKey + " is not set: a super administrator access key with plugin:install and plugin:grant:critical")
	}
	data, err := os.ReadFile(pos[0])
	if err != nil {
		return err
	}
	file := packageUpload{name: filepath.Base(pos[0]), data: data}

	var review packageReview
	if err := api.upload("/plugins/review-upload", file, nil, &review); err != nil {
		return err
	}
	review.print(stderr)
	if !*approve {
		printConverterWarnings(stderr, review.Warnings)
		fmt.Fprintln(stderr, "not installed: pass --approve to install it with these host permissions")
		return nil
	}
	approval, err := review.consent(choices, restore, *ackAnswerRisk)
	if err != nil {
		return err
	}
	consent, err := json.Marshal(approval)
	if err != nil {
		return err
	}
	var res struct {
		Warnings []converterWarning `json:"warnings"`
	}
	if err := api.upload("/plugins/upload", file, consent, &res); err != nil {
		return err
	}
	printConverterWarnings(stderr, res.Warnings)
	fmt.Fprintf(stderr, "approved %s %s: enable the plugin, or upgrade to this version, on the plugins page\n", review.PluginKey, review.Version)
	fmt.Fprintln(stdout, review.PluginKey, review.Version)
	return nil
}

// coreAPI calls a core's console API with an access key.
type coreAPI struct {
	base, key      string
	code, password string // the answers to a step-up verification
}

// packageUpload is multipart field "file".
type packageUpload struct {
	name string
	data []byte
}

// apiError is the error body of the console API (CONTRACTS §4).
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details struct {
		Scope   string `json:"scope"`
		Context string `json:"context"`
		// Permission the caller lacks, and what it is needed for: the
		// risks (answer_risk_forbidden) or the host permissions to grant
		// (permission_denied).
		Permission      string   `json:"permission"`
		Risks           []string `json:"risks"`
		HostPermissions []string `json:"host_permissions"`
		Fields          []struct {
			Field   string `json:"field"`
			Message string `json:"message"`
		} `json:"fields"`
	} `json:"details"`
}

func (e *apiError) Error() string {
	msg := e.Code + ": " + e.Message
	if e.Details.Permission != "" {
		msg += "\n  permission: " + e.Details.Permission
	}
	if len(e.Details.Risks) > 0 {
		msg += "\n  risks: " + strings.Join(e.Details.Risks, ", ")
	}
	if len(e.Details.HostPermissions) > 0 {
		msg += "\n  host_permissions: " + strings.Join(e.Details.HostPermissions, ", ")
	}
	for _, f := range e.Details.Fields {
		msg += "\n  " + f.Field + ": " + f.Message
	}
	return msg
}

// upload posts the package, with consent as multipart field "consent" when
// there is one, and decodes the data of the answer into out. A step-up
// refusal (CONTRACTS §80.2) is answered once and the request sent again
// with the proof.
func (a *coreAPI) upload(path string, file packageUpload, consent []byte, out any) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", file.name)
	if err != nil {
		return err
	}
	if _, err := part.Write(file.data); err != nil {
		return err
	}
	if consent != nil {
		if err := form.WriteField("consent", string(consent)); err != nil {
			return err
		}
	}
	if err := form.Close(); err != nil {
		return err
	}
	send := func(proof string) error {
		return a.do(path, form.FormDataContentType(), body.Bytes(), proof, out)
	}
	err = send("")
	var refused *apiError
	if !errors.As(err, &refused) || refused.Code != "verification_required" {
		return err
	}
	proof, err := a.verify(refused)
	if err != nil {
		return err
	}
	return send(proof)
}

// verify answers the step-up refusal with the two-factor code or, without
// one, the password, and returns the proof.
func (a *coreAPI) verify(refused *apiError) (string, error) {
	in := map[string]string{"scope": refused.Details.Scope, "context": refused.Details.Context}
	switch {
	case a.code != "":
		in["method"], in["code"] = "totp", a.code
	case a.password != "":
		in["method"], in["password"] = "password", a.password
	default:
		return "", fmt.Errorf("%w\n  answer the verification with --verify-code <two-factor code> or the password in %s", refused, envPassword)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	var out struct {
		Proof string `json:"proof"`
	}
	if err := a.do("/me/verify", "application/json", body, "", &out); err != nil {
		return "", fmt.Errorf("step-up verification: %w", err)
	}
	return out.Proof, nil
}

// do posts body and decodes {"data": ...} into out, or returns the
// *apiError of {"error": ...}.
func (a *coreAPI) do(path, contentType string, body []byte, proof string, out any) error {
	req, err := http.NewRequest(http.MethodPost, a.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	req.Header.Set("Content-Type", contentType)
	if proof != "" {
		req.Header.Set("X-Verify-Proof", proof)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Error *apiError       `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("POST %s: %s: not the console API's answer", path, resp.Status)
	}
	if envelope.Error != nil {
		return envelope.Error
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s: %s", path, resp.Status)
	}
	return json.Unmarshal(envelope.Data, out)
}
