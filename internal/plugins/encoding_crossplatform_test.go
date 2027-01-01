// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

func TestCheckHTTP_NonUTF8CharsetDecoding(t *testing.T) {
	// Serve ISO-8859-15 body: "Système opérationnel 10€" (è=0xE8, é=0xE9, €=0xA4)
	iso15Body := []byte{'S', 'y', 's', 't', 0xE8, 'm', 'e', ' ', 'o', 'p', 0xE9, 'r', 'a', 't', 'i', 'o', 'n', 'n', 'e', 'l', ' ', '1', '0', 0xA4}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=ISO-8859-15")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(iso15Body)
	}))
	defer srv.Close()

	p := netguard.MonitoringPolicy()
	p.AllowLoopback = true
	runner := NewHybridRunner(WithNetPolicy(p))
	res := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + ` -s "Système opérationnel 10€"`,
		Timeout:     5 * time.Second,
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected HTTP OK matching decoded ISO-8859-15 substring, got code=%d out=%q", res.ExitCode, res.Output)
	}
}

func TestCheckSNMP_Windows1252OctetStringAndBinaryMAC(t *testing.T) {
	// Windows-1252 French SNMP string: "Disque C:\ - Système"
	win1252 := []byte{'D', 'i', 's', 'q', 'u', 'e', ' ', 'C', ':', '\\', ' ', '-', ' ', 'S', 'y', 's', 't', 0xE8, 'm', 'e'}
	got := formatSNMPOctetString(win1252)
	if got != `Disque C:\ - Système` {
		t.Fatalf("expected decoded Windows-1252 SNMP string, got %q", got)
	}
	mac := []byte{0x00, 0x1a, 0x2b, 0x3c, 0x4d, 0x5e}
	if macOut := formatSNMPOctetString(mac); macOut != "0x001a2b3c4d5e" {
		t.Fatalf("expected hex for binary MAC, got %q", macOut)
	}
}

func TestCheckNRPE_Windows1252AndCP850BufferDecoding(t *testing.T) {
	// Simulate Windows NSClient++ returning Windows-1252 output with accented drive perfdata.
	win1252Buf := string([]byte{'O', 'K', ' ', '-', ' ', 'M', 0xE9, 'm', 'o', 'i', 'r', 'e', ' ', '6', '4', '%', ' ', '|', ' ', '\'', 'C', ':', '\\', ' ', 'u', 't', 'i', 'l', 'i', 's', 0xE9, '\'', '=', '6', '4', ',', '5', '%', ';', '8', '0', ';', '9', '0'})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		conn, errAccept := ln.Accept()
		if errAccept != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		var reqRaw [nrpePacketSizeV2]byte
		if _, errRead := io.ReadFull(conn, reqRaw[:]); errRead != nil {
			return
		}
		respRaw, errEnc := encodeNRPEv2Packet(nrpePacketV2{
			Version:    nrpePacketVersion2,
			Type:       nrpePacketResponse,
			ResultCode: 0,
			Buffer:     win1252Buf,
		})
		if errEnc == nil {
			_, _ = conn.Write(respRaw[:])
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	p := netguard.MonitoringPolicy()
	p.AllowLoopback = true
	runner := NewHybridRunner(WithNetPolicy(p))
	res := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: "builtin://check_nrpe -H " + host + " -p " + port + " -n -c check_mem",
		Timeout:     5 * time.Second,
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected NRPE OK, got exit=%d out=%q", res.ExitCode, res.Output)
	}
	if res.Output != "OK - Mémoire 64%" {
		t.Fatalf("expected decoded UTF-8 NRPE output, got %q", res.Output)
	}
	if len(res.Perfdata) != 1 || res.Perfdata[0].Label != `C:\ utilisé` || res.Perfdata[0].Value != 64.5 {
		t.Fatalf("expected parsed Windows perfdata metric, got %+v", res.Perfdata)
	}
}

func TestHybridRunner_CrossPlatformExternalPluginEncodings(t *testing.T) {
	pluginDir := t.TempDir()
	runner := NewHybridRunner(WithAllowedPluginDir(pluginDir))

	// Helper writing a tiny Go-compiled or OS-native script that emits Windows-1252, CP850, and UTF-16LE bytes!
	// Write a raw file fixture for each encoding and have an OS script cat/emit it cleanly on BOTH Windows and Linux.
	win1252Data := []byte{'O', 'K', ' ', '-', ' ', 'D', 'i', 's', 'q', 'u', 'e', ' ', 'C', ':', '\\', ' ', 'u', 't', 'i', 'l', 'i', 's', 0xE9, ' ', '|', ' ', '\'', 'C', ':', '\\', '\'', '=', '7', '2', ',', '5', '%', ';', '8', '0', ';', '9', '0', '\r', '\n'}
	cp850Data := []byte{'O', 'K', ' ', '-', ' ', 'R', 0x82, 'p', 'o', 'n', 's', 'e', ' ', 'o', 'c', 't', 'e', 't', 's', ' ', 'e', 'n', 'v', 'o', 'y', 0x82, 's', ' ', 'r', 'e', 0x87, 'u', 's', '\r', '\n'}
	u16Runes := utf16.Encode([]rune("WARNING - Température élevée: 78°C | temp=78C;70;90\r\n"))
	utf16LEData := []byte{0xFF, 0xFE}
	for _, v := range u16Runes {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], v)
		utf16LEData = append(utf16LEData, b[:]...)
	}

	fWin1252 := filepath.Join(pluginDir, "out_win1252.bin")
	fCP850 := filepath.Join(pluginDir, "out_cp850.bin")
	fUTF16 := filepath.Join(pluginDir, "out_utf16le.bin")
	for p, data := range map[string][]byte{fWin1252: win1252Data, fCP850: cp850Data, fUTF16: utf16LEData} {
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var scriptPath string
	if runtime.GOOS == "windows" {
		scriptPath = filepath.Join(pluginDir, "emit_probe.cmd")
		script := "@echo off\r\ntype \"%~1\"\r\nexit /b %~2\r\n"
		if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		scriptPath = filepath.Join(pluginDir, "emit_probe.sh")
		script := "#!/bin/sh\ncat \"$1\"\nexit \"$2\"\n"
		if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Windows-1252 external plugin output + French decimal perfdata
	res1 := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: `"` + scriptPath + `" "` + fWin1252 + `" 0`,
		Timeout:     5 * time.Second,
	})
	if res1.ExitCode != 0 || res1.Output != `OK - Disque C:\ utilisé` || !utf8.ValidString(res1.Output) {
		t.Fatalf("Win1252 external plugin failed: exit=%d out=%q err=%q", res1.ExitCode, res1.Output, res1.Error)
	}
	if len(res1.Perfdata) != 1 || res1.Perfdata[0].Label != `C:\` || res1.Perfdata[0].Value != 72.5 {
		t.Fatalf("Win1252 perfdata mismatch: %+v", res1.Perfdata)
	}

	// 2. CP850 French OEM console output
	res2 := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: `"` + scriptPath + `" "` + fCP850 + `" 0`,
		Timeout:     5 * time.Second,
	})
	if res2.ExitCode != 0 || res2.Output != "OK - Réponse octets envoyés reçus" {
		t.Fatalf("CP850 external plugin failed: exit=%d out=%q", res2.ExitCode, res2.Output)
	}

	// 3. UTF-16LE BOM output with WARNING exit code 1
	res3 := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: `"` + scriptPath + `" "` + fUTF16 + `" 1`,
		Timeout:     5 * time.Second,
	})
	if res3.ExitCode != 1 || res3.Output != "WARNING - Température élevée: 78°C" {
		t.Fatalf("UTF-16LE external plugin failed: exit=%d out=%q", res3.ExitCode, res3.Output)
	}
	if len(res3.Perfdata) != 1 || res3.Perfdata[0].Label != "temp" || res3.Perfdata[0].Value != 78 {
		t.Fatalf("UTF-16LE perfdata mismatch: %+v", res3.Perfdata)
	}

	// 4. On Windows, also verify direct .ps1 plugin execution via powershell.exe -File!
	if runtime.GOOS == "windows" {
		psScript := filepath.Join(pluginDir, "check_win.ps1")
		// PowerShell 5.1 compatible Unicode accent without backtick-u: use [char]0x00E9
		psContent := "[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\r\n$e = [char]0x00E9\r\nWrite-Output (\"OK - Sonde PowerShell op\" + $e + \"rationnelle | mem=51,2%;80;90\")\r\nexit 0\r\n"
		if err := os.WriteFile(psScript, []byte(psContent), 0o700); err != nil {
			t.Fatal(err)
		}
		resPS := runner.Execute(context.Background(), domain.CheckRequest{
			CommandLine: `"` + psScript + `"`,
			Timeout:     30 * time.Second,
		})
		if resPS.ExitCode != 0 || resPS.Output != "OK - Sonde PowerShell opérationnelle" {
			t.Fatalf("Windows .ps1 plugin failed: exit=%d out=%q err=%q", resPS.ExitCode, resPS.Output, resPS.Error)
		}
		if len(resPS.Perfdata) != 1 || resPS.Perfdata[0].Value != 51.2 {
			t.Fatalf("Windows .ps1 perfdata failed: %+v", resPS.Perfdata)
		}
	}
}

func TestMultiNotifier_SMTPSubjectRFC2047UTF8(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	received := make(chan string, 1)
	go func() {
		conn, errAccept := ln.Accept()
		if errAccept != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		writeLine := func(s string) {
			_, _ = rw.WriteString(s + "\r\n")
			_ = rw.Flush()
		}
		writeLine("220 mock-smtp ready")
		var dataBuf strings.Builder
		inData := false
		for {
			line, errRead := rw.ReadString('\n')
			if errRead != nil {
				break
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if inData {
				if trimmed == "." {
					inData = false
					writeLine("250 OK")
					received <- dataBuf.String()
					continue
				}
				dataBuf.WriteString(line)
				continue
			}
			upper := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
				writeLine("250-mock-smtp")
				writeLine("250 OK")
			case strings.HasPrefix(upper, "MAIL FROM"), strings.HasPrefix(upper, "RCPT TO"):
				writeLine("250 OK")
			case upper == "DATA":
				inData = true
				writeLine("354 End data with <CR><LF>.<CR><LF>")
			case upper == "QUIT":
				writeLine("221 Bye")
				return
			}
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	notifier := NewMultiNotifier(nil, WithNotifierNetPolicy(loopbackWebhookPolicy()))
	res := notifier.Send(context.Background(), domain.NotificationRequest{
		HostName:         "srv-réseau-01",
		ServiceDesc:      "Mémoire",
		State:            "CRITICAL",
		NotificationType: "PROBLEM",
		ContactEmail:     "ops@example.com",
		Output:           "Mémoire saturée à 98%",
		CommandLine:      "builtin://notify_smtp -H " + host + " -p " + port + " -f fushinban@example.com -t ops@example.com",
	})
	if !res.Success {
		t.Fatalf("SMTP send failed: %+v", res)
	}
	select {
	case rawMail := <-received:
		if !strings.Contains(rawMail, "Subject: =?UTF-8?q?") {
			t.Fatalf("expected RFC 2047 UTF-8 encoded Subject header, got:\n%s", rawMail)
		}
		if !strings.Contains(rawMail, "Mémoire saturée à 98%") {
			t.Fatalf("expected UTF-8 body preserved, got:\n%s", rawMail)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for mock SMTP payload")
	}
}
