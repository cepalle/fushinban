// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type failingTail struct{}

func (failingTail) MarshalJSON() ([]byte, error) {
	return nil, errors.New("boom pre-header")
}

// failAfterWriter is an http.ResponseWriter that succeeds up to failAfter bytes
// and fails subsequent Write calls, simulating a mid-stream transport failure
// after HTTP headers have already been flushed.
type failAfterWriter struct {
	hdr       http.Header
	status    int
	buf       bytes.Buffer
	failAfter int
	failed    bool
}

func (f *failAfterWriter) Header() http.Header {
	if f.hdr == nil {
		f.hdr = make(http.Header)
	}
	return f.hdr
}

func (f *failAfterWriter) WriteHeader(code int) {
	if f.status == 0 {
		f.status = code
	}
}

func (f *failAfterWriter) Write(p []byte) (int, error) {
	if f.status == 0 {
		f.status = http.StatusOK
	}
	if f.failed {
		return 0, errors.New("broken pipe")
	}
	rem := f.failAfter - f.buf.Len()
	if rem <= 0 {
		f.failed = true
		return 0, errors.New("broken pipe")
	}
	if len(p) <= rem {
		return f.buf.Write(p)
	}
	n, _ := f.buf.Write(p[:rem])
	f.failed = true
	return n, errors.New("broken pipe")
}

func TestWriteJSONForRequest_MidStreamErrorAbortsInsteadOfTruncatedGzip(t *testing.T) {
	// Payload large enough (>64 KiB incompressible-ish / multi-block) to flush through
	// gzipThresholdWriter (>4 KiB) and trigger a mid-stream write error after tw.started == true.
	var sb strings.Builder
	for i := range 4000 {
		sb.WriteString("k")
		sb.WriteByte(byte('a' + (i % 26)))
		sb.WriteByte(byte('0' + ((i * 7) % 10)))
		sb.WriteByte(byte('A' + ((i * 13) % 26)))
	}
	payload := map[string]string{"blob": sb.String()}

	for _, acceptEnc := range []string{"gzip", ""} {
		name := "plain"
		if acceptEnc != "" {
			name = "gzip"
		}
		t.Run(name+"_panics_ErrAbortHandler_without_closing_gzip", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/rpc/test", nil)
			if acceptEnc != "" {
				req.Header.Set("Accept-Encoding", acceptEnc)
			}
			// Fail after writing 200 bytes to underlying writer: gzip header + partial compressed
			// stream has been sent (tw.started == true), then transport breaks mid-stream.
			fw := &failAfterWriter{failAfter: 200}

			var panicked any
			func() {
				defer func() { panicked = recover() }()
				WriteJSONForRequest(fw, req, http.StatusOK, payload)
			}()
			if err, ok := panicked.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
				t.Fatalf("expected panic(http.ErrAbortHandler) on mid-stream write error, got %v", panicked)
			}
			if acceptEnc != "" {
				if fw.Header().Get("Content-Encoding") != "gzip" {
					t.Fatalf("expected gzip Content-Encoding header, got %q", fw.Header().Get("Content-Encoding"))
				}
				// Verify the truncated gzip stream was NOT closed cleanly with a valid trailer.
				gr, err := gzip.NewReader(bytes.NewReader(fw.buf.Bytes()))
				if err == nil {
					_, readErr := io.ReadAll(gr)
					_ = gr.Close()
					if readErr == nil {
						t.Fatal("truncated gzip stream decoded cleanly without error; gzip.Close must not run on abort")
					}
				}
			}
		})
	}
}

func TestWriteJSONForRequest_PreHeaderErrorReturns500(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/rpc/test", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()

	WriteJSONForRequest(rec, req, http.StatusOK, failingTail{})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 on pre-header encode failure, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDecodeResponseBody_ReturnsMaxBytesErrorWhenOversized(t *testing.T) {
	bigResp := map[string]string{"blob": strings.Repeat("x", 8192)}

	for _, gz := range []bool{false, true} {
		name := "plain"
		if gz {
			name = "gzip"
		}
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if gz {
					WriteJSONForRequest(w, r, http.StatusOK, bigResp)
				} else {
					WriteJSON(w, http.StatusOK, bigResp)
				}
			}))
			defer srv.Close()

			cli := newClient(t, ClientOptions{})
			var out map[string]string
			_, _, err := cli.doJSONWithOptions(context.Background(), http.MethodGet, srv.URL+"/rpc/big", nil, &out, nil, 1024, false)
			if err == nil {
				t.Fatal("expected oversized response error, got nil")
			}
			var maxErr *http.MaxBytesError
			if !errors.As(err, &maxErr) {
				t.Fatalf("expected *http.MaxBytesError, got %T: %v", err, err)
			}
			if maxErr.Limit != 1024 {
				t.Fatalf("expected Limit=1024, got %d", maxErr.Limit)
			}
		})
	}
}

func TestPushConfig_CountsRawBytesSent(t *testing.T) {
	req := configPush(500)
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		t.Fatal(err)
	}
	wantRaw := int64(plain.Len())

	srv, got, _ := received(t, LargeBodyLimit(), 4*wantRaw)
	cli := newClient(t, ClientOptions{GzipRequests: true})

	if err := cli.PushConfig(context.Background(), srv.URL, req); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}
	if got.ConfigHash != req.ConfigHash {
		t.Fatalf("unexpected decoded config hash: %q", got.ConfigHash)
	}

	rawSent := cli.rawBytesSent.Load()
	wireSent := cli.bytesSent.Load()
	// encodeConfig emits compact JSON without trailing newline (len == wantRaw - 1).
	if rawSent < wantRaw-1 {
		t.Fatalf("expected rawBytesSent >= %d, got %d", wantRaw-1, rawSent)
	}
	if wireSent <= 0 || wireSent >= rawSent {
		t.Fatalf("expected compressed wire bytesSent (0 < %d < %d)", wireSent, rawSent)
	}
}

type slowChunkReader struct {
	data  []byte
	off   int
	chunk int
	delay time.Duration
}

func (s *slowChunkReader) Read(p []byte) (int, error) {
	if s.off >= len(s.data) {
		return 0, io.EOF
	}
	time.Sleep(s.delay)
	n := min(len(p), s.chunk, len(s.data)-s.off)
	copy(p[:n], s.data[s.off:s.off+n])
	s.off += n
	return n, nil
}

func TestDecodeConfig_ExtendsServerReadDeadline(t *testing.T) {
	req := configPush(20)
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var got PushConfigRequest
	srv := &http.Server{
		ReadTimeout: 120 * time.Millisecond,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := DecodeConfig(w, r, &got); err != nil {
				WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			WriteOK(w)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	// Stream body in 4 chunks spaced 60ms apart (~240ms total > 120ms server ReadTimeout).
	chunk := max(len(raw)/4, 1)
	slowBody := &slowChunkReader{data: raw, chunk: chunk, delay: 60 * time.Millisecond}
	httpReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+ln.Addr().String()+"/rpc/config", slowBody)
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("slow PushConfig failed against short ReadTimeout server: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 after read deadline extension, got %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	if got.ConfigHash != req.ConfigHash {
		t.Fatalf("decoded config hash %q != %q", got.ConfigHash, req.ConfigHash)
	}
}
