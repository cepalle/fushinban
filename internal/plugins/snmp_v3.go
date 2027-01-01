// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des" // #nosec G502 -- RFC 3414 SNMPv3 DES-CBC privacy protocol compatibility
	"crypto/hmac"
	"crypto/md5" // #nosec G501 -- RFC 3414 SNMPv3 HMAC-MD5-96 authentication compatibility
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- RFC 3414 SNMPv3 HMAC-SHA-96 authentication compatibility
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/wire/ber"
)

const (
	snmpVersion3        = 3
	snmpUSMSecurityMod  = 3
	snmpMaxMessageSize  = 65507
	snmpPDUReport       = 0xA8
	snmpFlagAuth        = 0x01
	snmpFlagPriv        = 0x02
	snmpFlagReportable  = 0x04
	snmpKeyExpandTarget = 1048576 // 1 MiB per RFC 3414 section A.2
)

var snmpV3SaltCounter atomic.Uint64

type snmpV3Config struct {
	User            string
	SecLevel        string // noAuthNoPriv | authNoPriv | authPriv
	AuthProto       string // MD5 | SHA | SHA256
	AuthPass        string
	PrivProto       string // AES | DES
	PrivPass        string
	AuthEngineID    []byte // optional authoritative engineID binding for SNMPv3 trap users (-e)
	ContextEngineID []byte
	ContextName     string
	// traps is set to read notifications, which nothing asked for, in place of answers.
	traps *TrapDecoder
}

type snmpUSMParams struct {
	EngineID    []byte
	EngineBoots int64
	EngineTime  int64
	UserName    string
	AuthParams  []byte
	PrivParams  []byte
}

type snmpV3Packet struct {
	MsgID           int64
	MsgMaxSize      int64
	MsgFlags        byte
	SecurityModel   int64
	USM             snmpUSMParams
	ContextEngineID []byte
	ContextName     string
	PDUTag          byte
	RequestID       int64
	ErrorStatus     int64
	ErrorIndex      int64
	VarBinds        []snmpVarBind
}

func (c snmpV3Config) validate() error {
	if strings.TrimSpace(c.User) == "" {
		return errors.New("SNMPv3 requires -U <username>")
	}
	switch c.SecLevel {
	case "noAuthNoPriv":
		return nil
	case "authNoPriv":
		if _, _, err := snmpAuthHashSpec(c.AuthProto); err != nil {
			return err
		}
		if c.AuthPass == "" {
			return errors.New("SNMPv3 authNoPriv requires -A <auth_passphrase>")
		}
		return nil
	case "authPriv":
		if _, _, err := snmpAuthHashSpec(c.AuthProto); err != nil {
			return err
		}
		if c.AuthPass == "" {
			return errors.New("SNMPv3 authPriv requires -A <auth_passphrase>")
		}
		if c.PrivProto != "AES" && c.PrivProto != "DES" {
			return fmt.Errorf("unsupported SNMPv3 privacy protocol %q (supported: AES, DES)", c.PrivProto)
		}
		if c.PrivPass == "" {
			return errors.New("SNMPv3 authPriv requires -X <priv_passphrase>")
		}
		return nil
	default:
		return fmt.Errorf("unsupported SNMPv3 security level %q (supported: noAuthNoPriv, authNoPriv, authPriv)", c.SecLevel)
	}
}

func normalizeSNMPv3AuthProto(raw string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", "SHA", "SHA1", "SHA-1":
		return "SHA", nil
	case "MD5":
		return "MD5", nil
	case "SHA256", "SHA-256":
		return "SHA256", nil
	default:
		return "", fmt.Errorf("unsupported SNMPv3 auth protocol %q (supported: MD5, SHA, SHA256)", raw)
	}
}

func normalizeSNMPv3PrivProto(raw string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", "AES", "AES128", "AES-128":
		return "AES", nil
	case "DES":
		return "DES", nil
	default:
		return "", fmt.Errorf("unsupported SNMPv3 privacy protocol %q (supported: AES, DES)", raw)
	}
}

func normalizeSNMPv3SecLevel(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "noauthnopriv", "":
		return "noAuthNoPriv", nil
	case "authnopriv":
		return "authNoPriv", nil
	case "authpriv":
		return "authPriv", nil
	default:
		return "", fmt.Errorf("unsupported SNMPv3 security level %q (supported: noAuthNoPriv, authNoPriv, authPriv)", raw)
	}
}

func parseHexEngineID(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	s = strings.TrimPrefix(s, "0x")
	s = strings.TrimPrefix(s, "0X")
	s = strings.ReplaceAll(s, ":", "")
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("invalid contextEngineID hex %q: %w", raw, err)
	}
	return b, nil
}

// snmpAuthHashSpec returns the hash constructor and truncated MAC length for USM auth.
// MD5/SHA1 use 12 bytes (RFC 3414); SHA256 uses 16 bytes (128-bit truncation).
func snmpAuthHashSpec(proto string) (func() hash.Hash, int, error) {
	switch strings.ToUpper(proto) {
	case "MD5":
		return md5.New, 12, nil // #nosec G401 -- RFC 3414 SNMPv3 HMAC-MD5-96
	case "SHA", "SHA1":
		return sha1.New, 12, nil // #nosec G401 -- RFC 3414 SNMPv3 HMAC-SHA-96
	case "SHA256":
		return sha256.New, 16, nil
	default:
		return nil, 0, fmt.Errorf("unsupported SNMPv3 auth protocol %q", proto)
	}
}

// snmpPasswordToKey derives Ku per RFC 3414 section A.2 / RFC 7860.
func snmpPasswordToKey(password string, newHash func() hash.Hash) []byte {
	h := newHash()
	pw := []byte(password)
	if len(pw) == 0 {
		return h.Sum(nil)
	}
	var buf [64]byte
	pwIdx := 0
	for count := 0; count < snmpKeyExpandTarget; count += len(buf) {
		for i := range buf {
			buf[i] = pw[pwIdx]
			pwIdx++
			if pwIdx == len(pw) {
				pwIdx = 0
			}
		}
		h.Write(buf[:])
	}
	return h.Sum(nil)
}

// snmpLocalizeKey derives Kul = H(Ku || engineID || Ku) per RFC 3414 section A.2.
func snmpLocalizeKey(ku, engineID []byte, newHash func() hash.Hash) []byte {
	h := newHash()
	h.Write(ku)
	h.Write(engineID)
	h.Write(ku)
	return h.Sum(nil)
}

func snmpDeriveLocalizedKey(password string, engineID []byte, authProto string) ([]byte, int, error) {
	newHash, macLen, err := snmpAuthHashSpec(authProto)
	if err != nil {
		return nil, 0, err
	}
	ku := snmpPasswordToKey(password, newHash)
	return snmpLocalizeKey(ku, engineID, newHash), macLen, nil
}

func snmpNextSalt(engineBoots int64) []byte {
	var salt [8]byte
	cnt := snmpV3SaltCounter.Add(1)
	if engineBoots == 0 {
		if _, err := rand.Read(salt[:]); err == nil {
			return salt[:]
		}
	}
	binary.BigEndian.PutUint32(salt[0:4], uint32(engineBoots))
	binary.BigEndian.PutUint32(salt[4:8], uint32(cnt))
	return salt[:]
}

func snmpEncryptScopedPDU(proto string, privKul []byte, engineBoots, engineTime int64, plain []byte) (cipherText, privParams []byte, err error) {
	switch proto {
	case "AES":
		if len(privKul) < 16 {
			return nil, nil, errors.New("localized privacy key too short for AES-128")
		}
		block, err := aes.NewCipher(privKul[:16])
		if err != nil {
			return nil, nil, err
		}
		var salt [8]byte
		if _, err := rand.Read(salt[:]); err != nil {
			binary.BigEndian.PutUint64(salt[:], snmpV3SaltCounter.Add(1))
		}
		iv := make([]byte, aes.BlockSize)
		binary.BigEndian.PutUint32(iv[0:4], uint32(engineBoots))
		binary.BigEndian.PutUint32(iv[4:8], uint32(engineTime))
		copy(iv[8:16], salt[:])
		out := make([]byte, len(plain))
		cipher.NewCFBEncrypter(block, iv).XORKeyStream(out, plain) //nolint:staticcheck,gosec // RFC 3826 mandates AES-CFB128; the IV carries a fresh salt
		return out, salt[:], nil
	case "DES":
		if len(privKul) < 16 {
			return nil, nil, errors.New("localized privacy key too short for DES")
		}
		block, err := des.NewCipher(privKul[:8]) // #nosec G405 G407 -- RFC 3414 mandates DES-CBC for SNMPv3 usmDESPrivProtocol
		if err != nil {
			return nil, nil, err
		}
		preIV := privKul[8:16]
		salt := snmpNextSalt(engineBoots)
		iv := make([]byte, des.BlockSize)
		for i := range iv {
			iv[i] = preIV[i] ^ salt[i]
		}
		padLen := (des.BlockSize - (len(plain) % des.BlockSize)) % des.BlockSize
		padded := make([]byte, len(plain)+padLen)
		copy(padded, plain)
		out := make([]byte, len(padded))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
		return out, salt, nil
	default:
		return nil, nil, fmt.Errorf("unsupported privacy protocol %q", proto)
	}
}

func snmpDecryptScopedPDU(proto string, privKul []byte, engineBoots, engineTime int64, privParams, cipherText []byte) ([]byte, error) {
	switch proto {
	case "AES":
		if len(privKul) < 16 {
			return nil, errors.New("localized privacy key too short for AES-128")
		}
		if len(privParams) != 8 {
			return nil, fmt.Errorf("invalid AES msgPrivacyParameters length %d", len(privParams))
		}
		block, err := aes.NewCipher(privKul[:16])
		if err != nil {
			return nil, err
		}
		iv := make([]byte, aes.BlockSize)
		binary.BigEndian.PutUint32(iv[0:4], uint32(engineBoots))
		binary.BigEndian.PutUint32(iv[4:8], uint32(engineTime))
		copy(iv[8:16], privParams)
		out := make([]byte, len(cipherText))
		cipher.NewCFBDecrypter(block, iv).XORKeyStream(out, cipherText) //nolint:staticcheck // RFC 3826 mandates AES-CFB128
		return out, nil
	case "DES":
		if len(privKul) < 16 {
			return nil, errors.New("localized privacy key too short for DES")
		}
		if len(privParams) != 8 {
			return nil, fmt.Errorf("invalid DES msgPrivacyParameters length %d", len(privParams))
		}
		if len(cipherText) == 0 || len(cipherText)%des.BlockSize != 0 {
			return nil, fmt.Errorf("invalid DES ciphertext length %d", len(cipherText))
		}
		block, err := des.NewCipher(privKul[:8]) // #nosec G405 G407 -- RFC 3414 mandates DES-CBC for SNMPv3 usmDESPrivProtocol
		if err != nil {
			return nil, err
		}
		preIV := privKul[8:16]
		iv := make([]byte, des.BlockSize)
		for i := range iv {
			iv[i] = preIV[i] ^ privParams[i]
		}
		out := make([]byte, len(cipherText))
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, cipherText)
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported privacy protocol %q", proto)
	}
}

func encodeScopedPDU(ctxEngineID []byte, ctxName string, pduTag byte, reqID int32, errStatus, errIndex int64, oid string, valTLV []byte) ([]byte, error) {
	var oids []string
	if oid != "" {
		oids = []string{oid}
	}
	return encodeScopedPDUMulti(ctxEngineID, ctxName, pduTag, reqID, errStatus, errIndex, oids, valTLV)
}

func encodeScopedPDUMulti(ctxEngineID []byte, ctxName string, pduTag byte, reqID int32, errStatus, errIndex int64, oids []string, valTLV []byte) ([]byte, error) {
	var vbItems []byte
	for _, oid := range oids {
		oidTLV, err := ber.EncodeOID(oid)
		if err != nil {
			return nil, err
		}
		v := valTLV
		if v == nil {
			v = ber.EncodeTLV(ber.TagNull, nil)
		}
		varBind := ber.EncodeTLV(ber.TagSequence, append(oidTLV, v...))
		vbItems = append(vbItems, varBind...)
	}
	vbList := ber.EncodeTLV(ber.TagSequence, vbItems)
	var pduBody []byte
	pduBody = append(pduBody, ber.EncodeInt(int64(reqID))...)
	pduBody = append(pduBody, ber.EncodeInt(errStatus)...)
	pduBody = append(pduBody, ber.EncodeInt(errIndex)...)
	pduBody = append(pduBody, vbList...)
	pdu := ber.EncodeTLV(pduTag, pduBody)

	var spBody []byte
	spBody = append(spBody, ber.EncodeTLV(ber.TagOctetString, ctxEngineID)...)
	spBody = append(spBody, ber.EncodeTLV(ber.TagOctetString, []byte(ctxName))...)
	spBody = append(spBody, pdu...)
	return ber.EncodeTLV(ber.TagSequence, spBody), nil
}

func encodeUSMSecurityParams(u snmpUSMParams) []byte {
	var body []byte
	body = append(body, ber.EncodeTLV(ber.TagOctetString, u.EngineID)...)
	body = append(body, ber.EncodeInt(u.EngineBoots)...)
	body = append(body, ber.EncodeInt(u.EngineTime)...)
	body = append(body, ber.EncodeTLV(ber.TagOctetString, []byte(u.UserName))...)
	body = append(body, ber.EncodeTLV(ber.TagOctetString, u.AuthParams)...)
	body = append(body, ber.EncodeTLV(ber.TagOctetString, u.PrivParams)...)
	return ber.EncodeTLV(ber.TagSequence, body)
}

func encodeSNMPv3Raw(msgID int32, flags byte, usm snmpUSMParams, msgData []byte) []byte {
	var gBody []byte
	gBody = append(gBody, ber.EncodeInt(int64(msgID))...)
	gBody = append(gBody, ber.EncodeInt(snmpMaxMessageSize)...)
	gBody = append(gBody, ber.EncodeTLV(ber.TagOctetString, []byte{flags})...)
	gBody = append(gBody, ber.EncodeInt(snmpUSMSecurityMod)...)
	global := ber.EncodeTLV(ber.TagSequence, gBody)

	secParams := ber.EncodeTLV(ber.TagOctetString, encodeUSMSecurityParams(usm))

	var msgBody []byte
	msgBody = append(msgBody, ber.EncodeInt(snmpVersion3)...)
	msgBody = append(msgBody, global...)
	msgBody = append(msgBody, secParams...)
	msgBody = append(msgBody, msgData...)
	return ber.EncodeTLV(ber.TagSequence, msgBody)
}

func berValueSpan(data []byte) (tag byte, start, end int, err error) {
	tag, val, rest, err := ber.DecodeTLV(data)
	if err != nil {
		return 0, 0, 0, err
	}
	end = len(data) - len(rest)
	start = end - len(val)
	return tag, start, end, nil
}

// findUSMAuthParamOffset locates the value byte range [start:end] of
// msgAuthenticationParameters inside a serialized SNMPv3 message.
func findUSMAuthParamOffset(msg []byte) (start, end int, err error) {
	tag, mStart, mEnd, err := berValueSpan(msg)
	if err != nil || tag != asn1Sequence {
		return 0, 0, errors.New("invalid SNMPv3 outer sequence")
	}
	pos := mStart
	// Skip msgVersion, msgGlobalData.
	for range 2 {
		_, _, e, err := berValueSpan(msg[pos:mEnd])
		if err != nil {
			return 0, 0, err
		}
		pos += e
	}
	// msgSecurityParameters OCTET STRING.
	tag, spStart, spEnd, err := berValueSpan(msg[pos:mEnd])
	if err != nil || tag != asn1OctetString {
		return 0, 0, errors.New("invalid SNMPv3 msgSecurityParameters")
	}
	spAbs := pos + spStart
	spAbsEnd := pos + spEnd
	tag, uStart, uEnd, err := berValueSpan(msg[spAbs:spAbsEnd])
	if err != nil || tag != asn1Sequence {
		return 0, 0, errors.New("invalid USM security parameters sequence")
	}
	uPos := spAbs + uStart
	uAbsEnd := spAbs + uEnd
	// Skip engineID, engineBoots, engineTime, userName.
	for range 4 {
		_, _, e, err := berValueSpan(msg[uPos:uAbsEnd])
		if err != nil {
			return 0, 0, err
		}
		uPos += e
	}
	tag, aStart, aEnd, err := berValueSpan(msg[uPos:uAbsEnd])
	if err != nil || tag != asn1OctetString {
		return 0, 0, errors.New("invalid USM authParameters TLV")
	}
	return uPos + aStart, uPos + aEnd, nil
}

func computeUSMMAC(msg []byte, authKul []byte, authProto string) ([]byte, error) {
	newHash, macLen, err := snmpAuthHashSpec(authProto)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(newHash, authKul)
	mac.Write(msg)
	sum := mac.Sum(nil)
	return sum[:macLen], nil
}

func signSNMPv3Message(msg []byte, authKul []byte, authProto string) error {
	start, end, err := findUSMAuthParamOffset(msg)
	if err != nil {
		return err
	}
	for i := start; i < end; i++ {
		msg[i] = 0
	}
	sig, err := computeUSMMAC(msg, authKul, authProto)
	if err != nil {
		return err
	}
	if len(sig) != end-start {
		return fmt.Errorf("SNMPv3 auth param length mismatch (got %d, want %d)", end-start, len(sig))
	}
	copy(msg[start:end], sig)
	return nil
}

func verifySNMPv3Message(msg []byte, authKul []byte, authProto string) error {
	start, end, err := findUSMAuthParamOffset(msg)
	if err != nil {
		return err
	}
	got := make([]byte, end-start)
	copy(got, msg[start:end])
	if len(got) == 0 {
		return errors.New("SNMPv3 response missing authentication parameters")
	}
	zeroed := make([]byte, len(msg))
	copy(zeroed, msg)
	for i := start; i < end; i++ {
		zeroed[i] = 0
	}
	want, err := computeUSMMAC(zeroed, authKul, authProto)
	if err != nil {
		return err
	}
	if !hmac.Equal(got, want) {
		return errors.New("SNMPv3 response authentication failed")
	}
	return nil
}

func decodeUSMSecurityParams(data []byte) (snmpUSMParams, error) {
	var u snmpUSMParams
	body, _, err := ber.ExpectTLV(data, ber.TagSequence, "USM sequence")
	if err != nil {
		return u, err
	}
	eid, rest, err := ber.ExpectTLV(body, ber.TagOctetString, "msgAuthoritativeEngineID")
	if err != nil {
		return u, err
	}
	u.EngineID = append([]byte(nil), eid...)
	bootsB, rest, err := ber.ExpectTLV(rest, ber.TagInteger, "msgAuthoritativeEngineBoots")
	if err != nil {
		return u, err
	}
	u.EngineBoots, err = ber.DecodeInt(bootsB)
	if err != nil {
		return u, err
	}
	timeB, rest, err := ber.ExpectTLV(rest, ber.TagInteger, "msgAuthoritativeEngineTime")
	if err != nil {
		return u, err
	}
	u.EngineTime, err = ber.DecodeInt(timeB)
	if err != nil {
		return u, err
	}
	userB, rest, err := ber.ExpectTLV(rest, ber.TagOctetString, "msgUserName")
	if err != nil {
		return u, err
	}
	u.UserName = string(userB)
	authB, rest, err := ber.ExpectTLV(rest, ber.TagOctetString, "msgAuthenticationParameters")
	if err != nil {
		return u, err
	}
	u.AuthParams = append([]byte(nil), authB...)
	privB, _, err := ber.ExpectTLV(rest, ber.TagOctetString, "msgPrivacyParameters")
	if err != nil {
		return u, err
	}
	u.PrivParams = append([]byte(nil), privB...)
	return u, nil
}

func decodeSNMPv3Packet(raw []byte, v3 snmpV3Config, verifyAuth bool) (snmpV3Packet, error) {
	var pkt snmpV3Packet
	msgBody, _, err := ber.ExpectTLV(raw, ber.TagSequence, "outer SNMPv3 SEQUENCE")
	if err != nil {
		return pkt, err
	}
	verB, rest, err := ber.ExpectTLV(msgBody, ber.TagInteger, "msgVersion")
	if err != nil {
		return pkt, err
	}
	ver, err := ber.DecodeInt(verB)
	if err != nil || ver != snmpVersion3 {
		return pkt, fmt.Errorf("unexpected SNMP version %d (want 3)", ver)
	}
	gBody, rest, err := ber.ExpectTLV(rest, ber.TagSequence, "msgGlobalData")
	if err != nil {
		return pkt, err
	}
	midB, gRest, err := ber.ExpectTLV(gBody, ber.TagInteger, "msgID")
	if err != nil {
		return pkt, err
	}
	pkt.MsgID, err = ber.DecodeInt(midB)
	if err != nil {
		return pkt, err
	}
	msB, gRest, err := ber.ExpectTLV(gRest, ber.TagInteger, "msgMaxSize")
	if err != nil {
		return pkt, err
	}
	pkt.MsgMaxSize, err = ber.DecodeInt(msB)
	if err != nil {
		return pkt, err
	}
	flB, gRest, err := ber.ExpectTLV(gRest, ber.TagOctetString, "msgFlags")
	if err != nil || len(flB) != 1 {
		return pkt, errors.New("invalid SNMPv3 msgFlags")
	}
	pkt.MsgFlags = flB[0]
	smB, _, err := ber.ExpectTLV(gRest, ber.TagInteger, "msgSecurityModel")
	if err != nil {
		return pkt, err
	}
	pkt.SecurityModel, err = ber.DecodeInt(smB)
	if err != nil || pkt.SecurityModel != snmpUSMSecurityMod {
		return pkt, fmt.Errorf("unsupported SNMPv3 security model %d", pkt.SecurityModel)
	}
	secB, rest, err := ber.ExpectTLV(rest, ber.TagOctetString, "msgSecurityParameters")
	if err != nil {
		return pkt, err
	}
	pkt.USM, err = decodeUSMSecurityParams(secB)
	if err != nil {
		return pkt, err
	}

	if verifyAuth && (v3.SecLevel == "authNoPriv" || v3.SecLevel == "authPriv") {
		if pkt.MsgFlags&snmpFlagAuth == 0 {
			return pkt, errors.New("SNMPv3 agent responded without authentication flag")
		}
		authKul, _, err := v3.localizedKey(v3.AuthPass, pkt.USM.EngineID)
		if err != nil {
			return pkt, err
		}
		if err := verifySNMPv3Message(raw, authKul, v3.AuthProto); err != nil {
			return pkt, err
		}
	}

	dataTag, dataVal, _, err := ber.DecodeTLV(rest)
	if err != nil {
		return pkt, fmt.Errorf("invalid SNMPv3 msgData: %w", err)
	}
	var scopedBytes []byte
	switch dataTag {
	case ber.TagOctetString:
		if v3.SecLevel != "authPriv" || pkt.MsgFlags&snmpFlagPriv == 0 {
			return pkt, errors.New("unexpected encrypted SNMPv3 msgData")
		}
		privKul, _, err := v3.localizedKey(v3.PrivPass, pkt.USM.EngineID)
		if err != nil {
			return pkt, err
		}
		scopedBytes, err = snmpDecryptScopedPDU(v3.PrivProto, privKul, pkt.USM.EngineBoots, pkt.USM.EngineTime, pkt.USM.PrivParams, dataVal)
		if err != nil {
			return pkt, err
		}
	case ber.TagSequence:
		if verifyAuth && v3.SecLevel == "authPriv" {
			return pkt, errors.New("SNMPv3 agent responded without privacy encryption")
		}
		scopedBytes = rest
	default:
		return pkt, fmt.Errorf("unexpected SNMPv3 msgData tag 0x%02x", dataTag)
	}

	spBody, _, err := ber.ExpectTLV(scopedBytes, ber.TagSequence, "ScopedPDU")
	if err != nil {
		return pkt, err
	}
	ceid, spRest, err := ber.ExpectTLV(spBody, ber.TagOctetString, "contextEngineID")
	if err != nil {
		return pkt, err
	}
	pkt.ContextEngineID = append([]byte(nil), ceid...)
	cn, spRest, err := ber.ExpectTLV(spRest, ber.TagOctetString, "contextName")
	if err != nil {
		return pkt, err
	}
	pkt.ContextName = string(cn)

	pduTag, pduBody, _, err := ber.DecodeTLV(spRest)
	if err != nil {
		return pkt, fmt.Errorf("invalid SNMPv3 PDU: %w", err)
	}
	pkt.PDUTag = pduTag
	expected := pduTag == snmpPDUGetResponse || pduTag == snmpPDUReport || pduTag == snmpPDUGetRequest
	if v3.traps != nil {
		expected = pduTag == snmpPDUTrapV2
	}
	if !expected {
		return pkt, fmt.Errorf("unexpected SNMPv3 PDU tag 0x%02x", pduTag)
	}

	reqIDB, pduRest, err := ber.ExpectTLV(pduBody, ber.TagInteger, "request-id")
	if err != nil {
		return pkt, err
	}
	pkt.RequestID, err = ber.DecodeInt(reqIDB)
	if err != nil {
		return pkt, err
	}
	esB, pduRest, err := ber.ExpectTLV(pduRest, ber.TagInteger, "error-status")
	if err != nil {
		return pkt, err
	}
	pkt.ErrorStatus, err = ber.DecodeInt(esB)
	if err != nil {
		return pkt, err
	}
	eiB, pduRest, err := ber.ExpectTLV(pduRest, ber.TagInteger, "error-index")
	if err != nil {
		return pkt, err
	}
	pkt.ErrorIndex, err = ber.DecodeInt(eiB)
	if err != nil {
		return pkt, err
	}
	vbList, _, err := ber.ExpectTLV(pduRest, ber.TagSequence, "varbind list")
	if err != nil {
		return pkt, err
	}
	pkt.VarBinds, err = ber.DecodeVarBindList(vbList, snmpMaxVarBinds)
	if err != nil {
		return pkt, err
	}
	return pkt, nil
}

func sendSNMPv3Exchange(
	ctx context.Context,
	env PluginEnv,
	conn net.Conn,
	buf []byte,
	addr string,
	packet []byte,
	retries int,
	overallDeadline time.Time,
	hasCtxDeadline bool,
	wantMsgID int32,
	v3 snmpV3Config,
	verifyAuth bool,
) (snmpV3Packet, error) {
	return udpExchangeWithRetries(ctx, env, conn, buf, addr, packet, retries, overallDeadline, hasCtxDeadline, func(raw []byte) (snmpV3Packet, udpPacketOutcome, error) {
		resp, decErr := decodeSNMPv3Packet(raw, v3, verifyAuth)
		if decErr != nil {
			return snmpV3Packet{}, udpPacketFatal, decErr
		}
		if resp.MsgID != int64(wantMsgID) {
			return snmpV3Packet{}, udpPacketIgnore, nil
		}
		return resp, udpPacketAccept, nil
	})
}

func runSNMPv3Get(ctx context.Context, env PluginEnv, cfg snmpCheckConfig) (snmpResponse, error) {
	addr := net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	conn, err := env.dialerOrDefault().DialContext(ctx, "udp", addr)
	if err != nil {
		return snmpResponse{}, fmt.Errorf("dial %s failed: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	overallDeadline, hasCtxDeadline := snmpOverallDeadline(ctx)

	bufPtr := snmpBufPool.Get().(*[65535]byte)
	defer snmpBufPool.Put(bufPtr)
	buf := bufPtr[:]

	// Step 1: USM authoritative engine discovery (empty engineID, empty user, reportable flag).
	discID, err := randomSNMPRequestID()
	if err != nil {
		return snmpResponse{}, err
	}
	discPDU, err := encodeScopedPDU(nil, "", snmpPDUGetRequest, discID, 0, 0, "", nil)
	if err != nil {
		return snmpResponse{}, err
	}
	discMsg := encodeSNMPv3Raw(discID, snmpFlagReportable, snmpUSMParams{}, discPDU)
	discResp, err := sendSNMPv3Exchange(ctx, env, conn, buf, addr, discMsg, cfg.retries, overallDeadline, hasCtxDeadline, discID, cfg.v3, false)
	if err != nil {
		return snmpResponse{}, fmt.Errorf("SNMPv3 engine discovery failed: %w", err)
	}
	if len(discResp.USM.EngineID) == 0 {
		return snmpResponse{}, errors.New("SNMPv3 agent returned empty authoritativeEngineID")
	}

	ctxEngineID := cfg.v3.ContextEngineID
	if len(ctxEngineID) == 0 {
		ctxEngineID = discResp.USM.EngineID
	}

	// Step 2: Authenticated / encrypted GET request.
	reqID, err := randomSNMPRequestID()
	if err != nil {
		return snmpResponse{}, err
	}
	plainPDU, err := encodeScopedPDUMulti(ctxEngineID, cfg.v3.ContextName, snmpPDUGetRequest, reqID, 0, 0, cfg.targetOIDs(), nil)
	if err != nil {
		return snmpResponse{}, err
	}

	flags := byte(snmpFlagReportable)
	usm := snmpUSMParams{
		EngineID:    discResp.USM.EngineID,
		EngineBoots: discResp.USM.EngineBoots,
		EngineTime:  discResp.USM.EngineTime,
		UserName:    cfg.v3.User,
	}
	msgData := plainPDU
	var authKul []byte
	if cfg.v3.SecLevel == "authNoPriv" || cfg.v3.SecLevel == "authPriv" {
		flags |= snmpFlagAuth
		var macLen int
		authKul, macLen, err = snmpDeriveLocalizedKey(cfg.v3.AuthPass, usm.EngineID, cfg.v3.AuthProto)
		if err != nil {
			return snmpResponse{}, err
		}
		usm.AuthParams = make([]byte, macLen)
	}
	if cfg.v3.SecLevel == "authPriv" {
		flags |= snmpFlagPriv
		privKul, _, err := snmpDeriveLocalizedKey(cfg.v3.PrivPass, usm.EngineID, cfg.v3.AuthProto)
		if err != nil {
			return snmpResponse{}, err
		}
		ct, pp, err := snmpEncryptScopedPDU(cfg.v3.PrivProto, privKul, usm.EngineBoots, usm.EngineTime, plainPDU)
		if err != nil {
			return snmpResponse{}, err
		}
		usm.PrivParams = pp
		msgData = ber.EncodeTLV(ber.TagOctetString, ct)
	}

	reqMsg := encodeSNMPv3Raw(reqID, flags, usm, msgData)
	if flags&snmpFlagAuth != 0 {
		if err := signSNMPv3Message(reqMsg, authKul, cfg.v3.AuthProto); err != nil {
			return snmpResponse{}, err
		}
	}

	resp, err := sendSNMPv3Exchange(ctx, env, conn, buf, addr, reqMsg, cfg.retries, overallDeadline, hasCtxDeadline, reqID, cfg.v3, true)
	if err != nil {
		return snmpResponse{}, err
	}
	if resp.PDUTag == snmpPDUReport {
		oidInfo := ""
		if len(resp.VarBinds) > 0 {
			oidInfo = " (" + resp.VarBinds[0].OID + ")"
		}
		return snmpResponse{}, fmt.Errorf("SNMPv3 agent returned Report-PDU%s", oidInfo)
	}
	return snmpResponse{
		Version:     snmpVersion3,
		RequestID:   resp.RequestID,
		ErrorStatus: resp.ErrorStatus,
		ErrorIndex:  resp.ErrorIndex,
		VarBinds:    resp.VarBinds,
	}, nil
}
