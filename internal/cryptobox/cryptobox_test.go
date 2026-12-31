// SPDX-License-Identifier: AGPL-3.0-or-later

package cryptobox

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
)

func testKeyHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func TestEncryptDecryptRoundTripRotationAndAAD(t *testing.T) {
	oldHex := testKeyHex(t)
	newRaw := make([]byte, 32)
	if _, err := rand.Read(newRaw); err != nil {
		t.Fatal(err)
	}
	newB64 := base64.StdEncoding.EncodeToString(newRaw)

	oldBox, err := New(oldHex)
	if err != nil {
		t.Fatalf("New(oldHex): %v", err)
	}
	if !oldBox.Enabled() {
		t.Fatal("expected enabled box")
	}

	ct, err := oldBox.EncryptWithAAD("sensitive monitoring output", "comments|c1|content")
	if err != nil {
		t.Fatalf("EncryptWithAAD: %v", err)
	}
	if !IsEncrypted(ct) {
		t.Fatalf("expected enc:v2: prefix, got %q", ct)
	}
	if ct == "sensitive monitoring output" {
		t.Fatal("ciphertext must differ from plaintext")
	}

	// Row-swap protection: wrong AAD MUST fail authentication!
	if _, err := oldBox.DecryptWithAAD(ct, "comments|c2|content"); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed on AAD mismatch (row swap), got %v", err)
	}

	// Nonce randomness: encrypting same text twice yields distinct ciphertexts.
	ctOther, err := oldBox.EncryptWithAAD("sensitive monitoring output", "comments|c1|content")
	if err != nil || ctOther == ct {
		t.Fatal("expected distinct nonces across encryptions")
	}

	// Rotate to new key with oldHex as previous.
	rotated, err := New(newB64, oldHex)
	if err != nil {
		t.Fatalf("New(rotated): %v", err)
	}
	plain, err := rotated.DecryptWithAAD(ct, "comments|c1|content")
	if err != nil || plain != "sensitive monitoring output" {
		t.Fatalf("Decrypt with rotated key: plain=%q err=%v", plain, err)
	}

	// Legacy plaintext passes through.
	legacy, err := rotated.DecryptWithAAD("plain legacy row", "comments|c1|content")
	if err != nil || legacy != "plain legacy row" {
		t.Fatalf("legacy plaintext decrypt: %q err=%v", legacy, err)
	}

	// Wrong key fails closed; DecryptOrPlaceholder returns placeholder instead of failing.
	wrong, err := New(testKeyHex(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong.DecryptWithAAD(ct, "comments|c1|content"); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected ErrDecryptFailed, got %v", err)
	}
	if got := wrong.DecryptOrPlaceholder(ct, "comments|c1|content"); got != DecryptionPlaceholder {
		t.Fatalf("DecryptOrPlaceholder = %q, want %q", got, DecryptionPlaceholder)
	}
}

// TestDefectD1_LiteralPrefixNeverPoisonsReads proves that user input starting
// with "enc:v1:", "enc:v2:", or "lit:v1:" round-trips safely BOTH with and without a key.
func TestDefectD1_LiteralPrefixNeverPoisonsReads(t *testing.T) {
	inputs := []string{
		"enc:v1:hello",
		"enc:v2:fake-payload",
		"lit:v1:enc:v1:nested",
	}

	// Without key: escaped with lit:v1: and restored cleanly.
	var nilBox *Box
	for _, in := range inputs {
		stored, err := nilBox.EncryptWithAAD(in, "comments|c1|content")
		if err != nil {
			t.Fatalf("nilBox.Encrypt(%q): %v", in, err)
		}
		if IsEncrypted(stored) {
			t.Fatalf("stored literal %q must not look like ciphertext: %q", in, stored)
		}
		out, err := nilBox.DecryptWithAAD(stored, "comments|c1|content")
		if err != nil || out != in {
			t.Fatalf("nilBox roundtrip(%q): got %q err=%v", in, out, err)
		}
	}

	// With key: encrypted unconditionally and restored cleanly.
	box, err := New(testKeyHex(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range inputs {
		stored, err := box.EncryptWithAAD(in, "comments|c1|content")
		if err != nil {
			t.Fatalf("box.Encrypt(%q): %v", in, err)
		}
		if stored == in {
			t.Fatalf("input %q was stored unencrypted when key is active", in)
		}
		out, err := box.DecryptWithAAD(stored, "comments|c1|content")
		if err != nil || out != in {
			t.Fatalf("box roundtrip(%q): got %q err=%v", in, out, err)
		}
	}
}

func TestBinaryAndJSONEnvelopes(t *testing.T) {
	box, err := New(testKeyHex(t))
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"secret":"hunter2"}`)
	enc, err := box.EncryptBytes(raw, "docstore|canonical_config|a.cfg")
	if err != nil {
		t.Fatalf("EncryptBytes: %v", err)
	}
	if !IsEncryptedBytes(enc) || bytes.Contains(enc, []byte("hunter2")) {
		t.Fatal("expected binary encrypted payload hiding plaintext")
	}
	dec, err := box.DecryptBytes(enc, "docstore|canonical_config|a.cfg")
	if err != nil || !bytes.Equal(dec, raw) {
		t.Fatalf("DecryptBytes: %q err=%v", dec, err)
	}
	if _, err := box.DecryptBytes(enc, "docstore|canonical_config|b.cfg"); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("expected AAD mismatch error on binary doc swap, got %v", err)
	}

	// JSON envelope with AAD.
	src := json.RawMessage(`{"host":"db-01","reason":"maintenance"}`)
	encJ, err := box.EncryptJSONWithAAD(src, "audit_log|1|details")
	if err != nil {
		t.Fatalf("EncryptJSONWithAAD: %v", err)
	}
	decJ, err := box.DecryptJSONWithAAD(encJ, "audit_log|1|details")
	if err != nil || string(decJ) != string(src) {
		t.Fatalf("DecryptJSONWithAAD mismatch: got %s err=%v", decJ, err)
	}
}

func TestInvalidKeysRejected(t *testing.T) {
	if _, err := New("too-short"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("expected ErrInvalidKey, got %v", err)
	}
	if _, err := New("", testKeyHex(t)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("expected ErrInvalidKey for missing primary, got %v", err)
	}
	b, err := New("")
	if err != nil || b != nil {
		t.Fatalf("empty key should disable box: box=%v err=%v", b, err)
	}
}
