package account

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/antigravity/internal/hubcfg"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

const credentialsVerifyTimeout = 5 * time.Second

var (
	knownCredentialKeys = []string{
		"account_api_key",
		"remote_account_id",
		"email",
		"plan_type",
		"plan_label",
		"project_id",
		"auth_type",
		"subject_id",
		"token_expires_at",
		"verify_url",
		"appeal_url",
		"refresh_token",
		"access_token",
	}
	optionalStringCredFields = []string{
		"email",
		"plan_type",
		"plan_label",
		"project_id",
		"auth_type",
		"subject_id",
		"token_expires_at",
		"verify_url",
		"appeal_url",
	}
)

// ValidateAndNormalizeCredentials validates submitted account credentials and
// settings, verifies a non-masked account_api_key against antigravity-hub when
// configured, and normalizes local storage down to {"account_api_key",
// "remote_account_id"} and "{}".
func (s *Service) ValidateAndNormalizeCredentials(
	ctx context.Context,
	in *pluginv1.ValidateCredentialsRequest,
) *pluginv1.ValidateCredentialsResponse {
	rawCreds, creds, bad := validateSubmittedCredentials(in)
	if bad != nil {
		return bad
	}
	effRemoteID, verifyBad := s.verifySubmittedAccountKey(ctx, creds)
	if verifyBad != nil {
		return verifyBad
	}
	out := &pluginv1.ValidateCredentialsResponse{}
	if normCreds := buildThinCredentialsJSON(rawCreds, creds.AccountAPIKey, effRemoteID); normCreds != "" {
		out.NormalizedCredentialsJson = normCreds
	}
	trimmedSettings := strings.TrimSpace(in.GetSettingsJson())
	if trimmedSettings != "" && trimmedSettings != "{}" {
		out.NormalizedSettingsJson = "{}"
	}
	return out
}

func validateSubmittedCredentials(
	in *pluginv1.ValidateCredentialsRequest,
) (map[string]any, Credentials, *pluginv1.ValidateCredentialsResponse) {
	typ := in.GetAccountType()
	if !KnownAccountType(typ) {
		return nil, Credentials{}, invalidCredField("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型")
	}
	if bad := validateEmptySettingsObject(in.GetSettingsJson()); bad != nil {
		return nil, Credentials{}, bad
	}
	var rawCreds map[string]any
	rawJSON := cmp.Or(strings.TrimSpace(in.GetCredentialsJson()), "{}")
	if err := json.Unmarshal([]byte(rawJSON), &rawCreds); err != nil || rawCreds == nil {
		return nil, Credentials{}, invalidCredField("account_api_key", "invalid", "credentials must be a JSON object / 凭证必须是 JSON 对象")
	}
	for k := range rawCreds {
		if !slices.Contains(knownCredentialKeys, k) {
			return nil, Credentials{}, invalidCredField(k, "unknown", k+" is not a known credential field / "+k+" 不是可识别的凭证字段")
		}
	}
	ak, bad := checkAccountKeyField(rawCreds)
	if bad != nil {
		return nil, Credentials{}, bad
	}
	if bad := checkOptionalCredStrings(rawCreds); bad != nil {
		return nil, Credentials{}, bad
	}
	remID, bad := checkRemoteAccountIDField(rawCreds)
	if bad != nil {
		return nil, Credentials{}, bad
	}
	creds, _ := ParseCredentials(rawJSON)
	creds.AccountAPIKey = ak
	creds.RemoteAccountID = remID
	return rawCreds, creds, nil
}

func validateEmptySettingsObject(raw string) *pluginv1.ValidateCredentialsResponse {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return invalidCredField("settings", "invalid", "settings must be a JSON object / 账号设置必须是 JSON 对象")
	}
	return nil
}

func checkAccountKeyField(m map[string]any) (string, *pluginv1.ValidateCredentialsResponse) {
	v, present := m["account_api_key"]
	if !present || v == nil {
		return "", invalidCredField("account_api_key", "required", "account_api_key is required: authorize, import a refresh token, or bind an Antigravity Hub key first / 请先完成授权、导入 Refresh Token 或绑定 Antigravity Hub 单号密钥")
	}
	s, ok := v.(string)
	if !ok {
		return "", invalidCredField("account_api_key", "pattern", "account_api_key must be a string / account_api_key 必须是字符串")
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", invalidCredField("account_api_key", "required", "account_api_key is required: authorize, import a refresh token, or bind an Antigravity Hub key first / 请先完成授权、导入 Refresh Token 或绑定 Antigravity Hub 单号密钥")
	}
	if !hubcfg.IsValidSecretToken(s) {
		return "", invalidCredField("account_api_key", "pattern", "account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符")
	}
	return s, nil
}

func checkOptionalCredStrings(m map[string]any) *pluginv1.ValidateCredentialsResponse {
	for _, k := range optionalStringCredFields {
		v, present := m[k]
		if !present || v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return invalidCredField(k, "pattern", k+" must be a string / "+k+" 必须是字符串")
		}
		if !hubcfg.IsValidHeaderValue(strings.TrimSpace(s)) {
			return invalidCredField(k, "pattern", k+" must not contain control characters / "+k+" 不能包含控制字符")
		}
	}
	return nil
}

func checkRemoteAccountIDField(m map[string]any) (int64, *pluginv1.ValidateCredentialsResponse) {
	v, present := m["remote_account_id"]
	if !present || v == nil {
		return 0, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return 0, invalidCredField("remote_account_id", "type", "remote_account_id must be a non-negative integer / remote_account_id 必须是非负整数")
	}
	if bytes.Contains(b, []byte(".")) {
		return 0, invalidCredField("remote_account_id", "type", "remote_account_id must be a non-negative integer / remote_account_id 必须是非负整数")
	}
	n, ok := parseFlexibleNonNegInt64(b)
	if !ok {
		return 0, invalidCredField("remote_account_id", "type", "remote_account_id must be a non-negative integer / remote_account_id 必须是非负整数")
	}
	return n, nil
}

func (s *Service) verifySubmittedAccountKey(
	ctx context.Context,
	creds Credentials,
) (int64, *pluginv1.ValidateCredentialsResponse) {
	effRemoteID := creds.RemoteAccountID
	if s == nil || s.host() == nil {
		return effRemoteID, nil
	}
	hubBase, err := hubcfg.NormalizeBaseURL(s.settings().HubBaseURL)
	acctKey := subhubclient.CleanSecret(creds.AccountAPIKey)
	if err != nil || hubBase == "" || acctKey == "" {
		return effRemoteID, nil
	}
	vctx, cancel := context.WithTimeout(ctx, credentialsVerifyTimeout)
	defer cancel()

	self, vErr := subhubclient.VerifyAccountSelf(vctx, s.host(), hubBase, acctKey)
	if status.Code(vErr) == codes.Unimplemented {
		return effRemoteID, nil
	}
	if vErr != nil {
		return 0, mapSelfVerifyError(vErr, s.settings().HubAPIKey, acctKey)
	}
	if effRemoteID > 0 && self.Owns(effRemoteID) != nil {
		return 0, invalidCredField(
			"remote_account_id",
			"account_mismatch",
			"remote_account_id does not match account_api_key / remote_account_id 与 account_api_key 不匹配",
		)
	}
	return cmp.Or(self.RemoteAccountID, effRemoteID), nil
}

func mapSelfVerifyError(err error, secrets ...string) *pluginv1.ValidateCredentialsResponse {
	var he *subhubclient.HubError
	if errors.As(err, &he) && (he.Status == http.StatusUnauthorized || he.Status == http.StatusForbidden) {
		return invalidCredField(
			"account_api_key",
			"invalid_account_key",
			"Antigravity Hub rejected this account API key / Antigravity Hub 拒绝了该单号密钥: "+subhubclient.RedactSecrets(he.Message, secrets...),
		)
	}
	return invalidCredField("account_api_key", "hub_sync_failed", subhubclient.RedactSecrets(err.Error(), secrets...))
}

func buildThinCredentialsJSON(rawCreds map[string]any, accountAPIKey string, effRemoteID int64) string {
	wantLen := 1
	if effRemoteID > 0 {
		wantLen = 2
	}
	alreadyThin := len(rawCreds) == wantLen && exactStringValue(rawCreds, "account_api_key", accountAPIKey)
	if alreadyThin && effRemoteID > 0 {
		alreadyThin = exactInt64Value(rawCreds, "remote_account_id", effRemoteID)
	}
	if alreadyThin {
		return ""
	}
	thin := map[string]any{"account_api_key": accountAPIKey}
	if effRemoteID > 0 {
		thin["remote_account_id"] = effRemoteID
	}
	b, _ := json.Marshal(thin)
	return string(b)
}

func exactStringValue(m map[string]any, key, want string) bool {
	s, ok := m[key].(string)
	return ok && s == want
}

func exactInt64Value(m map[string]any, key string, want int64) bool {
	f, ok := m[key].(float64)
	return ok && float64(want) == f
}

func invalidCredField(field, code, message string) *pluginv1.ValidateCredentialsResponse {
	return &pluginv1.ValidateCredentialsResponse{
		Errors: []*pluginv1.FieldError{{Field: field, Code: code, Message: message}},
	}
}
