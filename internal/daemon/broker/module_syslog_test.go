// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestSyslogModule_UDPAndTCP(t *testing.T) {
	ts := time.Unix(1700000200, 0).UTC()
	brok := mustBrok(t, 1, domain.BrokStateHistory, ts, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "api-1",
		ServiceDesc: "HTTP",
		State:       "CRITICAL",
		StateType:   domain.StateHard,
		Attempt:     3,
		Output:      "502 bad gateway",
		OccurredAt:  ts,
	})

	// UDP RFC 5424
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer func() { _ = pc.Close() }()

	udpMod := &syslogModule{}
	if err := udpMod.Init(context.Background(), map[string]any{
		"network":        "udp",
		"addr":           pc.LocalAddr().String(),
		"format":         "rfc5424",
		"facility":       16,
		"app_name":       "fushinban-test",
		"hostname":       "broker-1",
		"allow_loopback": true,
	}); err != nil {
		t.Fatalf("init syslog udp: %v", err)
	}
	defer func() { _ = udpMod.Close() }()

	if err := udpMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("send syslog udp: %v", err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read udp syslog: %v", err)
	}
	gotUDP := string(buf[:n])
	// facility 16 (local0) * 8 + severity 3 (err) = 131
	if !strings.HasPrefix(gotUDP, "<131>1 ") || !strings.Contains(gotUDP, "broker-1 fushinban-test") || !strings.Contains(gotUDP, "SERVICE ALERT: api-1;HTTP;CRITICAL;HARD;3;502 bad gateway") {
		t.Fatalf("unexpected RFC5424 UDP message: %q", gotUDP)
	}

	// TCP RFC 3164
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer func() { _ = ln.Close() }()

	gotTCPCh := make(chan string, 1)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, _ := bufio.NewReader(conn).ReadString('\n')
		gotTCPCh <- line
	}()

	tcpMod := &syslogModule{}
	if err := tcpMod.Init(context.Background(), map[string]any{
		"network":        "tcp",
		"addr":           ln.Addr().String(),
		"format":         "rfc3164",
		"facility":       16,
		"app_name":       "fushinban-tcp",
		"hostname":       "broker-2",
		"allow_loopback": true,
	}); err != nil {
		t.Fatalf("init syslog tcp: %v", err)
	}
	defer func() { _ = tcpMod.Close() }()

	if err := tcpMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("send syslog tcp: %v", err)
	}
	select {
	case gotTCP := <-gotTCPCh:
		if !strings.HasPrefix(gotTCP, "<131>") || !strings.Contains(gotTCP, "broker-2 fushinban-tcp[") || !strings.Contains(gotTCP, "502 bad gateway") {
			t.Fatalf("unexpected RFC3164 TCP message: %q", gotTCP)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TCP syslog message")
	}
}
