package web

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 SHA-1 profile; HMAC-SHA1 is the TOTP standard
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// TOTP parameters (RFC 6238 SHA-1 profile): 6 digits, 30-second period,
// ±1 step acceptance window.
const (
	totpDigits    = 6
	totpPeriodSec = 30
	totpWindow    = 1
	totpSecretLen = 20 // 160 bits, the RFC 4226/6238 recommended size
)

// hotpCode renders the HOTP value (RFC 4226) for a counter, zero-padded
// to digits. Dynamic truncation per the RFC.
func hotpCode(secret []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, value%mod)
}

// matchTOTPStep finds the counter step whose code equals the presented
// code at unixSec, searching ±totpWindow steps. Comparison is
// constant-time over the zero-padded renderings.
func matchTOTPStep(secret []byte, unixSec int64, code string) (int64, bool) {
	center := unixSec / totpPeriodSec
	candidate := normalizeCode(code)
	for step := center - totpWindow; step <= center+totpWindow; step++ {
		if step < 0 {
			continue
		}
		want := hotpCode(secret, uint64(step), totpDigits)
		if len(candidate) == len(want) && subtle.ConstantTimeCompare([]byte(candidate), []byte(want)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// normalizeCode strips grouping characters users paste from
// authenticator apps ("123 456", "123-456").
func normalizeCode(code string) string {
	var b strings.Builder
	for _, r := range code {
		if !unicode.IsSpace(r) && r != '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// newTOTPSecret mints a fresh random TOTP secret.
func newTOTPSecret() ([]byte, error) {
	secret := make([]byte, totpSecretLen)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return secret, nil
}

// totpSecretBase32 renders a secret for manual-entry enrollment groups.
func totpSecretBase32(secret []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
}

// parseMFAKey decodes the UPPIES_MFA_ENCRYPTION_KEY setting: base64 of
// exactly 32 bytes. Empty means MFA encryption is not configured.
func parseMFAKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		key, err = base64.RawStdEncoding.DecodeString(raw)
	}
	if err != nil {
		return nil, fmt.Errorf("MFA encryption key is not valid base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("MFA encryption key must decode to 32 bytes, got %d", len(key))
	}
	return key, nil
}

func mfaAAD(userID int64) []byte {
	return []byte("uppies-mfa-v1:" + strconv.FormatInt(userID, 10))
}

// encryptTOTPSecret AES-256-GCM-encrypts a TOTP secret bound to one
// user (AAD), returning base64(nonce|ciphertext). TOTP secrets cannot
// be hashed — verification must generate codes — so at-rest encryption
// with an operator-held key is the control (AUTH-01).
func encryptTOTPSecret(key []byte, userID int64, secret []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, secret, mfaAAD(userID))
	return base64.RawStdEncoding.EncodeToString(append(nonce, sealed...)), nil
}

func decryptTOTPSecret(key []byte, userID int64, encoded string) ([]byte, error) {
	if len(key) == 0 {
		return nil, errors.New("MFA encryption key is not configured")
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, errors.New("MFA secret ciphertext too short")
	}
	return gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], mfaAAD(userID))
}
