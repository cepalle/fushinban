// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func TestReceiver_PushConfigSharesImmutableHostRoutesWithoutRedundantCopy(t *testing.T) {
	d, err := New(Options{
		Name:   "recv-share-routes",
		Token:  "tok",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := d.Handler()

	push := func(routes map[string]string, hash string) {
		t.Helper()
		body, _ := json.Marshal(rpc.PushConfigRequest{
			ConfigHash:  hash,
			Active:      true,
			LeaderEpoch: 1,
			Peers:       rpc.PeerDirectory{HostRoutes: routes},
		})
		req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(body))
		req.Header.Set(rpc.TokenHeader, "tok")
		req.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PushConfig %s: %d %s", hash, rec.Code, rec.Body.String())
		}
	}

	push(map[string]string{"h1": "http://127.0.0.1:9001"}, "c1")
	snap1 := d.routes.Load()
	d.mu.RLock()
	ptrField1 := reflect.ValueOf(d.hostRoutes).Pointer()
	d.mu.RUnlock()
	ptrSnap1 := reflect.ValueOf(snap1.hostRoutes).Pointer()
	if ptrField1 != ptrSnap1 {
		t.Fatalf("expected d.hostRoutes and routingSnapshot.hostRoutes to share the same map without redundant copy")
	}

	// Subsequent push with HostRoutes == nil must reuse the existing routingSnapshot.hostRoutes map!
	push(nil, "c2")
	snap2 := d.routes.Load()
	ptrSnap2 := reflect.ValueOf(snap2.hostRoutes).Pointer()
	if ptrSnap2 != ptrSnap1 || snap2.hostRoutes["h1"] != "http://127.0.0.1:9001" {
		t.Fatalf("expected nil HostRoutes push to reuse existing hostRoutes map, got %+v", snap2.hostRoutes)
	}
}
