// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
)

type endlessNoNewlineReader struct {
	readBytes int64
}

func (r *endlessNoNewlineReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'A'
	}
	r.readBytes += int64(len(p))
	return len(p), nil
}

func TestReadRESPReply_LineCapPreventsOOM(t *testing.T) {
	src := &endlessNoNewlineReader{}
	br := bufio.NewReaderSize(io.LimitReader(src, maxHTTPCheckBodyBytes+64<<10), 8192)
	_, _, err := readRESPReply(br)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected RESP reply line cap error, got err=%v", err)
	}
	if src.readBytes > maxRESPLineBytes+16<<10 {
		t.Fatalf("readRESPReply read too many bytes (%d) before enforcing 64 KiB line cap", src.readBytes)
	}
}

func TestCheckRedis_RejectsRunawayNonNewlineStreamWithoutOOM(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var totalSent atomic.Int64
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// Drain the small PING command so client doesn't block writing.
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		var reqBuf [128]byte
		_, _ = conn.Read(reqBuf[:])

		// Flood continuous non-newline bytes until the client rejects and closes.
		chunk := make([]byte, 8192)
		for i := range chunk {
			chunk[i] = 'X'
		}
		_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		for range 512 { // up to 4 MiB if client didn't bound it
			n, wErr := conn.Write(chunk)
			totalSent.Add(int64(n))
			if wErr != nil {
				return
			}
		}
	}()

	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r := loopbackRunner()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res := r.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_redis -H %s -p %s --mode ping", host, port),
	})
	if res.ExitCode != 2 {
		t.Fatalf("expected CRITICAL (2) on runaway non-newline Redis stream, got %+v", res)
	}
	if !strings.Contains(res.Output, "REDIS CRITICAL") {
		t.Fatalf("unexpected check_redis output: %q", res.Output)
	}
	<-serverDone
}

func TestLoadGCPServiceAccount_PrecomputesKeyFingerprint(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	dir := t.TempDir()
	saPath := filepath.Join(dir, "sa.json")
	raw, err := json.Marshal(gcpServiceAccount{
		ClientEmail: "svc@proj.iam.gserviceaccount.com",
		PrivateKey:  pemStr,
		ProjectID:   "proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(saPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	env := PluginEnv{
		Policy:         netguard.DefaultStrictPolicy(),
		CredentialsDir: dir,
		cloudCache:     newCloudPluginCache(),
	}
	parsed, err := loadGCPServiceAccount(env, "sa.json")
	if err != nil {
		t.Fatalf("loadGCPServiceAccount: %v", err)
	}
	wantSum := sha256.Sum256([]byte(pemStr))
	wantFP := hex.EncodeToString(wantSum[:])
	if parsed.keyFingerprint != wantFP {
		t.Fatalf("keyFingerprint=%q, want %q", parsed.keyFingerprint, wantFP)
	}
	cached, err := loadGCPServiceAccount(env, "sa.json")
	if err != nil {
		t.Fatalf("cached loadGCPServiceAccount: %v", err)
	}
	if cached.keyFingerprint != wantFP || cached.privKey != parsed.privKey {
		t.Fatalf("expected cached keyFingerprint and privKey reuse")
	}
}
