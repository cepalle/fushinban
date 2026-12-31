// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func configPush(services int) PushConfigRequest {
	age := 90 * time.Second
	slice := &domain.RealmConfigSlice{Hosts: []domain.Host{{Name: "web <1>", CheckInterval: 5 * time.Minute}}}
	for i := range services {
		slice.Services = append(slice.Services, domain.Service{
			HostName: "web <1>", Description: fmt.Sprintf("Disk %d", i), CheckCommand: "check_disk!80!90",
			CheckInterval: time.Minute, CustomVars: map[string]string{"_NOTE": strings.Repeat("a long note ", 40)},
		})
	}
	return PushConfigRequest{ConfigHash: "h", Active: true, Slice: slice, MaxCheckResultFileAge: &age}
}

func newClient(t *testing.T, opts ClientOptions) *Client {
	t.Helper()
	cli, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	return cli
}

// received returns a server that decodes the pushes it gets under the given limits.
func received(t *testing.T, maxBody, maxDecoded int64) (srv *httptest.Server, got *PushConfigRequest, sent *int64) {
	t.Helper()
	got, sent = new(PushConfigRequest), new(int64)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got, *sent = PushConfigRequest{}, r.ContentLength
		if err := decodeConfig(w, r, got, maxBody, maxDecoded); err != nil {
			status := http.StatusBadRequest
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				status = http.StatusRequestEntityTooLarge
			}
			WriteJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		WriteOK(w)
	}))
	t.Cleanup(srv.Close)
	return srv, got, sent
}

func TestPushConfigMayExceedTheBodyLimitOnceDecompressed(t *testing.T) {
	req := configPush(2000)
	plain, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	maxBody := int64(len(plain) / 4)
	srv, got, sent := received(t, maxBody, int64(2*len(plain)))
	cli := newClient(t, ClientOptions{GzipRequests: true})
	if err := cli.PushConfig(t.Context(), srv.URL, req); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, req) {
		t.Fatal("the configuration changed on the way")
	}
	if *sent <= 0 || *sent > maxBody {
		t.Fatalf("sent %d bytes for %d of configuration", *sent, len(plain))
	}
}

func TestPushConfigStaysReadableByOlderDaemons(t *testing.T) {
	req := configPush(3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got PushConfigRequest
		if err := DecodeJSONWithLimit(w, r, &got, LargeMaxRPCBodyBytes); err != nil || !reflect.DeepEqual(got, req) {
			http.Error(w, fmt.Sprint(err), http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	for _, gz := range []bool{true, false} {
		if err := newClient(t, ClientOptions{GzipRequests: gz}).PushConfig(t.Context(), srv.URL, req); err != nil {
			t.Fatalf("gzip=%v: %v", gz, err)
		}
	}
}

func TestDecodeConfigKeepsItsLimits(t *testing.T) {
	req := configPush(2000)
	plain, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(len(plain))
	for name, tc := range map[string]struct {
		gzip                bool
		maxBody, maxDecoded int64
		refused             bool
	}{
		"plain":            {false, 2 * size, 2 * size, false},
		"plain too large":  {false, size / 2, 2 * size, true},
		"decompresses far": {true, size, size / 2, true},
	} {
		srv, got, _ := received(t, tc.maxBody, tc.maxDecoded)
		err := newClient(t, ClientOptions{GzipRequests: tc.gzip}).PushConfig(t.Context(), srv.URL, req)
		switch {
		case tc.refused && !IsHTTPStatus(err, http.StatusRequestEntityTooLarge):
			t.Errorf("%s: want 413, got %v", name, err)
		case !tc.refused && (err != nil || !reflect.DeepEqual(*got, req)):
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDecodeConfigRefusesWhatIsNotAConfiguration(t *testing.T) {
	for name, body := range map[string]string{"empty": "", "cut": `{"config_hash":"h"`, "wrong type": `{"active":"yes"}`} {
		var got PushConfigRequest
		r := httptest.NewRequest(http.MethodPost, "/rpc/config", strings.NewReader(body))
		if err := DecodeConfig(httptest.NewRecorder(), r, &got); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/rpc/config", strings.NewReader("not gzip"))
	r.Header.Set("Content-Encoding", "gzip")
	if err := DecodeConfig(httptest.NewRecorder(), r, &PushConfigRequest{}); err == nil {
		t.Error("bad gzip accepted")
	}
}

func TestGetCompressedWhateverTheServerSends(t *testing.T) {
	want := map[string]any{"hosts": []any{"<web>", strings.Repeat("x", 10_000)}}
	for name, serve := range map[string]http.HandlerFunc{
		"streamed":        func(w http.ResponseWriter, r *http.Request) { StreamJSON(w, r, want) },
		"older, not gzip": func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, want) },
	} {
		srv := httptest.NewServer(serve)
		data, err := newClient(t, ClientOptions{}).GetCompressed(t.Context(), srv.URL)
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(data) > 1000 {
			t.Errorf("%s: %d bytes are not compressed", name, len(data))
		}
		r, err := ReadCompressed(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		plain, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(plain, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %.80s, %v", name, plain, err)
		}
	}
}

func TestStreamJSONCutsAnAnswerItCannotFinish(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		StreamJSON(w, r, []any{strings.Repeat("x", 1<<20), func() {}})
	}))
	defer srv.Close()
	if data, err := newClient(t, ClientOptions{}).GetCompressed(t.Context(), srv.URL); err == nil {
		t.Fatalf("a partial answer was accepted: %d bytes", len(data))
	}
}

func TestStreamJSONWithoutGzip(t *testing.T) {
	rec := httptest.NewRecorder()
	StreamJSON(rec, httptest.NewRequest(http.MethodGet, "/", http.NoBody), map[string]int{"b": 2, "a": 1})
	if got := bytes.TrimSpace(rec.Body.Bytes()); string(got) != `{"a":1,"b":2}` || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("got %s, %v", got, rec.Header())
	}
}
