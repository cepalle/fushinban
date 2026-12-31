// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

const oidLinkDown = "1.3.6.1.6.3.1.1.5.3"

var trapSource = netip.MustParseAddr("192.0.2.10")

func tlvOID(t testing.TB, oid string) []byte {
	t.Helper()
	b, err := encodeBEROID(oid)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func trapVarBind(t testing.TB, oid string, value []byte) []byte {
	return encodeBERTLV(asn1Sequence, append(tlvOID(t, oid), value...))
}

func octets(s string) []byte { return encodeBERTLV(asn1OctetString, []byte(s)) }

func concat(parts ...[]byte) []byte { return slices.Concat(parts...) }

// trapPDU is a linkDown trap about the interface eth0.
func trapPDU(t testing.TB, extra ...[]byte) []byte {
	vars := concat(
		trapVarBind(t, "1.3.6.1.2.1.1.3.0", encodeBERTLV(asn1TimeTicks, []byte{1})),
		trapVarBind(t, oidSNMPTrapOID, tlvOID(t, oidLinkDown)),
		trapVarBind(t, "1.3.6.1.2.1.2.2.1.1.3", encodeBERInt(3)),
		trapVarBind(t, "1.3.6.1.2.1.2.2.1.2.3", octets("eth0")),
		concat(extra...),
	)
	return concat(encodeBERInt(7), encodeBERInt(0), encodeBERInt(0), encodeBERTLV(asn1Sequence, vars))
}

func communityMessage(version int64, community string, tag byte, pdu []byte) []byte {
	return encodeBERTLV(asn1Sequence, concat(encodeBERInt(version), octets(community), encodeBERTLV(tag, pdu)))
}

func newTestDecoder(t testing.TB) *TrapDecoder {
	t.Helper()
	users, err := ReadTrapUsers(strings.NewReader(`
# from snmptrapd.conf
createUser alice SHA256 "auth passphrase" AES "priv passphrase"
createUser -e 0x8000000001020304 bob MD5 "bob passphrase"
authUser log,execute alice
`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewTrapDecoder([]string{"public", "s3cret"}, users)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func checkLinkDown(t *testing.T, trap *Trap, version int) {
	t.Helper()
	if trap.Version != version || trap.OID != oidLinkDown || trap.Source != trapSource {
		t.Fatalf("got %+v", trap)
	}
	want := []TrapVariable{{"1.3.6.1.2.1.2.2.1.1.3", "3"}, {"1.3.6.1.2.1.2.2.1.2.3", "eth0"}}
	if !slices.Equal(trap.Variables, want) {
		t.Fatalf("got %+v, want %+v", trap.Variables, want)
	}
}

func TestDecodeTrapV2(t *testing.T) {
	d := newTestDecoder(t)
	pdu := trapPDU(t, trapVarBind(t, oidSNMPTrapAddress, encodeBERTLV(asn1IPAddress, []byte{198, 51, 100, 7})))
	trap, answer, err := d.Decode(communityMessage(snmpVersion2c, "s3cret", snmpPDUTrapV2, pdu), trapSource)
	if err != nil || answer != nil {
		t.Fatalf("answer=%x err=%v", answer, err)
	}
	checkLinkDown(t, trap, 2)
	if trap.Agent != netip.MustParseAddr("198.51.100.7") {
		t.Fatalf("agent %v", trap.Agent)
	}

	trap, answer, err = d.Decode(communityMessage(snmpVersion2c, "public", snmpPDUInform, trapPDU(t)), trapSource)
	if err != nil {
		t.Fatal(err)
	}
	checkLinkDown(t, trap, 2)
	resp, err := decodeSNMPv2cResponse(answer)
	if err != nil || resp.RequestID != 7 || resp.Community != "public" {
		t.Fatalf("answer to the inform request: %+v %v", resp, err)
	}
}

func TestDecodeTrapV1(t *testing.T) {
	d := newTestDecoder(t)
	message := func(generic, specific int64) []byte {
		pdu := concat(tlvOID(t, "1.3.6.1.4.1.9"), encodeBERTLV(asn1IPAddress, []byte{198, 51, 100, 7}),
			encodeBERInt(generic), encodeBERInt(specific), encodeBERTLV(asn1TimeTicks, []byte{1}),
			encodeBERTLV(asn1Sequence, trapVarBind(t, "1.3.6.1.4.1.9.1", octets("hot"))))
		return communityMessage(snmpVersion1, "public", snmpPDUTrapV1, pdu)
	}
	for _, tc := range []struct {
		generic, specific int64
		want              string
	}{{2, 0, oidLinkDown}, {6, 42, "1.3.6.1.4.1.9.0.42"}} {
		trap, _, err := d.Decode(message(tc.generic, tc.specific), trapSource)
		if err != nil || trap.OID != tc.want || trap.Agent.String() != "198.51.100.7" || trap.Variables[0].Value != "hot" {
			t.Fatalf("got %+v (%v), want %s", trap, err, tc.want)
		}
	}
}

// v3Message builds a signed and encrypted trap, as an agent does.
func v3Message(t *testing.T, user, authPass, privPass string, boots, engineTime int64) []byte {
	t.Helper()
	engine := []byte{0x80, 0, 0, 0, 1, 2, 3, 4}
	scoped := encodeBERTLV(asn1Sequence, concat(octets(string(engine)), octets(""), encodeBERTLV(snmpPDUTrapV2, trapPDU(t))))
	authKey, macLen, err := snmpDeriveLocalizedKey(authPass, engine, "SHA256")
	if err != nil {
		t.Fatal(err)
	}
	privKey, _, err := snmpDeriveLocalizedKey(privPass, engine, "SHA256")
	if err != nil {
		t.Fatal(err)
	}
	cipher, privParams, err := snmpEncryptScopedPDU("AES", privKey, boots, engineTime, scoped)
	if err != nil {
		t.Fatal(err)
	}
	msg := encodeSNMPv3Raw(9, snmpFlagAuth|snmpFlagPriv, snmpUSMParams{
		EngineID: engine, EngineBoots: boots, EngineTime: engineTime, UserName: user,
		AuthParams: make([]byte, macLen), PrivParams: privParams,
	}, encodeBERTLV(asn1OctetString, cipher))
	if err := signSNMPv3Message(msg, authKey, "SHA256"); err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestDecodeTrapV3(t *testing.T) {
	d := newTestDecoder(t)
	now := time.Unix(1700000000, 0)
	d.now = func() time.Time { return now }
	decode := func(msg []byte) (*Trap, error) {
		trap, _, err := d.Decode(msg, trapSource)
		return trap, err
	}
	trap, err := decode(v3Message(t, "alice", "auth passphrase", "priv passphrase", 3, 1000))
	if err != nil {
		t.Fatal(err)
	}
	checkLinkDown(t, trap, 3)

	for name, msg := range map[string][]byte{
		"wrong password":            v3Message(t, "alice", "not the passphrase", "priv passphrase", 3, 1001),
		"unknown user":              v3Message(t, "mallory", "auth passphrase", "priv passphrase", 3, 1001),
		"older than a restart":      v3Message(t, "alice", "auth passphrase", "priv passphrase", 2, 5000),
		"older than the last known": v3Message(t, "alice", "auth passphrase", "priv passphrase", 3, 800),
	} {
		if _, err := decode(msg); !errors.Is(err, ErrTrapRefused) {
			t.Errorf("%s: got %v", name, err)
		}
	}

	replayed := v3Message(t, "alice", "auth passphrase", "priv passphrase", 3, 1010)
	if _, err := decode(replayed); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	if _, err := decode(replayed); !errors.Is(err, ErrTrapRefused) {
		t.Fatalf("a message sent again five minutes later: %v", err)
	}
	if _, err := decode(v3Message(t, "alice", "auth passphrase", "priv passphrase", 4, 1)); err != nil {
		t.Fatalf("after a restart: %v", err)
	}
}

func TestTrapsOfStrangersAreRefused(t *testing.T) {
	d := newTestDecoder(t)
	if _, _, err := d.Decode(communityMessage(snmpVersion2c, "private", snmpPDUTrapV2, trapPDU(t)), trapSource); !errors.Is(err, ErrTrapRefused) {
		t.Fatalf("got %v", err)
	}
	if _, _, err := d.Decode(communityMessage(snmpVersion2c, "public", snmpPDUGetRequest, trapPDU(t)), trapSource); err == nil {
		t.Fatal("a request is not a trap")
	}
	none, err := NewTrapDecoder(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := none.Decode(communityMessage(snmpVersion2c, "", snmpPDUTrapV2, trapPDU(t)), trapSource); !errors.Is(err, ErrTrapRefused) {
		t.Fatalf("an empty community is not a password: %v", err)
	}
}

func TestReadTrapUsersRefusesBadLines(t *testing.T) {
	for _, text := range []string{"createUser", "createUser a SHA", `createUser a SHA "open`} {
		if _, err := ReadTrapUsers(strings.NewReader(text)); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
	if _, err := NewTrapDecoder(nil, []TrapUser{{Name: "a", AuthProto: "ROT13", AuthPass: "x"}}); err == nil {
		t.Error("unknown method accepted")
	}
}

func FuzzDecodeTrap(f *testing.F) {
	d := newTestDecoder(f)
	f.Add(communityMessage(snmpVersion2c, "public", snmpPDUTrapV2, trapPDU(f)))
	f.Add(communityMessage(snmpVersion2c, "public", snmpPDUInform, trapPDU(f)))
	f.Add(communityMessage(snmpVersion1, "public", snmpPDUTrapV1, trapPDU(f)))
	f.Fuzz(func(t *testing.T, data []byte) {
		trap, _, err := d.Decode(data, trapSource)
		if err == nil && trap.OID == "" {
			t.Fatalf("a trap without OID: %+v", trap)
		}
	})
}
