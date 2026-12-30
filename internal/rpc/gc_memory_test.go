// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"
)

type trackedGzipSource struct {
	r   io.Reader
	pad [64]byte
}

func (t *trackedGzipSource) Read(p []byte) (int, error) {
	return t.r.Read(p)
}

func TestReleaseGzipReader_DetachesDecompressorReader(t *testing.T) {
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write([]byte(`{"hello":"world"}`)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := gzBuf.Bytes()

	collected := make(chan struct{})
	run := func() *gzip.Reader {
		src := &trackedGzipSource{r: bytes.NewReader(compressed)}
		runtime.AddCleanup(src, func(done chan struct{}) {
			close(done)
		}, collected)

		gr, err := acquireGzipReader(src)
		if err != nil {
			t.Fatalf("acquireGzipReader: %v", err)
		}
		got, err := io.ReadAll(gr)
		if err != nil {
			t.Fatalf("read gzip: %v", err)
		}
		if string(got) != `{"hello":"world"}` {
			t.Fatalf("unexpected decoded payload: %q", string(got))
		}
		releaseGzipReader(gr)
		return gr
	}

	// Keep gr alive across GC cycles so the ONLY way src can be collected is if
	// releaseGzipReader successfully reset both gr.r and gr.decompressor onto emptyGzipBytes.
	gr := run()

	deadline := time.Now().Add(3 * time.Second)
	for {
		runtime.GC()
		select {
		case <-collected:
			goto done
		default:
			if time.Now().After(deadline) {
				runtime.KeepAlive(gr)
				t.Fatal("tracked source reader was NOT garbage-collected while pooled gzip.Reader stayed alive; decompressor still pins reader")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
done:
	runtime.KeepAlive(gr)

	// Ensure a recycled reader from the pool still decompresses subsequent payloads cleanly.
	gr2, err := acquireGzipReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("re-acquire gzip reader: %v", err)
	}
	got2, err := io.ReadAll(gr2)
	releaseGzipReader(gr2)
	if err != nil || string(got2) != `{"hello":"world"}` {
		t.Fatalf("reused gzip reader failed: got=%q err=%v", string(got2), err)
	}
}

func TestReloadableTLS_CachesServerConfigAcrossHandshakesAndReloads(t *testing.T) {
	pki := generateTestPKI(t)
	rel, err := NewReloadableTLSConfig(TLSConfig{
		CertFile: pki.serverCertFile,
		KeyFile:  pki.serverKeyFile,
		CAFile:   pki.caFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	srvTLS, err := rel.ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	strictTLS, err := rel.StrictServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}

	c1, err := srvTLS.GetConfigForClient(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := srvTLS.GetConfigForClient(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if c1 != c2 {
		t.Fatal("expected cached server *tls.Config pointer reuse between reloads")
	}

	sc1, err := strictTLS.GetConfigForClient(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if sc1 == c1 || sc1.ClientAuth != tls.RequireAndVerifyClientCert || c1.ClientAuth != tls.VerifyClientCertIfGiven {
		t.Fatalf("unexpected auth modes: normal=%v strict=%v", c1.ClientAuth, sc1.ClientAuth)
	}

	if err := rel.Reload(); err != nil {
		t.Fatal(err)
	}
	c3, err := srvTLS.GetConfigForClient(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if c3 == c1 {
		t.Fatal("expected Reload() to rebuild cached server *tls.Config")
	}

	// Concurrent GetConfigForClient + Reload must be race-free.
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for range 10 {
				if idx%4 == 0 {
					_ = rel.Reload()
					continue
				}
				cfg, gErr := srvTLS.GetConfigForClient(&tls.ClientHelloInfo{})
				if gErr != nil || cfg == nil {
					t.Errorf("GetConfigForClient failed: cfg=%v err=%v", cfg, gErr)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestWriteJSONForRequest_NoGzipShortCircuit(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/rpc/ping", nil)
	rec := httptest.NewRecorder()
	WriteJSONForRequest(rec, req, http.StatusCreated, map[string]string{"expr": "a < b & c > d"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("got status %d, want 201", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("unexpected Content-Encoding: %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected Content-Type: %q", rec.Header().Get("Content-Type"))
	}
	if got := rec.Body.String(); got != "{\"expr\":\"a < b & c > d\"}\n" {
		t.Fatalf("expected unescaped JSON body, got %q", got)
	}
}
