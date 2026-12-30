// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	minDictID         = 32768
	maxDictID         = 2147483647
	maxFamilyKeyBytes = 128
	maxRealmKeyBytes  = 32

	zstdFrameMagic uint32 = 0xFD2FB528
)

// FamilyKey normalizes a check's family key for dictionary grouping (unscoped/All realm).
func FamilyKey(objectType, checkCommand, serviceDesc string) string {
	return FamilyKeyForRealm("", objectType, checkCommand, serviceDesc)
}

// FamilyKeyForRealm normalizes a check's family key, prefixing non-"All" realms with "r:<realm>:"
// so dictionaries remain strictly tenant/realm-isolated.
func FamilyKeyForRealm(realm, objectType, checkCommand, serviceDesc string) string {
	cmd := checkCommand
	if bang := strings.IndexByte(cmd, '!'); bang >= 0 {
		cmd = cmd[:bang]
	}
	cmd = strings.TrimSpace(cmd)
	if sp := strings.IndexAny(cmd, " \t"); sp >= 0 {
		cmd = cmd[:sp]
	}
	cmd = strings.ToLower(baseName(cmd))

	var buf [maxFamilyKeyBytes]byte
	n := 0
	appendTrunc := func(s string) {
		rem := len(buf) - n
		if rem <= 0 {
			return
		}
		if len(s) > rem {
			s = s[:rem]
		}
		n += copy(buf[n:], s)
	}

	normRealm := strings.ToLower(strings.TrimSpace(realm))
	if normRealm != "" && normRealm != "all" {
		normRealm = truncateUTF8Bytes(normRealm, maxRealmKeyBytes)
		appendTrunc("r:")
		appendTrunc(normRealm)
		appendTrunc(":")
	}

	if isGenericWrapper(cmd) {
		normObj := strings.ToLower(strings.TrimSpace(objectType))
		if normObj == "host" {
			appendTrunc("host:")
			appendTrunc(cmd)
		} else {
			normDesc := strings.ToLower(strings.TrimSpace(serviceDesc))
			appendTrunc("svc:")
			appendTrunc(cmd)
			appendTrunc(":")
			appendTrunc(normDesc)
		}
	} else {
		appendTrunc("cmd:")
		appendTrunc(cmd)
	}

	raw := buf[:n]
	if !utf8.Valid(raw) {
		key := strings.ToValidUTF8(string(raw), "")
		return truncateUTF8Bytes(key, maxFamilyKeyBytes)
	}
	if n == maxFamilyKeyBytes {
		return truncateUTF8Bytes(string(raw), maxFamilyKeyBytes)
	}
	return string(raw)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func baseName(s string) string {
	s = strings.TrimSpace(s)
	lastSlash := strings.LastIndexAny(s, `/\`)
	if lastSlash >= 0 {
		return s[lastSlash+1:]
	}
	return s
}

func isGenericWrapper(cmd string) bool {
	if cmd == "" {
		return true
	}
	switch cmd {
	case "sh", "bash", "dash", "zsh", "env", "sudo",
		"python", "python2", "python3", "perl", "ruby",
		"node", "php", "powershell", "pwsh":
		return true
	}
	for _, prefix := range []string{
		"check_nrpe",
		"check_by_ssh",
		"check_ncpa",
		"check_nt",
		"check_wmi",
		"check_snmp",
		"check_multi",
		"check_centreon_",
		"check_nscp",
	} {
		if strings.HasPrefix(cmd, prefix) {
			return true
		}
	}
	return false
}

// DeterministicDictID maps (familyKey, content) into RFC 8878 user dictionary ID range [32768, 2147483647].
func DeterministicDictID(familyKey string, content []byte) int32 {
	return deterministicDictIDWithSalt(familyKey, content, 0)
}

func deterministicDictIDWithSalt(familyKey string, content []byte, salt int) int32 {
	h := sha256.New()
	h.Write([]byte(familyKey))
	h.Write([]byte{0})
	if salt != 0 {
		var sBuf [8]byte
		binary.BigEndian.PutUint64(sBuf[:], uint64(salt))
		h.Write(sBuf[:])
		h.Write([]byte{0})
	}
	h.Write(content)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	span := uint64(maxDictID - minDictID + 1)
	return int32(uint64(minDictID) + uint64(binary.BigEndian.Uint32(sum[:4]))%span)
}

// ValidateZstdFrame verifies in O(1) time that blob begins with a valid RFC 8878 Zstd frame header
// whose embedded dictionary ID matches expectedDictID (0 when standalone).
func ValidateZstdFrame(blob []byte, expectedDictID int32) error {
	if expectedDictID < 0 {
		return fmt.Errorf("%w: negative expected dict_id %d", ErrInvalidFrame, expectedDictID)
	}
	if len(blob) < 6 {
		return fmt.Errorf("%w: truncated frame (%d bytes)", ErrInvalidFrame, len(blob))
	}
	if binary.LittleEndian.Uint32(blob[:4]) != zstdFrameMagic {
		return fmt.Errorf("%w: bad magic", ErrInvalidFrame)
	}
	fhd := blob[4]
	if (fhd & 0x08) != 0 {
		return fmt.Errorf("%w: reserved frame header bit set", ErrInvalidFrame)
	}
	singleSegment := (fhd & 0x20) != 0
	dictIDFlag := fhd & 0x03
	off := 5
	if !singleSegment {
		off++ // Window_Descriptor byte
	}
	var dictIDLen int
	switch dictIDFlag {
	case 0:
		dictIDLen = 0
	case 1:
		dictIDLen = 1
	case 2:
		dictIDLen = 2
	case 3:
		dictIDLen = 4
	}
	if off+dictIDLen >= len(blob) {
		return fmt.Errorf("%w: truncated frame header", ErrInvalidFrame)
	}
	var gotID uint32
	switch dictIDLen {
	case 1:
		gotID = uint32(blob[off])
	case 2:
		gotID = uint32(binary.LittleEndian.Uint16(blob[off : off+2]))
	case 4:
		gotID = binary.LittleEndian.Uint32(blob[off : off+4])
	}
	if gotID != uint32(expectedDictID) {
		return fmt.Errorf("%w: frame dict_id %d != expected %d", ErrInvalidFrame, gotID, expectedDictID)
	}
	return nil
}
