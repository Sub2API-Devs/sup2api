package acp

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TokenSync carries the OAuth credentials synced into .gemini/antigravity-cli/antigravity-oauth-token.
type TokenSync struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	ForceWrite   bool
}

type acpOAuthFile struct {
	Token struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
		Expiry       string `json:"expiry"`
	} `json:"token"`
	AuthMethod   string `json:"auth_method"`
	IDTokenEmail string `json:"id_token_email,omitempty"`
}

func oauthTokenPath(homeDir string) string {
	return filepath.Join(homeDir, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

// syncedTokenPath holds the digest of the refresh token the Hub last put on disk. A different token in the file
// while the caller still sends that one means agy rotated it, so the file must win over the caller's snapshot.
func syncedTokenPath(homeDir string) string { return filepath.Join(homeDir, "gw", "synced-token") }

func rotatedOnDisk(homeDir, callerRefresh string) bool {
	digest, err := os.ReadFile(syncedTokenPath(homeDir))
	return err == nil && string(digest) == tokenDigest(callerRefresh)
}

func tokenDigest(token string) string {
	sum := sha256.Sum256([]byte("synced-token:" + token))
	return hex.EncodeToString(sum[:])
}

// syncOAuthTokenFile writes the caller's token to disk unless the file already holds it or a rotation of it.
func syncOAuthTokenFile(homeDir string, tok TokenSync) (baselineRefresh, email string, err error) {
	tokPath := oauthTokenPath(homeDir)
	var existing acpOAuthFile
	hasFile := false
	if raw, rErr := os.ReadFile(tokPath); rErr == nil {
		hasFile = json.Unmarshal(raw, &existing) == nil
	}
	fileRT := strings.TrimSpace(existing.Token.RefreshToken)
	fileAT := strings.TrimSpace(existing.Token.AccessToken)
	email = strings.ToLower(strings.TrimSpace(existing.IDTokenEmail))
	inRT := strings.TrimSpace(tok.RefreshToken)
	inAT := strings.TrimSpace(tok.AccessToken)

	if inRT != "" && fileRT != "" && fileRT != inRT && !tok.ForceWrite && rotatedOnDisk(homeDir, inRT) {
		return inRT, email, nil
	}
	needWrite := (inRT != "" && (!hasFile || tok.ForceWrite || fileRT != inRT)) ||
		(inRT == "" && inAT != "" && (!hasFile || tok.ForceWrite || (fileRT == "" && fileAT != inAT)))
	if needWrite {
		if fileRT != inRT {
			email = ""
		}
		if wErr := writeOAuthTokenDoc(tokPath, inAT, inRT, email, tok.ExpiresAt); wErr != nil {
			return "", email, wErr
		}
	}
	if inRT != "" {
		return inRT, email, writeFileAtomic(syncedTokenPath(homeDir), []byte(tokenDigest(inRT)))
	}
	if needWrite {
		return "", email, nil
	}
	return fileRT, email, nil
}

func writeOAuthTokenDoc(tokPath, accessToken, refreshToken, email string, expiresAt time.Time) error {
	exp := "2000-01-01T00:00:00Z"
	if !expiresAt.IsZero() {
		exp = expiresAt.UTC().Format(time.RFC3339)
	}
	var doc acpOAuthFile
	doc.Token.AccessToken = accessToken
	doc.Token.TokenType = "Bearer"
	doc.Token.RefreshToken = refreshToken
	doc.Token.Expiry = exp
	doc.AuthMethod = "consumer"
	doc.IDTokenEmail = email
	return writeJSONAtomic(tokPath, doc)
}

// ReadRotatedRefreshToken reads .gemini/antigravity-cli/antigravity-oauth-token without modifying disk state
// and returns a non-empty token only when the subprocess rotated it away from baselineRT.
func ReadRotatedRefreshToken(homeDir, baselineRT string) string {
	rot, _ := readOAuthTokenState(homeDir, baselineRT)
	return rot
}

func readOAuthTokenState(homeDir, baselineRT string) (rotatedRefresh, email string) {
	if strings.TrimSpace(homeDir) == "" {
		return "", ""
	}
	raw, err := os.ReadFile(oauthTokenPath(homeDir))
	if err != nil {
		return "", ""
	}
	var doc acpOAuthFile
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	fileRT := strings.TrimSpace(doc.Token.RefreshToken)
	if fileRT != "" && fileRT != strings.TrimSpace(baselineRT) {
		rotatedRefresh = fileRT
	}
	email = strings.ToLower(strings.TrimSpace(doc.IDTokenEmail))
	return rotatedRefresh, email
}

func writeJSONAtomic(filePath string, val any) error {
	raw, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filePath, raw)
}

// writeFileAtomic replaces filePath through a private temporary file, so concurrent writers never mix their content.
func writeFileAtomic(filePath string, raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(filePath), ".tmp-*") // created with mode 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(raw)
	err = cmp.Or(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), filePath)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// restoreOAuthToken puts refreshToken back after a process with older credentials may have overwritten it. agy
// fetches a new access token by itself.
func restoreOAuthToken(homeDir, refreshToken string) {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		return
	}
	if changed, _ := readOAuthTokenState(homeDir, refreshToken); changed != "" {
		_ = writeOAuthTokenDoc(oauthTokenPath(homeDir), "", refreshToken, "", time.Time{})
	}
}
