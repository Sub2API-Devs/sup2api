package acp

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// TokenSync carries the OAuth credentials synced into .gemini/antigravity-cli/antigravity-oauth-token.
type TokenSync struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	ForceWrite   bool // write the file even if it already holds RefreshToken, to make agy fetch an access token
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

	if inRT != "" && fileRT != "" && fileRT != inRT && rotatedOnDisk(homeDir, inRT) {
		if tok.ForceWrite { // it asks for another access token, never for the retired refresh token
			return inRT, email, writeOAuthTokenDoc(tokPath, inAT, fileRT, email, tok.ExpiresAt)
		}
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

// tokenState is the content of the token file.
type tokenState struct {
	access, refresh, email string
	expiry                 time.Time
}

// readDiskToken reads .gemini/antigravity-cli/antigravity-oauth-token. A missing or broken file reads as empty.
func readDiskToken(homeDir string) tokenState {
	raw, err := os.ReadFile(oauthTokenPath(homeDir))
	var doc acpOAuthFile
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		return tokenState{}
	}
	expiry, _ := time.Parse(time.RFC3339, strings.TrimSpace(doc.Token.Expiry))
	return tokenState{
		access:  strings.TrimSpace(doc.Token.AccessToken),
		refresh: strings.TrimSpace(doc.Token.RefreshToken),
		email:   strings.ToLower(strings.TrimSpace(doc.IDTokenEmail)),
		expiry:  expiry,
	}
}

// rotatedFrom returns the refresh token on disk when it is another one than baseline.
func (t tokenState) rotatedFrom(baseline string) string {
	if t.refresh == strings.TrimSpace(baseline) {
		return ""
	}
	return t.refresh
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
		for range 25 {
			err = os.Rename(tmp.Name(), filePath)
			if err == nil || runtime.GOOS != "windows" {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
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
	if readDiskToken(homeDir).rotatedFrom(refreshToken) != "" {
		_ = writeOAuthTokenDoc(oauthTokenPath(homeDir), "", refreshToken, "", time.Time{})
	}
}
