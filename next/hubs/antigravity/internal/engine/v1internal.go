package engine

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/transport"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const gzipMaxBodyBytes = 128 * 1024 * 1024

var (
	reSemver = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

	versionChangelistMap = map[string]string{
		"2.36.0": "1031268331",
		"2.38.0": "1035709027",
		"2.39.0": "1038497264",
		"2.40.0": "1042482837",
		"1.5.28": "1040625269",
		"1.5.30": "1042482837",
		"1.5.31": "1044120412",
		"1.5.32": "1045645575",
		"1.6.0":  "1046865824",
		"1.6.1":  "1048171266",
		"1.6.2":  "1050352594",
		"1.6.3":  "1050865876",
		"1.6.4":  "1051926885",
		"1.6.5":  "1054234221",
	}

	devicePlatforms = [][2]string{
		{"linux", "amd64"},
		{"linux", "amd64"},
		{"linux", "amd64"},
		{"linux", "amd64"},
		{"darwin", "arm64"},
		{"darwin", "arm64"},
		{"darwin", "arm64"},
		{"darwin", "amd64"},
		{"windows", "amd64"},
		{"windows", "amd64"},
	}
)

// BuildUserAgent constructs the deterministic per-account Antigravity User-Agent header.
func BuildUserAgent(accountID int64, persona, version string) string {
	p := "cli"
	fallbackVer := "1.6.0"
	if strings.EqualFold(strings.TrimSpace(persona), "hub") {
		p = "hub"
		fallbackVer = "2.40.0"
	}
	v := strings.TrimSpace(version)
	if !reSemver.MatchString(v) {
		v = fallbackVer
	}
	osType, arch := accountOSArch(accountID)
	cl := cmp.Or(versionChangelistMap[v], versionChangelistMap[fallbackVer], "1046865824")
	extra := ""
	if p == "cli" {
		extra = "; datacollection_opt_in=false"
	}
	return "antigravity/" + p + "/" + v + " (aidev_client; os_type=" + osType + "; arch=" + arch + "; cl=" + cl + extra + ")"
}

func accountOSArch(accountID int64) (string, string) {
	if accountID <= 0 {
		return "linux", "amd64"
	}
	sum := sha256.Sum256([]byte("agy-dev-platform:" + strconv.FormatInt(accountID, 10)))
	idx := int(binary.BigEndian.Uint32(sum[:4]) % uint32(len(devicePlatforms)))
	return devicePlatforms[idx][0], devicePlatforms[idx][1]
}

// v1Envelope is the body of a v1internal generation call, its fields in the order Antigravity writes them.
type v1Envelope struct {
	Project     string         `json:"project"`
	RequestID   string         `json:"requestId"`
	UserAgent   string         `json:"userAgent"`
	RequestType string         `json:"requestType"`
	Model       string         `json:"model"`
	Request     map[string]any `json:"request"`
}

func wrapV1Internal(projectID, model string, innerReq map[string]any) v1Envelope {
	return v1Envelope{
		Project:     projectID,
		RequestID:   "agent/" + uuid.NewString(),
		UserAgent:   "antigravity",
		RequestType: "agent",
		Model:       strings.TrimPrefix(strings.TrimSpace(model), "models/"),
		Request:     innerReq,
	}
}

func (e *Engine) resolveEffectiveProject(accProject string, settings HubSettings) string {
	if p := strings.TrimSpace(accProject); p != "" {
		return p
	}
	if p := strings.TrimSpace(settings.FallbackProjectID); p != "" {
		return p
	}
	return DefaultFallbackProjectID
}

func (e *Engine) ensureAccessToken(ctx context.Context, acc AccountRecord) (string, error) {
	// After a change the stored tokens belong to other credentials than the rest of acc.
	if acc.ID > 0 && e.isCurrent(acc) {
		tok, err := e.refresher.EnsureValid(ctx, acc.ID)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(tok.AccessToken) != "" {
			return tok.AccessToken, nil
		}
	}
	return strings.TrimSpace(acc.Tokens.AccessToken), nil
}

func (e *Engine) doV1InternalWithAuth(
	ctx context.Context,
	acc AccountRecord,
	action string,
	payload any,
	stream bool,
) (*http.Response, error) {
	accessToken, err := e.ensureAccessToken(ctx, acc)
	if err != nil {
		return nil, err
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	resp, sendErr := e.postV1InternalOnce(ctx, acc, accessToken, action, rawBody, stream)
	if sendErr != nil {
		return nil, sendErr
	}
	if resp.StatusCode != http.StatusUnauthorized || acc.ID <= 0 {
		return resp, nil
	}
	_ = resp.Body.Close()
	recovered, recErr := e.recoverTokens(ctx, acc, accessToken)
	if recErr != nil {
		return nil, recErr
	}
	return e.postV1InternalOnce(ctx, acc, recovered.AccessToken, action, rawBody, stream)
}

// recoverTokens refreshes acc after the upstream refused accessToken. It never hands acc the tokens of an account that
// changed meanwhile: they would go out through the former proxy.
func (e *Engine) recoverTokens(ctx context.Context, acc AccountRecord, accessToken string) (hubcore.TokenState, error) {
	if !e.isCurrent(acc) {
		return hubcore.TokenState{}, staleAccountError(acc.ID)
	}
	next, err := e.refresher.Recover(ctx, acc.ID, accessToken)
	if err == nil && !e.isCurrent(acc) {
		err = staleAccountError(acc.ID)
	}
	return next, err
}

func (e *Engine) postV1InternalOnce(
	ctx context.Context,
	acc AccountRecord,
	accessToken, action string,
	rawBody []byte,
	stream bool,
) (*http.Response, error) {
	settings := e.Settings()
	baseURL := strings.TrimRight(cmp.Or(strings.TrimSpace(settings.UpstreamBaseURL), DefaultUpstreamBaseURL), "/")
	targetURL := baseURL + "/v1internal:" + action
	if stream {
		targetURL += "?alt=sse"
	}
	hostKey := extractHostKey(targetURL)
	sendBody, gz := e.maybeGzipBody(rawBody, action, hostKey, settings.GzipRequestMinBytes)

	resp, err := e.sendV1Request(ctx, acc, settings, accessToken, targetURL, sendBody, gz)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnsupportedMediaType && gz {
		_ = resp.Body.Close()
		if hostKey != "" {
			e.gzipDisabledHosts.Store(hostKey, true)
		}
		return e.sendV1Request(ctx, acc, settings, accessToken, targetURL, rawBody, false)
	}
	return resp, nil
}

func (e *Engine) sendV1Request(
	ctx context.Context,
	acc AccountRecord,
	settings HubSettings,
	accessToken, targetURL string,
	body []byte,
	compressed bool,
) (*http.Response, error) {
	hdrs := map[string]string{
		"Content-Type":    "application/json",
		"Authorization":   "Bearer " + accessToken,
		"User-Agent":      BuildUserAgent(acc.ID, settings.ClientPersona, settings.ClientVersion),
		"Accept-Encoding": "gzip",
	}
	if compressed {
		hdrs["Content-Encoding"] = "gzip"
	}
	return e.transport.Do(ctx, transport.Request{
		AccountID:    acc.ID,
		ProxyURL:     acc.ProxyURL,
		RequireProxy: settings.RequireProxy,
		Profile:      settings.UTLSProfile,
		PreferHTTP2:  settings.UTLSHTTP2,
		Method:       http.MethodPost,
		URL:          targetURL,
		Headers:      hdrs,
		Body:         body,
	})
}

func (e *Engine) maybeGzipBody(rawBody []byte, action, hostKey string, minBytes int) ([]byte, bool) {
	if minBytes <= 0 || len(rawBody) < minBytes || len(rawBody) > gzipMaxBodyBytes {
		return rawBody, false
	}
	if action != "generateContent" && action != "streamGenerateContent" {
		return rawBody, false
	}
	if hostKey != "" {
		if _, disabled := e.gzipDisabledHosts.Load(hostKey); disabled {
			return rawBody, false
		}
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, wErr := gw.Write(rawBody)
	cErr := gw.Close()
	if wErr != nil || cErr != nil {
		return rawBody, false
	}
	maxAllowed := len(rawBody) - max(1, len(rawBody)>>4)
	if buf.Len() > maxAllowed {
		return rawBody, false
	}
	return buf.Bytes(), true
}

func extractHostKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}
