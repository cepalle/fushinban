// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"crypto/aes"
	"crypto/cipher"
	"fmt"
)

// Optional AES/Rijndael-CFB encryption modes aligned with Nagios NSCA numeric IDs.
// Keys are derived by zero-padding or truncating the password to 16/24/32 bytes;
// the IV is the first aes.BlockSize (16) bytes of the connection/packet IV
// using Go stdlib full-block CFB (AES-128/192/256-CFB128).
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

func aesCFBEncrypt(buf, iv []byte, password string, keySize int) error {
	block, err := aes.NewCipher(deriveAESKey(password, keySize))
	if err != nil {
		return err
	}
	ivBlock := make([]byte, aes.BlockSize)
	copy(ivBlock, iv)
	stream := cipher.NewCFBEncrypter(block, ivBlock)
	stream.XORKeyStream(buf, buf)
	return nil
}

func aesCFBDecrypt(buf, iv []byte, password string, keySize int) error {
	block, err := aes.NewCipher(deriveAESKey(password, keySize))
	if err != nil {
		return err
	}
	ivBlock := make([]byte, aes.BlockSize)
	copy(ivBlock, iv)
	stream := cipher.NewCFBDecrypter(block, ivBlock)
	stream.XORKeyStream(buf, buf)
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
		return aesCFBEncrypt(buf, iv, password, ks)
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
		return aesCFBDecrypt(buf, iv, password, ks)
	}
}

func isAESMode(mode int) bool {
	_, ok := aesKeySizeForMode(mode)
	return ok
}
