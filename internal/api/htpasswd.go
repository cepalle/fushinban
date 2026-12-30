// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/md5"  // #nosec G501 -- legacy Apache $apr1$ htpasswd verification compatibility only
	"crypto/sha1" // #nosec G505 -- legacy Apache {SHA} htpasswd verification compatibility only
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	maxHTPasswdBytes         = 4 << 20 // 4 MiB hard cap on htpasswd file size
	maxHTPasswdPasswordBytes = 1024    // hard cap for non-bcrypt ($apr1$/{SHA}) password input
	apr1Magic                = "$apr1$"
	shaPrefix                = "{SHA}"
	htpasswdAuthSource       = "htpasswd"
)

var apr1ITOA64 = []byte("./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")

type htpasswdFile struct {
	path   string
	logger *slog.Logger

	mu      sync.Mutex
	loaded  bool
	modTime time.Time
	size    int64
	entries map[string]string
}

func newHTPasswdFile(path string, logger *slog.Logger) *htpasswdFile {
	if logger == nil {
		logger = slog.Default()
	}
	return &htpasswdFile{
		path:   strings.TrimSpace(path),
		logger: logger,
	}
}

// Verify checks username and password against the configured htpasswd file.
// It lazily reloads the file when mtime or size changes, runs a dummy bcrypt
// comparison when the user is missing or the stored hash is unsupported to
// reduce user-existence timing leaks, and fails closed on read/parse errors.
func (h *htpasswdFile) Verify(username, password string) bool {
	if h == nil {
		return false
	}
	username = strings.TrimSpace(username)
	if username == "" {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(truncateBcryptInput(password))) //nolint:errcheck // intentional constant-time dummy compare
		return false
	}

	hash, ok := h.lookup(username)
	if !ok {
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(truncateBcryptInput(password))) //nolint:errcheck // intentional constant-time dummy compare
		return false
	}
	return verifyHTPasswdHash(hash, password, h.logger, username)
}

func truncateBcryptInput(password string) string {
	if len(password) > maxPasswordBytes {
		return password[:maxPasswordBytes]
	}
	return password
}

func (h *htpasswdFile) lookup(username string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if err := h.reloadIfChangedLocked(); err != nil {
		h.entries = nil
		h.loaded = false
		h.modTime = time.Time{}
		h.size = 0
		h.logger.Warn("htpasswd file unavailable; denying htpasswd login (fail-closed)", "path", h.path, "err", err)
		return "", false
	}
	hash, ok := h.entries[username]
	return hash, ok
}

func (h *htpasswdFile) reloadIfChangedLocked() error {
	info, err := os.Stat(h.path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("htpasswd path is not a regular file")
	}
	if info.Size() > maxHTPasswdBytes {
		return errors.New("htpasswd file exceeds 4 MiB limit")
	}
	if h.loaded && info.ModTime().Equal(h.modTime) && info.Size() == h.size {
		return nil
	}

	f, err := os.Open(h.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	// Bound actual bytes read to protect against concurrent file growth after stat.
	data, err := io.ReadAll(io.LimitReader(f, maxHTPasswdBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > maxHTPasswdBytes {
		return errors.New("htpasswd file exceeds 4 MiB limit")
	}

	entries := parseHTPasswd(string(data), h.path, h.logger)
	h.entries = entries
	h.modTime = info.ModTime()
	h.size = info.Size()
	h.loaded = true
	return nil
}

func parseHTPasswd(content, path string, logger *slog.Logger) map[string]string {
	entries := make(map[string]string)
	lines := strings.Split(content, "\n")
	for i, raw := range lines {
		lineNo := i + 1
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		user, hash, ok := strings.Cut(line, ":")
		user = strings.TrimSpace(user)
		hash = strings.TrimSpace(hash)
		if !ok || user == "" || hash == "" {
			logger.Warn("htpasswd: malformed entry ignored", "path", path, "line", lineNo)
			continue
		}
		if !isSupportedHTPasswdHash(hash) {
			logger.Warn("htpasswd: unsupported or insecure hash format rejected (only bcrypt $2a$/$2b$/$2y$, $apr1$, and {SHA} are allowed)",
				"path", path,
				"line", lineNo,
				"username", user,
			)
			// Fail closed if a later entry for the same user uses an unsupported format.
			delete(entries, user)
			continue
		}
		entries[user] = hash
	}
	return entries
}

func isSupportedHTPasswdHash(hash string) bool {
	return strings.HasPrefix(hash, "$2a$") ||
		strings.HasPrefix(hash, "$2b$") ||
		strings.HasPrefix(hash, "$2y$") ||
		strings.HasPrefix(hash, apr1Magic) ||
		strings.HasPrefix(hash, shaPrefix)
}

func verifyHTPasswdHash(hash, password string, logger *slog.Logger, username string) bool {
	switch {
	case strings.HasPrefix(hash, "$2a$"), strings.HasPrefix(hash, "$2b$"), strings.HasPrefix(hash, "$2y$"):
		if len(password) > maxPasswordBytes {
			return false
		}
		norm := hash
		if strings.HasPrefix(hash, "$2y$") {
			norm = "$2a$" + hash[4:]
		}
		return bcrypt.CompareHashAndPassword([]byte(norm), []byte(password)) == nil

	case strings.HasPrefix(hash, apr1Magic):
		if len(password) > maxHTPasswdPasswordBytes {
			return false
		}
		rest := hash[len(apr1Magic):]
		salt, _, ok := strings.Cut(rest, "$")
		if !ok || len(salt) > 8 {
			logger.Warn("htpasswd: malformed $apr1$ hash rejected", "username", username)
			_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(truncateBcryptInput(password))) //nolint:errcheck // timing guard
			return false
		}
		computed := apr1Crypt(password, salt)
		return subtle.ConstantTimeCompare([]byte(computed), []byte(hash)) == 1

	case strings.HasPrefix(hash, shaPrefix):
		if len(password) > maxHTPasswdPasswordBytes {
			return false
		}
		encoded := hash[len(shaPrefix):]
		expected, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(expected) != sha1.Size {
			logger.Warn("htpasswd: malformed {SHA} hash rejected", "username", username)
			_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(truncateBcryptInput(password))) //nolint:errcheck // timing guard
			return false
		}
		sum := sha1.Sum([]byte(password)) // #nosec G401 -- verifying legacy Apache {SHA} htpasswd entry
		return subtle.ConstantTimeCompare(sum[:], expected) == 1

	default:
		logger.Warn("htpasswd: unsupported or insecure hash format rejected", "username", username)
		_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(truncateBcryptInput(password))) //nolint:errcheck // timing guard
		return false
	}
}

func apr1To64(dst []byte, v uint32, n int) []byte {
	for i := 0; i < n; i++ {
		dst = append(dst, apr1ITOA64[v&0x3f])
		v >>= 6
	}
	return dst
}

// apr1Crypt implements Apache's $apr1$ MD5-based password hash algorithm
// (apr_md5_encode) using only Go's standard library.
func apr1Crypt(password, salt string) string {
	if len(salt) > 8 {
		salt = salt[:8]
	}
	pw := []byte(password)
	sb := []byte(salt)
	magic := []byte(apr1Magic)

	alt := md5.New() // #nosec G401 -- Apache $apr1$ compatibility
	alt.Write(pw)
	alt.Write(sb)
	alt.Write(pw)
	final := alt.Sum(nil)

	ctx := md5.New() // #nosec G401 -- Apache $apr1$ compatibility
	ctx.Write(pw)
	ctx.Write(magic)
	ctx.Write(sb)

	for pl := len(pw); pl > 0; pl -= 16 {
		if pl > 16 {
			ctx.Write(final[:16])
		} else {
			ctx.Write(final[:pl])
		}
	}

	var first byte
	if len(pw) > 0 {
		first = pw[0]
	}
	for i := len(pw); i != 0; i >>= 1 {
		if i&1 != 0 {
			ctx.Write([]byte{0})
		} else {
			ctx.Write([]byte{first})
		}
	}

	final = ctx.Sum(nil)

	for i := 0; i < 1000; i++ {
		ctx1 := md5.New() // #nosec G401 -- Apache $apr1$ compatibility
		if i&1 != 0 {
			ctx1.Write(pw)
		} else {
			ctx1.Write(final[:16])
		}
		if i%3 != 0 {
			ctx1.Write(sb)
		}
		if i%7 != 0 {
			ctx1.Write(pw)
		}
		if i&1 != 0 {
			ctx1.Write(final[:16])
		} else {
			ctx1.Write(pw)
		}
		final = ctx1.Sum(final[:0])
	}

	encoded := make([]byte, 0, 22)
	encoded = apr1To64(encoded, uint32(final[0])<<16|uint32(final[6])<<8|uint32(final[12]), 4)
	encoded = apr1To64(encoded, uint32(final[1])<<16|uint32(final[7])<<8|uint32(final[13]), 4)
	encoded = apr1To64(encoded, uint32(final[2])<<16|uint32(final[8])<<8|uint32(final[14]), 4)
	encoded = apr1To64(encoded, uint32(final[3])<<16|uint32(final[9])<<8|uint32(final[15]), 4)
	encoded = apr1To64(encoded, uint32(final[4])<<16|uint32(final[10])<<8|uint32(final[5]), 4)
	encoded = apr1To64(encoded, uint32(final[11]), 2)

	return apr1Magic + salt + "$" + string(encoded)
}
