package grokbuild

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/accountform"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/oauthutil"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const (
	keyField      = "account_api_key"
	remoteIDField = "remote_account_id"
	agentIDField  = "agent_id"
	baseURLField  = "base_url"
)

// identityFields name the client an account is used as; empty they follow the
// global settings of grok-hub.
var identityFields = []string{"client_version", "client_identifier", "user_agent"}

// remoteAccountFields are the parameters of an account grok-hub keeps. They
// may be submitted with an account and are passed on, never stored here.
var remoteAccountFields = append([]string{agentIDField, baseURLField}, identityFields...)

// legacyFields are the credentials accounts had before 0.4.0.
var legacyFields = []string{
	"access_token", "refresh_token", "id_token", "expires_at",
	"email", "user_id", "principal_type", "principal_id", "team_id",
}

// accountKey is the grok-hub key of an account for a request the core sends.
func accountKey(acc *pluginv1.Account) (string, error) {
	if !knownType(acc.GetType()) {
		return "", status.Errorf(codes.FailedPrecondition, "account %d: unsupported account type %q", acc.GetId(), acc.GetType())
	}
	creds, _, err := accountform.DecodeAccount(acc)
	if err != nil {
		return "", err
	}
	key := subhubclient.CleanSecret(creds.Str(keyField))
	if key == "" {
		return "", status.Errorf(codes.FailedPrecondition, "account %d has no Grok Hub key; import or authorize it first / 账号没有 Grok Hub 单号密钥，请先导入或重新授权", acc.GetId())
	}
	return key, nil
}

// remoteID is the remote_account_id of o, 0 without one.
func remoteID(o accountform.Object) (int64, bool) {
	switch v := o[remoteIDField].(type) {
	case nil:
		return 0, true
	case json.Number:
		n, err := v.Int64()
		return n, err == nil && n >= 0
	case string:
		if strings.TrimSpace(v) == "" {
			return 0, true
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil && n >= 0
	}
	return 0, false
}

func invalid(field, code, msg string) *pluginv1.ValidateCredentialsResponse {
	return accountform.Invalid(accountform.FieldError(field, code, msg))
}

// ValidateCredentials implements pluginsdk.Platform. An account is stored as
// its grok-hub key and id alone: the key is checked with the hub, and
// parameters the hub keeps are passed on to it. The tokens of an account from
// before 0.4.0 are refused, see bindSubmitted.
func (p *Plugin) ValidateCredentials(ctx context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	if typ := in.GetAccountType(); !knownType(typ) {
		return invalid("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型"), nil
	}
	form, refused := accountform.DecodeForm(in)
	if refused != nil {
		return refused, nil
	}
	fields, refused := submittedFields(form)
	if refused != nil {
		return refused, nil
	}
	id, ok := remoteID(form.Creds)
	if !ok {
		return invalid(remoteIDField, "pattern", "remote_account_id must be a positive integer / remote_account_id 必须是正整数"), nil
	}
	bound, refused := p.bindSubmitted(ctx, form.Creds, id, fields)
	if refused != nil {
		return refused, nil
	}
	form.Creds, form.Settings = bound.object(), accountform.Object{}
	return form.Normalized(), nil
}

// boundAccount is what is stored of an account.
type boundAccount struct {
	AccountAPIKey   string `json:"account_api_key"`
	RemoteAccountID int64  `json:"remote_account_id,omitempty"`
}

func (b boundAccount) object() accountform.Object {
	o := accountform.Object{keyField: b.AccountAPIKey}
	if b.RemoteAccountID > 0 {
		o[remoteIDField] = b.RemoteAccountID
	}
	return o
}

// bindSubmitted settles which account of the hub a submitted form is. It does
// not import the tokens of an older account: a form names neither the account
// nor its proxy, and the hub would use the tokens without it.
func (p *Plugin) bindSubmitted(ctx context.Context, creds accountform.Object, id int64, fields map[string]any) (boundAccount, *pluginv1.ValidateCredentialsResponse) {
	raw := creds.Str(keyField)
	key := subhubclient.CleanSecret(raw)
	b := boundAccount{AccountAPIKey: raw, RemoteAccountID: id}
	legacy := key == "" && raw == "" && subhubclient.CleanSecret(creds.Str("access_token")) != ""
	switch {
	case legacy:
		return b, invalid(keyField, "legacy_import_required", `click "Import to Grok Hub" (or re-authorize) before saving this legacy account so its proxy is preserved / 请先点击“一键导入至 Grok Hub”（或重新授权）再保存旧版账号，以确保保留账号代理`)
	case raw == "":
		return b, invalid(keyField, "required", "authorize the account or enter its Grok Hub key first / 请先完成授权或填写 Grok Hub 单号密钥")
	case key == "" && len(fields) == 0:
		return b, nil // masked: unchanged
	case key == "":
		return b, invalid(keyField, "required", "enter the full key to change the account's settings on Grok Hub / 修改 Grok Hub 上的账号参数时需要完整的单号密钥")
	}
	if code, msg := checkKey(key, HubIdentity.AdminKeyPrefix); msg != "" {
		return b, invalid(keyField, code, "account_api_key "+msg)
	}
	c := p.saved()
	if c.HubBaseURL == "" || p.host() == nil {
		if len(fields) == 0 {
			return b, nil // checked on first use
		}
		return b, invalid(keyField, "hub_not_configured", "enter the Grok Hub address in the plugin settings first / 请先在插件设置中填写 Grok Hub 服务地址")
	}
	return p.verifySubmitted(ctx, c, b, fields)
}

// verifySubmitted checks the key with the hub and passes fields on to it.
func (p *Plugin) verifySubmitted(ctx context.Context, c Connection, b boundAccount, fields map[string]any) (boundAccount, *pluginv1.ValidateCredentialsResponse) {
	self, err := subhubclient.VerifyAccountSelf(ctx, p.host(), c.HubBaseURL, b.AccountAPIKey)
	if err != nil {
		code, msg := describeSelfError(err)
		return b, invalid(keyField, code, msg)
	}
	if b.RemoteAccountID > 0 && self.Owns(b.RemoteAccountID) != nil {
		return b, invalid(remoteIDField, "account_mismatch", "remote_account_id does not belong to account_api_key / remote_account_id 与 account_api_key 不匹配")
	}
	b.RemoteAccountID = self.RemoteAccountID
	if len(fields) == 0 {
		return b, nil
	}
	r, err := subhubclient.SendJSON(ctx, p.host(), subhubclient.Request{
		Method: http.MethodPatch, URL: c.HubBaseURL + subhubclient.HubAccountSelfPath, Bearer: b.AccountAPIKey, Payload: fields,
	})
	if err != nil || !succeeded(r) {
		return b, invalid(keyField, "hub_sync_failed", "cannot save the account's settings on Grok Hub / 无法将账号参数保存到 Grok Hub: "+
			subhubclient.DescribeFailure(HubIdentity, r, err, b.AccountAPIKey))
	}
	return b, nil
}

// describeSelfError tells a rejected key from a hub that did not answer.
func describeSelfError(err error) (code, msg string) {
	var he *subhubclient.HubError
	if errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden) {
		return "invalid_account_key", "Grok Hub rejected the account key; copy a valid gkh_ak_... key from Grok Hub / Grok Hub 拒绝了该单号密钥，请从 Grok Hub 复制有效的 gkh_ak_... 密钥"
	}
	if errors.As(err, &he) {
		return "hub_sync_failed", "Grok Hub did not verify the account key / Grok Hub 未能验证单号密钥: " + he.Message
	}
	return "hub_sync_failed", "cannot verify the account key with Grok Hub / 无法向 Grok Hub 验证单号密钥: " + status.Convert(err).Message()
}

// submittedFields checks a form and returns the parameters of the account
// that belong to grok-hub, as the hub takes them.
func submittedFields(form *accountform.Form) (map[string]any, *pluginv1.ValidateCredentialsResponse) {
	// A Web SSO cookie is used once and never kept.
	delete(form.Creds, "sso_token")
	delete(form.Settings, "sso_token")
	known := slices.Concat([]string{keyField, remoteIDField}, legacyFields, remoteAccountFields)
	if refused := form.Only(known...); refused != nil {
		return nil, refused
	}
	for _, k := range known {
		if k == remoteIDField || k == "expires_at" {
			continue
		}
		v, ok := accountform.Lookup(k, form.Creds, form.Settings)
		if s, isText := v.(string); ok && (!isText || !paramoverride.ValidHeaderValue(s)) {
			return nil, invalid(k, "pattern", k+" must be text without control characters / "+k+" 必须是不含控制字符的字符串")
		}
	}
	if refused := checkExpiresAt(form.Creds["expires_at"]); refused != nil {
		return nil, refused
	}
	fields := map[string]any{}
	for _, k := range remoteAccountFields {
		// Settings first: where they were stored before 0.4.0.
		if v, ok := accountform.Lookup(k, form.Settings, form.Creds); ok {
			fields[k] = strings.TrimSpace(v.(string))
		}
	}
	if field, code, msg := normalizeAccountFields(fields); field != "" {
		return nil, invalid(field, code, msg)
	}
	return fields, nil
}

// normalizeAccountFields checks the parameters of an account and brings them
// into the form grok-hub takes. field is "" when they are fine.
func normalizeAccountFields(fields map[string]any) (field, code, msg string) {
	if id, ok := fields[agentIDField].(string); ok && id == "" {
		delete(fields, agentIDField) // an account always has one
	} else if ok && !isUUID(id) {
		return agentIDField, "pattern", "agent_id must be a valid UUID / agent_id 必须是合法的 UUID"
	} else if ok {
		fields[agentIDField] = strings.ToLower(id)
	}
	if raw, _ := fields[baseURLField].(string); raw != "" {
		base, err := apikey.NormalizeBaseURL(raw)
		if err != nil {
			return baseURLField, "format", "base_url " + err.Error() + " / base_url 格式错误"
		}
		fields[baseURLField] = base
	}
	cleared := 0
	for _, k := range identityFields {
		if v, ok := fields[k]; ok && v == "" {
			cleared++
		}
	}
	if cleared == len(identityFields) {
		fields["clear_client_identity"] = true
	}
	return "", "", ""
}

func checkExpiresAt(raw any) *pluginv1.ValidateCredentialsResponse {
	if n, ok := raw.(json.Number); ok {
		f, err := n.Float64()
		if err == nil && f == 0 {
			return nil
		}
		if err != nil || f < 0 || f >= math.MaxInt64 || math.Trunc(f) != f {
			raw = nil
		}
	} else if raw == nil || raw == "" || raw == "0" {
		return nil
	}
	if _, ok := oauthutil.ParseExpiresAt(raw); !ok {
		return invalid("expires_at", "pattern", "expires_at must be Unix seconds / expires_at 必须是 Unix 秒")
	}
	return nil
}
