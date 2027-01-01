// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func startMockSNMPv3Agent(t *testing.T, v3 snmpV3Config, engineID []byte, wantOID string, value string) (host, port string, closeFn func()) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	const boots int64 = 7
	const etime int64 = 12345

	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			raw := append([]byte(nil), buf[:n]...)
			req, err := decodeSNMPv3Packet(raw, v3, false)
			if err != nil {
				continue
			}

			// Discovery request -> respond with Report-PDU containing authoritative engineID/boots/time.
			if len(req.USM.EngineID) == 0 {
				repPDU, err := encodeScopedPDU(engineID, "", snmpPDUReport, int32(req.RequestID), 0, 0, "1.3.6.1.6.3.15.1.1.4.0", encodeBERInt(1))
				if err != nil {
					continue
				}
				rep := encodeSNMPv3Raw(int32(req.MsgID), 0x00, snmpUSMParams{
					EngineID:    engineID,
					EngineBoots: boots,
					EngineTime:  etime,
				}, repPDU)
				_, _ = pc.WriteTo(rep, addr)
				continue
			}

			if !bytes.Equal(req.USM.EngineID, engineID) || req.USM.UserName != v3.User {
				continue
			}

			// Verify incoming request auth if required.
			if v3.SecLevel == "authNoPriv" || v3.SecLevel == "authPriv" {
				authKul, _, err := snmpDeriveLocalizedKey(v3.AuthPass, engineID, v3.AuthProto)
				if err != nil {
					continue
				}
				if err := verifySNMPv3Message(raw, authKul, v3.AuthProto); err != nil {
					repPDU, _ := encodeScopedPDU(engineID, "", snmpPDUReport, int32(req.RequestID), 0, 0, "1.3.6.1.6.3.15.1.1.5.0", encodeBERInt(1))
					rep := encodeSNMPv3Raw(int32(req.MsgID), 0x00, snmpUSMParams{EngineID: engineID, EngineBoots: boots, EngineTime: etime}, repPDU)
					_, _ = pc.WriteTo(rep, addr)
					continue
				}
			}

			respPlain, err := encodeScopedPDU(req.ContextEngineID, req.ContextName, snmpPDUGetResponse, int32(req.RequestID), 0, 0, wantOID, encodeBERTLV(asn1OctetString, []byte(value)))
			if err != nil {
				continue
			}

			flags := byte(0)
			usm := snmpUSMParams{
				EngineID:    engineID,
				EngineBoots: boots,
				EngineTime:  etime,
				UserName:    v3.User,
			}
			msgData := respPlain
			var authKul []byte
			if v3.SecLevel == "authNoPriv" || v3.SecLevel == "authPriv" {
				flags |= snmpFlagAuth
				var macLen int
				authKul, macLen, err = snmpDeriveLocalizedKey(v3.AuthPass, engineID, v3.AuthProto)
				if err != nil {
					continue
				}
				usm.AuthParams = make([]byte, macLen)
			}
			if v3.SecLevel == "authPriv" {
				flags |= snmpFlagPriv
				privKul, _, err := snmpDeriveLocalizedKey(v3.PrivPass, engineID, v3.AuthProto)
				if err != nil {
					continue
				}
				ct, pp, err := snmpEncryptScopedPDU(v3.PrivProto, privKul, boots, etime, respPlain)
				if err != nil {
					continue
				}
				usm.PrivParams = pp
				msgData = encodeBERTLV(asn1OctetString, ct)
			}

			respMsg := encodeSNMPv3Raw(int32(req.MsgID), flags, usm, msgData)
			if flags&snmpFlagAuth != 0 {
				if err := signSNMPv3Message(respMsg, authKul, v3.AuthProto); err != nil {
					continue
				}
			}
			_, _ = pc.WriteTo(respMsg, addr)
		}
	}()

	h, p, _ := net.SplitHostPort(pc.LocalAddr().String())
	return h, p, func() {
		_ = pc.Close()
		<-done
	}
}

func TestCheckSNMPv3_USMModesAndRejections(t *testing.T) {
	engineID := []byte{0x80, 0x00, 0x1f, 0x88, 0x80, 0xaa, 0xbb, 0xcc, 0xdd}
	const oid = "1.3.6.1.2.1.1.1.0"
	r := loopbackRunner()
	ctx := context.Background()

	cases := []struct {
		name string
		v3   snmpV3Config
		args []string
	}{
		{
			name: "noAuthNoPriv",
			v3:   snmpV3Config{User: "rouser", SecLevel: "noAuthNoPriv"},
			args: []string{"-U", "rouser", "-L", "noAuthNoPriv"},
		},
		{
			name: "authNoPriv-MD5",
			v3:   snmpV3Config{User: "md5user", SecLevel: "authNoPriv", AuthProto: "MD5", AuthPass: "md5-auth-pass"},
			args: []string{"-U", "md5user", "-L", "authNoPriv", "-a", "MD5", "-A", "md5-auth-pass"},
		},
		{
			name: "authNoPriv-SHA",
			v3:   snmpV3Config{User: "shauser", SecLevel: "authNoPriv", AuthProto: "SHA", AuthPass: "sha-auth-pass"},
			args: []string{"-U", "shauser", "-L", "authNoPriv", "-a", "SHA", "-A", "sha-auth-pass"},
		},
		{
			name: "authNoPriv-SHA256",
			v3:   snmpV3Config{User: "sha256user", SecLevel: "authNoPriv", AuthProto: "SHA256", AuthPass: "sha256-auth-pass"},
			args: []string{"-U", "sha256user", "-L", "authNoPriv", "-a", "SHA256", "-A", "sha256-auth-pass"},
		},
		{
			name: "authPriv-AES128",
			v3:   snmpV3Config{User: "aesuser", SecLevel: "authPriv", AuthProto: "SHA256", AuthPass: "aes-auth-pass", PrivProto: "AES", PrivPass: "aes-priv-pass"},
			args: []string{"-U", "aesuser", "-L", "authPriv", "-a", "SHA256", "-A", "aes-auth-pass", "-x", "AES", "-X", "aes-priv-pass", "-n", "ctx-prod"},
		},
		{
			name: "authPriv-DES",
			v3:   snmpV3Config{User: "desuser", SecLevel: "authPriv", AuthProto: "MD5", AuthPass: "des-auth-pass", PrivProto: "DES", PrivPass: "des-priv-pass"},
			args: []string{"-U", "desuser", "-L", "authPriv", "-a", "MD5", "-A", "des-auth-pass", "-x", "DES", "-X", "des-priv-pass"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, p, stop := startMockSNMPv3Agent(t, tc.v3, engineID, oid, "SNMPv3-OK-"+tc.name)
			defer stop()
			cmd := append([]string{"builtin://check_snmp", "-P", "3", "-H", h, "-p", p, "-o", oid}, tc.args...)
			res := r.Execute(ctx, domain.CheckRequest{CommandArgs: cmd})
			if res.ExitCode != 0 || !strings.Contains(res.Output, "SNMPv3-OK-"+tc.name) {
				t.Fatalf("case %s failed: %+v", tc.name, res)
			}
		})
	}

	// Wrong auth passphrase rejected cleanly.
	t.Run("bad-auth-passphrase", func(t *testing.T) {
		v3 := snmpV3Config{User: "aesuser", SecLevel: "authPriv", AuthProto: "SHA256", AuthPass: "real-auth", PrivProto: "AES", PrivPass: "real-priv"}
		h, p, stop := startMockSNMPv3Agent(t, v3, engineID, oid, "secret")
		defer stop()
		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_snmp", "-P", "3", "-H", h, "-p", p, "-o", oid, "-U", "aesuser", "-L", "authPriv", "-a", "SHA256", "-A", "wrong-auth", "-x", "AES", "-X", "real-priv"},
		})
		if res.ExitCode != 2 {
			t.Fatalf("expected CRITICAL on wrong auth passphrase, got %+v", res)
		}
		if strings.Contains(res.Output, "wrong-auth") || strings.Contains(res.Output, "real-auth") {
			t.Fatalf("error message leaked passphrase: %q", res.Output)
		}
	})

	// Wrong priv passphrase rejected cleanly (ScopedPDU fails BER decode).
	t.Run("bad-priv-passphrase", func(t *testing.T) {
		v3 := snmpV3Config{User: "aesuser", SecLevel: "authPriv", AuthProto: "SHA", AuthPass: "same-auth", PrivProto: "AES", PrivPass: "real-priv"}
		h, p, stop := startMockSNMPv3Agent(t, v3, engineID, oid, "secret")
		defer stop()
		portNum, _ := strconv.Atoi(p)
		_ = portNum
		res := r.Execute(ctx, domain.CheckRequest{
			CommandArgs: []string{"builtin://check_snmp", "-P", "3", "-H", h, "-p", p, "-o", oid, "-U", "aesuser", "-L", "authPriv", "-a", "SHA", "-A", "same-auth", "-x", "AES", "-X", "wrong-priv"},
		})
		if res.ExitCode != 2 {
			t.Fatalf("expected CRITICAL on wrong priv passphrase, got %+v", res)
		}
	})
}

func TestCheckSNMPv3_RetriesOnDroppedPacket(t *testing.T) {
	engineID := []byte{0x80, 0x00, 0x1f, 0x88, 0x80, 0x11, 0x22, 0x33, 0x44}
	const oid = "1.3.6.1.2.1.1.1.0"
	v3 := snmpV3Config{
		User:      "retryuser",
		SecLevel:  "authPriv",
		AuthProto: "SHA256",
		AuthPass:  "retry-auth-pass",
		PrivProto: "AES",
		PrivPass:  "retry-priv-pass",
	}

	startFlaky := func(dropDiscovery, dropGet int32) (host, port string, discSeen, getSeen *atomic.Int32, stop func()) {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		const boots int64 = 3
		const etime int64 = 999
		discSeen = &atomic.Int32{}
		getSeen = &atomic.Int32{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			buf := make([]byte, 4096)
			for {
				n, addr, err := pc.ReadFrom(buf)
				if err != nil {
					return
				}
				raw := append([]byte(nil), buf[:n]...)
				req, err := decodeSNMPv3Packet(raw, v3, false)
				if err != nil {
					continue
				}
				if len(req.USM.EngineID) == 0 {
					if discSeen.Add(1) <= dropDiscovery {
						continue // drop packet
					}
					repPDU, err := encodeScopedPDU(engineID, "", snmpPDUReport, int32(req.RequestID), 0, 0, "1.3.6.1.6.3.15.1.1.4.0", encodeBERInt(1))
					if err != nil {
						continue
					}
					rep := encodeSNMPv3Raw(int32(req.MsgID), 0x00, snmpUSMParams{EngineID: engineID, EngineBoots: boots, EngineTime: etime}, repPDU)
					_, _ = pc.WriteTo(rep, addr)
					continue
				}
				if getSeen.Add(1) <= dropGet {
					continue // drop packet
				}
				respPlain, err := encodeScopedPDU(req.ContextEngineID, req.ContextName, snmpPDUGetResponse, int32(req.RequestID), 0, 0, oid, encodeBERTLV(asn1OctetString, []byte("RETRIED-OK")))
				if err != nil {
					continue
				}
				authKul, macLen, _ := snmpDeriveLocalizedKey(v3.AuthPass, engineID, v3.AuthProto)
				privKul, _, _ := snmpDeriveLocalizedKey(v3.PrivPass, engineID, v3.AuthProto)
				ct, pp, _ := snmpEncryptScopedPDU(v3.PrivProto, privKul, boots, etime, respPlain)
				usm := snmpUSMParams{
					EngineID:    engineID,
					EngineBoots: boots,
					EngineTime:  etime,
					UserName:    v3.User,
					AuthParams:  make([]byte, macLen),
					PrivParams:  pp,
				}
				respMsg := encodeSNMPv3Raw(int32(req.MsgID), snmpFlagAuth|snmpFlagPriv, usm, encodeBERTLV(asn1OctetString, ct))
				_ = signSNMPv3Message(respMsg, authKul, v3.AuthProto)
				_, _ = pc.WriteTo(respMsg, addr)
			}
		}()
		h, p, _ := net.SplitHostPort(pc.LocalAddr().String())
		return h, p, discSeen, getSeen, func() {
			_ = pc.Close()
			<-done
		}
	}

	r := loopbackRunner()

	// Drop first discovery packet AND first GET packet -> succeeds with -r 2.
	h, p, discSeen, getSeen, stop := startFlaky(1, 1)
	defer stop()
	res := r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-P", "3", "-H", h, "-p", p, "-o", oid, "-r", "2",
			"-U", v3.User, "-L", v3.SecLevel, "-a", v3.AuthProto, "-A", v3.AuthPass, "-x", v3.PrivProto, "-X", v3.PrivPass,
		},
		Timeout: 2 * time.Second,
	})
	if res.ExitCode != 0 || !strings.Contains(res.Output, "RETRIED-OK") {
		t.Fatalf("expected SNMPv3 retry to recover from dropped discovery+GET packets, got %+v (disc=%d get=%d)", res, discSeen.Load(), getSeen.Load())
	}
	if discSeen.Load() < 2 || getSeen.Load() < 2 {
		t.Fatalf("expected >=2 discovery and >=2 GET attempts, got disc=%d get=%d", discSeen.Load(), getSeen.Load())
	}

	// With -r 0, dropping the first GET packet must fail rather than retrying.
	h2, p2, _, getSeen2, stop2 := startFlaky(0, 1)
	defer stop2()
	resNoRetry := r.Execute(context.Background(), domain.CheckRequest{
		CommandArgs: []string{
			"builtin://check_snmp", "-P", "3", "-H", h2, "-p", p2, "-o", oid, "-r", "0",
			"-U", v3.User, "-L", v3.SecLevel, "-a", v3.AuthProto, "-A", v3.AuthPass, "-x", v3.PrivProto, "-X", v3.PrivPass,
		},
		Timeout: 300 * time.Millisecond,
	})
	if resNoRetry.ExitCode != 2 || getSeen2.Load() != 1 {
		t.Fatalf("expected -r 0 to send exactly 1 GET and fail CRITICAL, got %+v getSeen=%d", resNoRetry, getSeen2.Load())
	}
}
