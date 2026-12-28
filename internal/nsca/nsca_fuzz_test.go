// SPDX-License-Identifier: AGPL-3.0-or-later

package nsca

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"testing"
	"time"
)

func FuzzParseNSCAPacket(f *testing.F) {
	baseIV := make([]byte, IVSize)
	for i := range baseIV {
		baseIV[i] = byte((i*31 + 7) & 0xff)
	}
	now := time.Unix(1700000000, 0).UTC()

	// Seed 1: Valid 720-byte EncryptNone host packet.
	if rawHost, err := MarshalDataPacket(Packet{
		HostName:     "web-01",
		ReturnCode:   0,
		PluginOutput: "PING OK - rta 1.2ms | rta=1.2ms;100;500;0",
		Timestamp:    now,
	}); err == nil {
		f.Add(rawHost[:], baseIV, "", uint8(EncryptNone))
	}

	// Seed 2: Valid 720-byte EncryptNone service packet.
	if rawSvc, err := MarshalDataPacket(Packet{
		HostName:     "db-01",
		ServiceDesc:  "PostgreSQL",
		ReturnCode:   2,
		PluginOutput: "CRITICAL - 198/200 connections | conn=198;150;180;0;200",
		Timestamp:    now,
	}); err == nil {
		f.Add(rawSvc[:], baseIV, "", uint8(EncryptNone))

		// Seed 3: Valid 720-byte EncryptXOR packet (pktIdx=0).
		xor0 := rawSvc
		xorCrypt(xor0[:], baseIV, "nsca-secret")
		f.Add(xor0[:], baseIV, "nsca-secret", uint8(EncryptXOR))

		// Seed 4: Valid 720-byte EncryptXOR packet with derived IV (pktIdx=1).
		xor1 := rawSvc
		iv1 := derivePacketIV(baseIV, 1)
		xorCrypt(xor1[:], iv1[:], "nsca-secret")
		f.Add(xor1[:], baseIV, "nsca-secret", uint8((1<<1)|EncryptXOR))

		// Seed 5: Corrupted CRC32 packet.
		badCRC := rawSvc
		badCRC[4] ^= 0xff
		f.Add(badCRC[:], baseIV, "", uint8(EncryptNone))

		// Seed 6: Wrong version (v2) with valid CRC32.
		badVer := rawSvc
		binary.BigEndian.PutUint16(badVer[0:2], 2)
		binary.BigEndian.PutUint32(badVer[4:8], 0)
		binary.BigEndian.PutUint32(badVer[4:8], crc32.ChecksumIEEE(badVer[:]))
		f.Add(badVer[:], baseIV, "", uint8(EncryptNone))

		// Seed 7: Out-of-range return code with valid CRC32.
		badRC := rawSvc
		binary.BigEndian.PutUint16(badRC[12:14], 99)
		binary.BigEndian.PutUint32(badRC[4:8], 0)
		binary.BigEndian.PutUint32(badRC[4:8], crc32.ChecksumIEEE(badRC[:]))
		f.Add(badRC[:], baseIV, "", uint8(EncryptNone))
	}

	// Seed 8: Non-NUL-terminated buffers & Windows-1252 / invalid UTF-8 bytes.
	nonNul := make([]byte, DataPacketSize)
	binary.BigEndian.PutUint16(nonNul[0:2], PacketVersion3)
	binary.BigEndian.PutUint32(nonNul[8:12], uint32(now.Unix()))
	binary.BigEndian.PutUint16(nonNul[12:14], 1)
	for i := 14; i < 718; i++ {
		nonNul[i] = 0xE9 // Windows-1252 'é' without NUL terminator
	}
	binary.BigEndian.PutUint32(nonNul[4:8], crc32.ChecksumIEEE(nonNul))
	f.Add(nonNul, baseIV, "", uint8(EncryptNone))

	// Seed 9: Truncated, 132B init, 136B short, and 4216B NSCA-2.9 packets.
	f.Add([]byte{}, []byte{}, "", uint8(EncryptNone))
	f.Add(make([]byte, 14), baseIV[:16], "pw", uint8(EncryptXOR))
	f.Add(make([]byte, InitPacketSize), baseIV, "", uint8(EncryptNone))
	pkt136 := make([]byte, 136)
	binary.BigEndian.PutUint16(pkt136[0:2], PacketVersion3)
	copy(pkt136[14:], "short-host\x00")
	f.Add(pkt136, baseIV, "pw", uint8(EncryptXOR))

	pkt4216 := make([]byte, 4216)
	binary.BigEndian.PutUint16(pkt4216[0:2], PacketVersion3)
	binary.BigEndian.PutUint32(pkt4216[8:12], uint32(now.Unix()))
	copy(pkt4216[14:], "large-host\x00")
	copy(pkt4216[206:], "OK - oversized NSCA 2.9 buffer payload")
	f.Add(pkt4216, baseIV, "long-pass", uint8(EncryptXOR))

	f.Fuzz(func(t *testing.T, data, iv []byte, password string, mode uint8) {
		if len(data) > 8192 || len(iv) > 512 || len(password) > 256 {
			return
		}

		encMode := int(mode & 1)
		pktIdx := uint64(mode >> 1)
		_ = validateEncryption(int(mode))
		_ = readNullTerminated(data)

		pktIV := derivePacketIV(iv, pktIdx)

		buf := append([]byte(nil), data...)
		if encMode == EncryptXOR {
			xorCrypt(buf, pktIV[:], password)
			// Verify XOR cipher involution property.
			roundtrip := append([]byte(nil), buf...)
			xorCrypt(roundtrip, pktIV[:], password)
			if !bytes.Equal(roundtrip, data) {
				t.Fatalf("xorCrypt involution failed (len=%d)", len(data))
			}
		}

		// 1. Parse raw/decrypted bytes copied into fixed 720-byte NSCA v3 wire struct.
		var raw [DataPacketSize]byte
		copy(raw[:], buf)
		if pkt, err := UnmarshalDataPacket(raw); err == nil {
			checkValidNSCAPacket(t, pkt)
		}

		// 2. Also exercise post-CRC decoding paths with a valid recomputed CRC32 so
		// coverage-guided fuzzing reaches version, return-code, NUL-string, and textenc logic.
		crcFixed := raw
		binary.BigEndian.PutUint32(crcFixed[4:8], 0)
		binary.BigEndian.PutUint32(crcFixed[4:8], crc32.ChecksumIEEE(crcFixed[:]))
		if pkt, err := UnmarshalDataPacket(crcFixed); err == nil {
			checkValidNSCAPacket(t, pkt)
		}
	})
}

func checkValidNSCAPacket(t *testing.T, pkt Packet) {
	t.Helper()
	if pkt.HostName == "" {
		t.Fatalf("UnmarshalDataPacket returned empty HostName without error")
	}
	if pkt.ReturnCode < 0 || pkt.ReturnCode > 3 {
		t.Fatalf("UnmarshalDataPacket returned out-of-range ReturnCode %d", pkt.ReturnCode)
	}
	if _, err := MarshalDataPacket(pkt); err != nil {
		t.Fatalf("MarshalDataPacket failed for decoded packet %+v: %v", pkt, err)
	}
}
