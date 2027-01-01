// SPDX-License-Identifier: AGPL-3.0-or-later

// Package cryptobox provides optional AES-256-GCM at-rest encryption for
// sensitive monitoring data stored in PostgreSQL and docstore-backed databases
// (MySQL, MariaDB, MongoDB, Oracle, SQLite).
//
// Security properties:
//   - Plaintext values that resemble envelope prefixes ("enc:v1:", "enc:v2:",
//     "lit:v1:") are escaped with "lit:v1:" when encryption is disabled and
//     encrypted unconditionally when encryption is enabled, so user input can
//     never spoof ciphertext or poison reads (D1).
//   - Every encrypted value carries an Associated Authenticated Data (AAD) tag
//     binding it to its table, row key, and column ("enc:v2:"), preventing
//     cross-row/cross-table ciphertext swapping.
//   - Legacy "enc:v1:" (nil AAD) values remain readable during migration.
//   - Key rotation is supported via FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS.
package cryptobox

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

const (
	// EnvEncryptionKey holds the active 32-byte AES-256 key (64 hex chars or base64).
	EnvEncryptionKey = "FUSHINBAN_DB_ENCRYPTION_KEY"
	// EnvPreviousEncryptionKeys holds comma-separated retired keys kept for decryption during rotation.
	EnvPreviousEncryptionKeys = "FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS"
	// EnvEncryptOutputs optionally enables encryption of live check output messages (default false).
	EnvEncryptOutputs = "FUSHINBAN_DB_ENCRYPT_OUTPUTS"

	// DecryptionPlaceholder replaces unreadable operational fields instead of blocking reads/retention.
	DecryptionPlaceholder = "[decryption error]"

	prefixV1    = "enc:v1:"
	prefixV2    = "enc:v2:"
	literalMark = "lit:v1:"
	keySize     = 32
)

var (
	// Binary envelope header for docstore Doc.Body encryption.
	binaryMagicV2 = []byte("SKEN_ENC_V2\x00")
	// Binary literal escape header for docstore Doc.Body values that begin with magic.
	binaryLitV2 = []byte("SKEN_LIT_V2\x00")

	// ErrInvalidKey is returned when a configured encryption key is not 32 bytes.
	ErrInvalidKey = errors.New("cryptobox: encryption key must decode to 32 bytes")
	// ErrDecryptFailed is returned when no configured key can authenticate and decrypt a value.
	ErrDecryptFailed = errors.New("cryptobox: failed to decrypt value with configured keys")
)

// Box encrypts values with the primary AES-256-GCM key and decrypts with the
// primary key or any configured previous key. A nil *Box acts as an escaping-safe pass-through.
type Box struct {
	primary cipher.AEAD
	readers []cipher.AEAD
}

// ParseKey decodes a 32-byte key from hex (64 chars) or base64 (standard/raw/URL).
func ParseKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, ErrInvalidKey
	}
	if len(s) == keySize*2 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == keySize {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == keySize {
			return b, nil
		}
	}
	return nil, ErrInvalidKey
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != keySize {
		return nil, ErrInvalidKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// New constructs a Box from raw encoded primary and optional previous keys.
// If primaryRaw is empty and previousRaws is empty, it returns (nil, nil).
func New(primaryRaw string, previousRaws ...string) (*Box, error) {
	primaryRaw = strings.TrimSpace(primaryRaw)
	if primaryRaw == "" {
		for _, p := range previousRaws {
			if strings.TrimSpace(p) != "" {
				return nil, fmt.Errorf("%w: primary key required when previous keys are set", ErrInvalidKey)
			}
		}
		return nil, nil
	}
	pk, err := ParseKey(primaryRaw)
	if err != nil {
		return nil, fmt.Errorf("primary key: %w", err)
	}
	primary, err := newAEAD(pk)
	if err != nil {
		return nil, err
	}
	readers := []cipher.AEAD{primary}
	for i, raw := range previousRaws {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		k, err := ParseKey(raw)
		if err != nil {
			return nil, fmt.Errorf("previous key %d: %w", i, err)
		}
		aead, err := newAEAD(k)
		if err != nil {
			return nil, err
		}
		readers = append(readers, aead)
	}
	return &Box{primary: primary, readers: readers}, nil
}

// FromEnv builds a Box from FUSHINBAN_DB_ENCRYPTION_KEY and FUSHINBAN_DB_PREVIOUS_ENCRYPTION_KEYS.
// Returns (nil, nil) when FUSHINBAN_DB_ENCRYPTION_KEY is unset.
func FromEnv() (*Box, error) {
	primary := os.Getenv(EnvEncryptionKey)
	prevRaw := os.Getenv(EnvPreviousEncryptionKeys)
	var prevs []string
	if strings.TrimSpace(prevRaw) != "" {
		prevs = strings.Split(prevRaw, ",")
	}
	return New(primary, prevs...)
}

// EncryptOutputsFromEnv reports whether FUSHINBAN_DB_ENCRYPT_OUTPUTS is enabled (default false).
func EncryptOutputsFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvEncryptOutputs)))
	return v == "true" || v == "1" || v == "yes"
}

// Enabled reports whether encryption is active.
func (b *Box) Enabled() bool {
	return b != nil && b.primary != nil
}

// IsEncrypted reports whether s carries an encrypted envelope prefix ("enc:v1:" or "enc:v2:").
func IsEncrypted(s string) bool {
	return strings.HasPrefix(s, prefixV2) || strings.HasPrefix(s, prefixV1)
}

func needsLiteralEscape(s string) bool {
	return strings.HasPrefix(s, prefixV2) || strings.HasPrefix(s, prefixV1) || strings.HasPrefix(s, literalMark)
}

// Encrypt seals plaintext using AES-256-GCM without AAD. Prefer EncryptWithAAD
// for database columns so ciphertexts are cryptographically bound to their row.
func (b *Box) Encrypt(plaintext string) (string, error) {
	return b.EncryptWithAAD(plaintext, "")
}

// EncryptWithAAD seals plaintext bound to aad (e.g. "comments|c1|content").
// When b is nil (encryption disabled), plaintexts that begin with a reserved
// envelope prefix are escaped with "lit:v1:" so they can never be misread as
// ciphertext. When b is enabled, plaintext is ALWAYS encrypted (even if it
// begins with "enc:v1:" or "enc:v2:").
func (b *Box) EncryptWithAAD(plaintext, aad string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if b == nil || b.primary == nil {
		if needsLiteralEscape(plaintext) {
			return literalMark + plaintext, nil
		}
		return plaintext, nil
	}
	nonce := make([]byte, b.primary.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("cryptobox: generate nonce: %w", err)
	}
	var aadBytes []byte
	if aad != "" {
		aadBytes = []byte(aad)
	}
	sealed := b.primary.Seal(nonce, nonce, []byte(plaintext), aadBytes)
	return prefixV2 + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// Decrypt unseals a string encrypted without AAD (or passes through plaintext/escaped literals).
func (b *Box) Decrypt(value string) (string, error) {
	return b.DecryptWithAAD(value, "")
}

// DecryptWithAAD unseals a string encrypted with EncryptWithAAD(plaintext, aad).
// Escaped literals ("lit:v1:") are unescaped, legacy plaintext rows pass through,
// and legacy "enc:v1:" rows (nil AAD) remain readable.
func (b *Box) DecryptWithAAD(value, aad string) (string, error) {
	if strings.HasPrefix(value, literalMark) {
		return strings.TrimPrefix(value, literalMark), nil
	}
	var (
		encoded  string
		aadBytes []byte
	)
	switch {
	case strings.HasPrefix(value, prefixV2):
		encoded = strings.TrimPrefix(value, prefixV2)
		if aad != "" {
			aadBytes = []byte(aad)
		}
	case strings.HasPrefix(value, prefixV1):
		encoded = strings.TrimPrefix(value, prefixV1)
	default:
		return value, nil
	}
	if b == nil || len(b.readers) == 0 {
		return "", fmt.Errorf("%w: encrypted value found but %s is not configured", ErrDecryptFailed, EnvEncryptionKey)
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("%w: invalid base64 payload", ErrDecryptFailed)
	}
	for _, aead := range b.readers {
		ns := aead.NonceSize()
		if len(raw) < ns+aead.Overhead() {
			continue
		}
		if plain, err := aead.Open(nil, raw[:ns], raw[ns:], aadBytes); err == nil {
			return string(plain), nil
		}
	}
	return "", ErrDecryptFailed
}

// DecryptOrPlaceholder attempts DecryptWithAAD and, on decryption failure, logs
// a warning and returns DecryptionPlaceholder instead of failing the caller so
// operational queries and Scheduler retention loads never stall on a bad row.
func (b *Box) DecryptOrPlaceholder(value, aad string) string {
	plain, err := b.DecryptWithAAD(value, aad)
	if err != nil {
		slog.Warn("database field decryption failed; returning placeholder", "context", aad, "err", err)
		return DecryptionPlaceholder
	}
	return plain
}

// EncryptBytes seals binary payloads (such as docstore Doc.Body) bound to aad.
func (b *Box) EncryptBytes(plain []byte, aad string) ([]byte, error) {
	if len(plain) == 0 {
		return plain, nil
	}
	if b == nil || b.primary == nil {
		if bytes.HasPrefix(plain, binaryMagicV2) || bytes.HasPrefix(plain, binaryLitV2) {
			out := make([]byte, len(binaryLitV2)+len(plain))
			copy(out, binaryLitV2)
			copy(out[len(binaryLitV2):], plain)
			return out, nil
		}
		return plain, nil
	}
	ns := b.primary.NonceSize()
	out := make([]byte, len(binaryMagicV2)+ns, len(binaryMagicV2)+ns+len(plain)+b.primary.Overhead())
	copy(out, binaryMagicV2)
	nonce := out[len(binaryMagicV2):]
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("cryptobox: generate nonce: %w", err)
	}
	var aadBytes []byte
	if aad != "" {
		aadBytes = []byte(aad)
	}
	return b.primary.Seal(out, nonce, plain, aadBytes), nil
}

// DecryptBytes unseals binary payloads sealed with EncryptBytes.
func (b *Box) DecryptBytes(raw []byte, aad string) ([]byte, error) {
	if bytes.HasPrefix(raw, binaryLitV2) {
		out := make([]byte, len(raw)-len(binaryLitV2))
		copy(out, raw[len(binaryLitV2):])
		return out, nil
	}
	if !bytes.HasPrefix(raw, binaryMagicV2) {
		return raw, nil
	}
	if b == nil || len(b.readers) == 0 {
		return nil, fmt.Errorf("%w: encrypted document found but %s is not configured", ErrDecryptFailed, EnvEncryptionKey)
	}
	payload := raw[len(binaryMagicV2):]
	var aadBytes []byte
	if aad != "" {
		aadBytes = []byte(aad)
	}
	for _, aead := range b.readers {
		ns := aead.NonceSize()
		if len(payload) < ns+aead.Overhead() {
			continue
		}
		if plain, err := aead.Open(nil, payload[:ns], payload[ns:], aadBytes); err == nil {
			return plain, nil
		}
	}
	return nil, ErrDecryptFailed
}

// IsCurrentBytes reports whether raw is binary-encrypted with the primary key
// and bound to aad: encrypting it again would change nothing.
func (b *Box) IsCurrentBytes(raw []byte, aad string) bool {
	if !b.Enabled() || !bytes.HasPrefix(raw, binaryMagicV2) {
		return false
	}
	_, err := (&Box{primary: b.primary, readers: b.readers[:1]}).DecryptBytes(raw, aad)
	return err == nil
}

// DecryptWithAADOrLegacy unseals value bound to aad, falling back to legacy
// unbound ("") AAD when value was encrypted before AAD binding was introduced.
// A ciphertext bound to a different non-empty AAD still fails closed.
func (b *Box) DecryptWithAADOrLegacy(value, aad string) (string, error) {
	plain, err := b.DecryptWithAAD(value, aad)
	if err != nil && aad != "" && errors.Is(err, ErrDecryptFailed) && strings.HasPrefix(value, prefixV2) {
		if legacy, lerr := b.DecryptWithAAD(value, ""); lerr == nil {
			return legacy, nil
		}
	}
	return plain, err
}

// IsEncryptedBytes reports whether raw starts with the binary encryption header.
func IsEncryptedBytes(raw []byte) bool {
	return bytes.HasPrefix(raw, binaryMagicV2)
}

type encryptedJSONEnvelope struct {
	Enc string `json:"_enc"`
}

type literalJSONEnvelope struct {
	Lit json.RawMessage `json:"_lit"`
}

// parseSingleKeyJSONObject checks whether raw is a JSON object with exactly one top-level
// key, returning that key and raw value. Non-objects and objects with sibling keys return ok=false.
func parseSingleKeyJSONObject(raw json.RawMessage) (string, json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return "", nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || len(obj) != 1 {
		return "", nil, false
	}
	for k, v := range obj {
		return k, v, true
	}
	return "", nil, false
}

// EncryptJSON wraps a JSONB payload inside {"_enc":"enc:v2:..."} when enabled.
func (b *Box) EncryptJSON(raw json.RawMessage) (json.RawMessage, error) {
	return b.EncryptJSONWithAAD(raw, "")
}

// EncryptJSONWithAAD wraps a JSONB payload inside {"_enc":"enc:v2:..."} bound to aad.
// When encryption is disabled (b == nil), plaintext JSON objects whose exact shape matches
// a reserved sentinel envelope ({"_enc": "enc:v1:..."}, {"_enc": "enc:v2:..."}, {"_enc": "lit:v1:..."},
// or {"_lit": ...}) are escaped inside {"_lit": <raw>} so user input can never spoof ciphertext
// or poison reads (D1).
func (b *Box) EncryptJSONWithAAD(raw json.RawMessage, aad string) (json.RawMessage, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	if b == nil || b.primary == nil {
		if key, val, ok := parseSingleKeyJSONObject(raw); ok {
			if key == "_lit" {
				return json.Marshal(literalJSONEnvelope{Lit: raw})
			}
			if key == "_enc" {
				var s string
				if json.Unmarshal(val, &s) == nil && needsLiteralEscape(s) {
					return json.Marshal(literalJSONEnvelope{Lit: raw})
				}
			}
		}
		return raw, nil
	}
	enc, err := b.EncryptWithAAD(string(raw), aad)
	if err != nil {
		return nil, err
	}
	return json.Marshal(encryptedJSONEnvelope{Enc: enc})
}

// DecryptJSON unwraps {"_enc":"enc:v2:..."} JSONB payloads; plaintext JSON passes through unchanged.
func (b *Box) DecryptJSON(raw json.RawMessage) (json.RawMessage, error) {
	return b.DecryptJSONWithAAD(raw, "")
}

// DecryptJSONWithAAD unwraps an AAD-bound encrypted JSONB payload or an escaped literal
// {"_lit": ...} payload. Only exact single-key {"_enc": "enc:v..."} objects are treated
// as encrypted envelopes; objects with extra sibling keys pass through unchanged as plaintext.
func (b *Box) DecryptJSONWithAAD(raw json.RawMessage, aad string) (json.RawMessage, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	key, val, ok := parseSingleKeyJSONObject(raw)
	if !ok {
		return raw, nil
	}
	if key == "_lit" {
		return val, nil
	}
	if key != "_enc" {
		return raw, nil
	}
	var encStr string
	if err := json.Unmarshal(val, &encStr); err != nil || !IsEncrypted(encStr) {
		return raw, nil //nolint:nilerr // Plaintext JSON that is not an encrypted envelope passes through unchanged.
	}
	plain, err := b.DecryptWithAAD(encStr, aad)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(plain), nil
}

// DecryptJSONWithAADOrLegacy unwraps an AAD-bound JSONB payload, falling back to legacy
// unbound ("") AAD when encrypted before AAD binding was introduced.
func (b *Box) DecryptJSONWithAADOrLegacy(raw json.RawMessage, aad string) (json.RawMessage, error) {
	plain, err := b.DecryptJSONWithAAD(raw, aad)
	if err != nil && aad != "" && errors.Is(err, ErrDecryptFailed) {
		if legacy, lerr := b.DecryptJSONWithAAD(raw, ""); lerr == nil {
			return legacy, nil
		}
	}
	return plain, err
}

// IsCurrent reports whether value is encrypted with the primary key, and bound to aad: encrypting it
// again would change nothing.
func (b *Box) IsCurrent(value, aad string) bool {
	if !b.Enabled() || !strings.HasPrefix(value, prefixV2) {
		return false
	}
	_, err := (&Box{primary: b.primary, readers: b.readers[:1]}).DecryptWithAAD(value, aad)
	return err == nil
}

// IsCurrentJSON is IsCurrent for the payloads that EncryptJSONWithAAD returns.
func (b *Box) IsCurrentJSON(raw json.RawMessage, aad string) bool {
	key, val, ok := parseSingleKeyJSONObject(raw)
	if !ok || key != "_enc" {
		return false
	}
	var encStr string
	return json.Unmarshal(val, &encStr) == nil && b.IsCurrent(encStr, aad)
}
