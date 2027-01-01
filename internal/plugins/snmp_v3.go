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
		oidTLV, err := encodeBEROID(oid)
		if err != nil {
			return nil, err
		}
		v := valTLV
		if v == nil {
			v = encodeBERTLV(asn1Null, nil)
		}
		varBind := encodeBERTLV(asn1Sequence, append(oidTLV, v...))
		vbItems = append(vbItems, varBind...)
	}
	vbList := encodeBERTLV(asn1Sequence, vbItems)
	var pduBody []byte
	pduBody = append(pduBody, encodeBERInt(int64(reqID))...)
	pduBody = append(pduBody, encodeBERInt(errStatus)...)
	pduBody = append(pduBody, encodeBERInt(errIndex)...)
	pduBody = append(pduBody, vbList...)
	pdu := encodeBERTLV(pduTag, pduBody)

	var spBody []byte
	spBody = append(spBody, encodeBERTLV(asn1OctetString, ctxEngineID)...)
	spBody = append(spBody, encodeBERTLV(asn1OctetString, []byte(ctxName))...)
	spBody = append(spBody, pdu...)
	return encodeBERTLV(asn1Sequence, spBody), nil
}

func encodeUSMSecurityParams(u snmpUSMParams) []byte {
	var body []byte
	body = append(body, encodeBERTLV(asn1OctetString, u.EngineID)...)
	body = append(body, encodeBERInt(u.EngineBoots)...)
	body = append(body, encodeBERInt(u.EngineTime)...)
	body = append(body, encodeBERTLV(asn1OctetString, []byte(u.UserName))...)
	body = append(body, encodeBERTLV(asn1OctetString, u.AuthParams)...)
	body = append(body, encodeBERTLV(asn1OctetString, u.PrivParams)...)
	return encodeBERTLV(asn1Sequence, body)
}

func encodeSNMPv3Raw(msgID int32, flags byte, usm snmpUSMParams, msgData []byte) []byte {
	var gBody []byte
	gBody = append(gBody, encodeBERInt(int64(msgID))...)
	gBody = append(gBody, encodeBERInt(snmpMaxMessageSize)...)
	gBody = append(gBody, encodeBERTLV(asn1OctetString, []byte{flags})...)
	gBody = append(gBody, encodeBERInt(snmpUSMSecurityMod)...)
	global := encodeBERTLV(asn1Sequence, gBody)

	secParams := encodeBERTLV(asn1OctetString, encodeUSMSecurityParams(usm))

	var msgBody []byte
	msgBody = append(msgBody, encodeBERInt(snmpVersion3)...)
	msgBody = append(msgBody, global...)
	msgBody = append(msgBody, secParams...)
	msgBody = append(msgBody, msgData...)
	return encodeBERTLV(asn1Sequence, msgBody)
}

func berValueSpan(data []byte) (tag byte, start, end int, err error) {
	if len(data) < 2 {
		return 0, 0, 0, errors.New("truncated BER TLV")
	}
	tag = data[0]
	lb := data[1]
	pos := 2
	var length int
	if lb&0x80 == 0 {
		length = int(lb)
	} else {
		n := int(lb & 0x7f)
		if n == 0 || n > 4 || pos+n > len(data) {
			return 0, 0, 0, errors.New("invalid BER length")
		}
		for _, oct := range data[pos : pos+n] {
			length = (length << 8) | int(oct)
		}
		pos += n
	}
	if length < 0 || pos+length > len(data) {
		return 0, 0, 0, errors.New("BER length out of bounds")
	}
	return tag, pos, pos + length, nil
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
	body, _, err := expectTLV(data, asn1Sequence, "USM sequence")
	if err != nil {
		return u, err
	}
	eid, rest, err := expectTLV(body, asn1OctetString, "msgAuthoritativeEngineID")
	if err != nil {
		return u, err
	}
	u.EngineID = append([]byte(nil), eid...)
	bootsB, rest, err := expectTLV(rest, asn1Integer, "msgAuthoritativeEngineBoots")
	if err != nil {
		return u, err
	}
	u.EngineBoots, err = decodeBERInt(bootsB)
	if err != nil {
		return u, err
	}
	timeB, rest, err := expectTLV(rest, asn1Integer, "msgAuthoritativeEngineTime")
	if err != nil {
		return u, err
	}
	u.EngineTime, err = decodeBERInt(timeB)
	if err != nil {
		return u, err
	}
	userB, rest, err := expectTLV(rest, asn1OctetString, "msgUserName")
	if err != nil {
		return u, err
	}
	u.UserName = string(userB)
	authB, rest, err := expectTLV(rest, asn1OctetString, "msgAuthenticationParameters")
	if err != nil {
		return u, err
	}
	u.AuthParams = append([]byte(nil), authB...)
	privB, _, err := expectTLV(rest, asn1OctetString, "msgPrivacyParameters")
	if err != nil {
		return u, err
	}
	u.PrivParams = append([]byte(nil), privB...)
	return u, nil
}

func decodeSNMPv3Packet(raw []byte, v3 snmpV3Config, verifyAuth bool) (snmpV3Packet, error) {
	var pkt snmpV3Packet
	msgBody, _, err := expectTLV(raw, asn1Sequence, "outer SNMPv3 SEQUENCE")
	if err != nil {
		return pkt, err
	}
	verB, rest, err := expectTLV(msgBody, asn1Integer, "msgVersion")
	if err != nil {
		return pkt, err
	}
	ver, err := decodeBERInt(verB)
	if err != nil || ver != snmpVersion3 {
		return pkt, fmt.Errorf("unexpected SNMP version %d (want 3)", ver)
	}
	gBody, rest, err := expectTLV(rest, asn1Sequence, "msgGlobalData")
	if err != nil {
		return pkt, err
	}
	midB, gRest, err := expectTLV(gBody, asn1Integer, "msgID")
	if err != nil {
		return pkt, err
	}
	pkt.MsgID, err = decodeBERInt(midB)
	if err != nil {
		return pkt, err
	}
	msB, gRest, err := expectTLV(gRest, asn1Integer, "msgMaxSize")
	if err != nil {
		return pkt, err
	}
	pkt.MsgMaxSize, err = decodeBERInt(msB)
	if err != nil {
		return pkt, err
	}
	flB, gRest, err := expectTLV(gRest, asn1OctetString, "msgFlags")
	if err != nil || len(flB) != 1 {
		return pkt, errors.New("invalid SNMPv3 msgFlags")
	}
	pkt.MsgFlags = flB[0]
	smB, _, err := expectTLV(gRest, asn1Integer, "msgSecurityModel")
	if err != nil {
		return pkt, err
	}
	pkt.SecurityModel, err = decodeBERInt(smB)
	if err != nil || pkt.SecurityModel != snmpUSMSecurityMod {
		return pkt, fmt.Errorf("unsupported SNMPv3 security model %d", pkt.SecurityModel)
	}
	secB, rest, err := expectTLV(rest, asn1OctetString, "msgSecurityParameters")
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

	dataTag, dataVal, _, err := decodeBERTLV(rest)
	if err != nil {
		return pkt, fmt.Errorf("invalid SNMPv3 msgData: %w", err)
	}
	var scopedBytes []byte
	switch dataTag {
	case asn1OctetString:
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
	case asn1Sequence:
		if verifyAuth && v3.SecLevel == "authPriv" {
			return pkt, errors.New("SNMPv3 agent responded without privacy encryption")
		}
		scopedBytes = rest
	default:
		return pkt, fmt.Errorf("unexpected SNMPv3 msgData tag 0x%02x", dataTag)
	}

	spBody, _, err := expectTLV(scopedBytes, asn1Sequence, "ScopedPDU")
	if err != nil {
		return pkt, err
	}
	ceid, spRest, err := expectTLV(spBody, asn1OctetString, "contextEngineID")
	if err != nil {
		return pkt, err
	}
	pkt.ContextEngineID = append([]byte(nil), ceid...)
	cn, spRest, err := expectTLV(spRest, asn1OctetString, "contextName")
	if err != nil {
		return pkt, err
	}
	pkt.ContextName = string(cn)

	pduTag, pduBody, _, err := decodeBERTLV(spRest)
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

	reqIDB, pduRest, err := expectTLV(pduBody, asn1Integer, "request-id")
	if err != nil {
		return pkt, err
	}
	pkt.RequestID, err = decodeBERInt(reqIDB)
	if err != nil {
		return pkt, err
	}
	esB, pduRest, err := expectTLV(pduRest, asn1Integer, "error-status")
	if err != nil {
		return pkt, err
	}
	pkt.ErrorStatus, err = decodeBERInt(esB)
	if err != nil {
		return pkt, err
	}
	eiB, pduRest, err := expectTLV(pduRest, asn1Integer, "error-index")
	if err != nil {
		return pkt, err
	}
	pkt.ErrorIndex, err = decodeBERInt(eiB)
	if err != nil {
		return pkt, err
	}
	vbList, _, err := expectTLV(pduRest, asn1Sequence, "varbind list")
	if err != nil {
		return pkt, err
	}
	for len(vbList) > 0 {
		if len(pkt.VarBinds) >= snmpMaxVarBinds {
			return pkt, fmt.Errorf("SNMPv3 response exceeds max varbind count (%d)", snmpMaxVarBinds)
		}
		var vbBody []byte
		vbBody, vbList, err = expectTLV(vbList, asn1Sequence, "varbind")
		if err != nil {
			return pkt, err
		}
		oidB, valRest, err := expectTLV(vbBody, asn1ObjectID, "varbind OID")
		if err != nil {
			return pkt, err
		}
		oidStr, err := decodeBEROID(oidB)
		if err != nil {
			return pkt, err
		}
		valTag, valBytes, _, err := decodeBERTLV(valRest)
		if err != nil {
			return pkt, err
		}
		sv, err := decodeSNMPValue(valTag, valBytes)
		if err != nil {
			return pkt, err
		}
		pkt.VarBinds = append(pkt.VarBinds, snmpVarBind{OID: oidStr, Value: sv})
	}
	return pkt, nil
}

func sendSNMPv3Exchange(ctx context.Context, conn net.Conn, buf []byte, packet []byte, wantMsgID int32, v3 snmpV3Config, verifyAuth bool) (snmpV3Packet, error) {
	if _, err := conn.Write(packet); err != nil {
		return snmpV3Packet{}, err
	}
	for range snmpMaxReadPackets {
		if ctx.Err() != nil {
			return snmpV3Packet{}, ctx.Err()
		}
		n, err := conn.Read(buf)
		if err != nil {
			return snmpV3Packet{}, err
		}
		resp, decErr := decodeSNMPv3Packet(buf[:n], v3, verifyAuth)
		if decErr != nil {
			return snmpV3Packet{}, decErr
		}
		if resp.MsgID != int64(wantMsgID) {
			continue
		}
		return resp, nil
	}
	return snmpV3Packet{}, errors.New("exceeded max mismatched SNMPv3 UDP packets")
}

func runSNMPv3Get(ctx context.Context, env PluginEnv, cfg snmpCheckConfig) (snmpResponse, error) {
	addr := net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	conn, err := env.dialerOrDefault().DialContext(ctx, "udp", addr)
	if err != nil {
		return snmpResponse{}, fmt.Errorf("dial %s failed: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	deadline := time.Now().Add(snmpDefaultTotalDelay)
	if dl, ok := ctx.Deadline(); ok {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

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
	discResp, err := sendSNMPv3Exchange(ctx, conn, buf, discMsg, discID, cfg.v3, false)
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
		msgData = encodeBERTLV(asn1OctetString, ct)
	}

	reqMsg := encodeSNMPv3Raw(reqID, flags, usm, msgData)
	if flags&snmpFlagAuth != 0 {
		if err := signSNMPv3Message(reqMsg, authKul, cfg.v3.AuthProto); err != nil {
			return snmpResponse{}, err
		}
	}

	resp, err := sendSNMPv3Exchange(ctx, conn, buf, reqMsg, reqID, cfg.v3, true)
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
