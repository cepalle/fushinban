// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestReceiver_PushConfigClonesHostRoutes(t *testing.T) {
	d, err := New(Options{
		Name:   "recv-clone",
		Token:  "tok",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]string{"h1": "http://127.0.0.1:9001"}
	body, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash:  "cfg1",
		Active:      true,
		LeaderEpoch: 1,
		Peers:       rpc.PeerDirectory{HostRoutes: routes},
	})
	req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(body))
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	rec := httptest.NewRecorder()
	d.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	routes["h1"] = "http://mutated"
	d.mu.RLock()
	got := d.hostRoutes["h1"]
	d.mu.RUnlock()
	if got != "http://127.0.0.1:9001" {
		t.Fatalf("expected cloned hostRoutes, got %q", got)
	}
}

func TestReceiver_ProcessSpoolFileQuarantinesOnScannerError(t *testing.T) {
	d, err := New(Options{
		Name:   "recv-quarantine",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	procPath := filepath.Join(dir, "shinken.cmd.processing")
	// Exceed bufio.Scanner's 4 MiB max token size.
	oversized := strings.Repeat("A", 5*1024*1024)
	if err := os.WriteFile(procPath, []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}
	d.processSpoolFile(context.Background(), procPath)
	if _, err := os.Stat(procPath); !os.IsNotExist(err) {
		t.Fatalf("expected oversized procPath quarantined/removed, stat err=%v", err)
	}
	if _, err := os.Stat(procPath + ".deadletter"); err != nil {
		t.Fatalf("expected quarantined .deadletter file, err=%v", err)
	}
}
