// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"crypto/aes"
	"fmt"
)

// Optional Rijndael/AES-CFB8 encryption modes aligned with Nagios NSCA numeric IDs.
// Keys are derived by zero-padding or truncating the password to 16/24/32 bytes;
// the IV is the first aes.BlockSize (16) bytes of the connection/packet IV.
//
// Compatibility note:
//   - EncryptRijndael128 (14) uses AES-128-CFB8 (16-byte block), matching Nagios
//     send_nsca / libmcrypt rijndael-128 in cfb mode bit-for-bit.
//   - EncryptRijndael192 (15) and EncryptRijndael256 (16) use stdlib AES-192-CFB8
//     and AES-256-CFB8 (16-byte AES block). Legacy libmcrypt rijndael-192/256
//     used non-AES 24-byte/32-byte block sizes. Prefer TLS >= 1.2 for production.
const (
	EncryptRijndael128 = 14
	EncryptRijndael192 = 15
	EncryptRijndael256 = 16
)

func aesKeySizeForMode(mode int) (int, bool) {
	switch mode {
	case EncryptRijndael128:
		return 16, true
	case EncryptRijndael192:
		return 24, true
	case EncryptRijndael256:
		return 32, true
	default:
		return 0, false
	}
}

func deriveAESKey(password string, keySize int) []byte {
	key := make([]byte, keySize)
	copy(key, password)
	return key
}

// aesCFB8Encrypt encrypts buf in place using 8-bit shift CFB (CFB8), matching
// libmcrypt's cfb mode used by Nagios send_nsca.
func aesCFB8Encrypt(buf, iv []byte, password string, keySize int) error {
	block, err := aes.NewCipher(deriveAESKey(password, keySize))
	if err != nil {
		return err
	}
	var state [aes.BlockSize]byte
	var tmp [aes.BlockSize]byte
	copy(state[:], iv)
	for i := range buf {
		block.Encrypt(tmp[:], state[:])
		c := buf[i] ^ tmp[0]
		buf[i] = c
		copy(state[:], state[1:])
		state[aes.BlockSize-1] = c
	}
	return nil
}

// aesCFB8Decrypt decrypts buf in place using 8-bit shift CFB (CFB8), matching
// libmcrypt's cfb mode used by Nagios send_nsca.
func aesCFB8Decrypt(buf, iv []byte, password string, keySize int) error {
	block, err := aes.NewCipher(deriveAESKey(password, keySize))
	if err != nil {
		return err
	}
	var state [aes.BlockSize]byte
	var tmp [aes.BlockSize]byte
	copy(state[:], iv)
	for i := range buf {
		block.Encrypt(tmp[:], state[:])
		c := buf[i]
		buf[i] = c ^ tmp[0]
		copy(state[:], state[1:])
		state[aes.BlockSize-1] = c
	}
	return nil
}

func encryptPacketBytes(mode int, buf, iv []byte, password string) error {
	switch mode {
	case EncryptNone:
		return nil
	case EncryptXOR:
		xorCrypt(buf, iv, password)
		return nil
	default:
		ks, ok := aesKeySizeForMode(mode)
		if !ok {
			return fmt.Errorf("%w: %d", ErrUnsupportedEncryption, mode)
		}
		return aesCFB8Encrypt(buf, iv, password, ks)
	}
}

func decryptPacketBytes(mode int, buf, iv []byte, password string) error {
	switch mode {
	case EncryptNone:
		return nil
	case EncryptXOR:
		xorCrypt(buf, iv, password)
		return nil
	default:
		ks, ok := aesKeySizeForMode(mode)
		if !ok {
			return fmt.Errorf("%w: %d", ErrUnsupportedEncryption, mode)
		}
		return aesCFB8Decrypt(buf, iv, password, ks)
	}
}

func isAESMode(mode int) bool {
	_, ok := aesKeySizeForMode(mode)
	return ok
}
