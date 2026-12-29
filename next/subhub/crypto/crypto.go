// Package crypto seals stored secrets, issues Hub tokens and checks proxy addresses.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	KeyKindAdmin   = "admin"
	KeyKindAccount = "account"

	cipherVersionV1    byte = 0x01
	gcmNonceSize            = 12
	tokenRandomBytes        = 24 // 48 hex chars
	displayPrefixChars      = 16
)

var (
	ErrInvalidMasterKey  = errors.New("crypto: master key must be 64-char hex, 32-byte base64, or >= 16 characters")
	ErrInvalidCiphertext = errors.New("crypto: invalid or corrupted ciphertext")
)

// Cipher performs authenticated AES-256-GCM encryption and decryption.
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher builds an AES-256-GCM Cipher from a 64-char hex key, a 32-byte
// base64 key, or a secret passphrase of at least 16 characters (SHA-256).
func NewCipher(rawKey string) (*Cipher, error) {
	key, err := deriveKey(rawKey)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: init aes: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: init gcm: %w", err)
	}
	return &Cipher{aead: aead}, nil
}

func deriveKey(rawKey string) ([]byte, error) {
	trimmed := strings.TrimSpace(rawKey)
	if len(trimmed) == 64 {
		if b, err := hex.DecodeString(trimmed); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if len(trimmed) == 43 || len(trimmed) == 44 {
		for _, enc := range []*base64.Encoding{
			base64.StdEncoding.Strict(),
			base64.RawStdEncoding.Strict(),
			base64.URLEncoding.Strict(),
			base64.RawURLEncoding.Strict(),
		} {
			if b, err := enc.DecodeString(trimmed); err == nil && len(b) == 32 {
				return b, nil
			}
		}
	}
	if len(rawKey) >= 16 {
		sum := sha256.Sum256([]byte(rawKey))
		return sum[:], nil
	}
	return nil, ErrInvalidMasterKey
}

// Encrypt seals plain with AES-256-GCM and aad, returning [version(1B) || nonce(12B) || ciphertext+tag].
func (c *Cipher) Encrypt(plain, aad []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("crypto: nil cipher")
	}
	out := make([]byte, 1+gcmNonceSize, 1+gcmNonceSize+len(plain)+c.aead.Overhead())
	out[0] = cipherVersionV1
	nonce := out[1 : 1+gcmNonceSize]
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("crypto: read random nonce: %w", err)
	}
	return c.aead.Seal(out, nonce, plain, aad), nil
}

// Decrypt opens a buffer produced by Encrypt with the matching aad.
func (c *Cipher) Decrypt(sealed, aad []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("crypto: nil cipher")
	}
	minLen := 1 + gcmNonceSize + c.aead.Overhead()
	if len(sealed) < minLen || sealed[0] != cipherVersionV1 {
		return nil, ErrInvalidCiphertext
	}
	nonce := sealed[1 : 1+gcmNonceSize]
	body := sealed[1+gcmNonceSize:]
	plain, err := c.aead.Open(nil, nonce, body, aad)
	if err != nil {
		return nil, ErrInvalidCiphertext
	}
	if plain == nil {
		plain = []byte{}
	}
	return plain, nil
}

// HashToken returns the lowercase SHA-256 hex digest of raw.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// NormalizeKeyHash returns keyOrHash in lowercase if it is already a 64-character
// ASCII hex SHA-256 digest, or hashes it with SHA-256 otherwise. Empty input returns "".
func NormalizeKeyHash(keyOrHash string) string {
	s := strings.TrimSpace(keyOrHash)
	if s == "" {
		return ""
	}
	if isHex64(s) {
		return strings.ToLower(s)
	}
	return HashToken(s)
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

// FormatKeyPrefix returns a display-safe prefix (first 16 chars + "...") of an API key.
func FormatKeyPrefix(raw string) string {
	if len(raw) <= displayPrefixChars {
		return raw
	}
	return raw[:displayPrefixChars] + "..."
}

// GenerateAPIKey generates a random API key of kind ("admin" or "account") with the matching prefix.
func GenerateAPIKey(prefixes KeyPrefixes, kind string) (raw, displayPrefix, sha256Hex string, err error) {
	var prefix string
	switch kind {
	case KeyKindAdmin:
		prefix = prefixes.Admin
	case KeyKindAccount:
		prefix = prefixes.Account
	default:
		return "", "", "", fmt.Errorf("crypto: unknown API key kind %q", kind)
	}
	if prefix == "" {
		return "", "", "", fmt.Errorf("crypto: no prefix configured for API key kind %q", kind)
	}
	hexPart, err := randomHex(tokenRandomBytes)
	if err != nil {
		return "", "", "", err
	}
	raw = prefix + hexPart
	return raw, FormatKeyPrefix(raw), HashToken(raw), nil
}

// GenerateSessionToken generates an opaque console session token ("<sessionPrefix><48hex>") and its SHA-256 hex hash.
func GenerateSessionToken(sessionPrefix string) (raw, sha256Hex string, err error) {
	if sessionPrefix == "" {
		return "", "", errors.New("crypto: no session token prefix configured")
	}
	hexPart, err := randomHex(tokenRandomBytes)
	if err != nil {
		return "", "", err
	}
	raw = sessionPrefix + hexPart
	return raw, HashToken(raw), nil
}

func randomHex(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", fmt.Errorf("crypto: read random bytes: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ValidateAndMaskProxyURL validates an optional proxy URL (http, https, socks5,
// socks5h with required host and port 1..65535), strips any trailing slash, and
// returns both the normalized URL and a password-free display form (e.g.
// "https://u***@198.104.93.154:8443"). Error messages never echo the input URL.
func ValidateAndMaskProxyURL(raw string) (normalized, masked string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", nil
	}
	u, parseErr := url.Parse(trimmed)
	if parseErr != nil || u.Opaque != "" {
		return "", "", errors.New("invalid proxy URL: malformed / 代理地址无效：格式错误")
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", "", errors.New("invalid proxy URL: scheme must be http, https, socks5, or socks5h / 代理地址无效：协议必须是 http、https、socks5 或 socks5h")
	}

	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 255 || strings.ContainsAny(host, "/?#@ \t") {
		return "", "", errors.New("invalid proxy URL: missing or invalid host / 代理地址无效：主机名缺失或无效")
	}

	portStr := u.Port()
	if portStr == "" {
		return "", "", errors.New("invalid proxy URL: missing port / 代理地址无效：缺少端口")
	}
	port, convErr := strconv.Atoi(portStr)
	if convErr != nil || port < 1 || port > 65535 {
		return "", "", errors.New("invalid proxy URL: port must be 1-65535 / 代理地址无效：端口必须在 1 到 65535 之间")
	}

	if (u.Path != "" && u.Path != "/") || (u.RawPath != "" && u.RawPath != "/") {
		return "", "", errors.New("invalid proxy URL: path is not allowed / 代理地址无效：不能包含路径")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", "", errors.New("invalid proxy URL: query is not allowed / 代理地址无效：不能包含查询参数")
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return "", "", errors.New("invalid proxy URL: fragment is not allowed / 代理地址无效：不能包含 # 片段")
	}

	hostPort := net.JoinHostPort(host, strconv.Itoa(port))
	normURL := url.URL{
		Scheme: scheme,
		Host:   hostPort,
	}

	var maskedUser string
	if u.User != nil {
		username := u.User.Username()
		password, hasPass := u.User.Password()
		if len(username) > 255 || len(password) > 1024 {
			return "", "", errors.New("invalid proxy URL: credentials too long / 代理地址无效：用户名或密码过长")
		}
		if hasPass {
			normURL.User = url.UserPassword(username, password)
		} else if username != "" {
			normURL.User = url.User(username)
		}
		if username != "" {
			r, _ := utf8.DecodeRuneInString(username)
			maskedUser = url.User(string(r)).String() + "***"
		} else if hasPass {
			maskedUser = "***"
		}
	}

	normalized = normURL.String()
	if maskedUser != "" {
		masked = scheme + "://" + maskedUser + "@" + hostPort
	} else {
		masked = scheme + "://" + hostPort
	}
	return normalized, masked, nil
}
