// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/memlimit"
)

// configReadDeadline bounds how long /rpc/config may stream a large 250k-service
// configuration push over WAN/slow links, overriding tighter per-server ReadTimeouts.
const configReadDeadline = 2 * time.Minute

// The compiled configuration of a large site takes hundreds of megabytes as JSON, but it repeats
// itself so much that gzip divides it by fifty. What travels is therefore compressed, and neither
// side ever holds the whole text: it is encoded and decoded as it flows.

// maxConfigBytes caps a configuration once decompressed. It is at least ten times what 250,000
// services need, and grows with the memory. What travels stays under LargeBodyLimit.
func maxConfigBytes() int64 { return max(2<<30, memlimit.Budget()) }

var (
	// Both keep the format of encoding/json, which older daemons speak.
	streamEncodeOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsontext.EscapeForHTML(false))
	streamDecodeOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false))
)

// DecodeConfig decodes the configuration an Arbiter pushes. Unlike DecodeJSONWithLimit, it
// accepts much more once decompressed than what may travel.
func DecodeConfig(w http.ResponseWriter, r *http.Request, dst *PushConfigRequest) error {
	return decodeConfig(w, r, dst, LargeBodyLimit(), maxConfigBytes())
}

func decodeConfig(w http.ResponseWriter, r *http.Request, dst *PushConfigRequest, maxBody, maxDecoded int64) error {
	if r == nil || r.Body == nil {
		return errors.New("invalid json payload: empty request body")
	}
	if w != nil {
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(configReadDeadline)) //nolint:errcheck // ResponseWriter may not support deadlines (e.g. httptest.ResponseRecorder)
	}
	defer r.Body.Close()
	var reader io.Reader = http.MaxBytesReader(w, r.Body, maxBody)
	if isGzip(r.Header) {
		gz, err := acquireGzipReader(reader)
		if err != nil {
			return fmt.Errorf("invalid gzip payload: %w", err)
		}
		defer releaseGzipReader(gz)
		reader = &boundedReader{r: gz, remaining: maxDecoded, limit: maxDecoded}
	}
	if err := jsonv2.UnmarshalRead(reader, dst, streamDecodeOptions); err != nil {
		return fmt.Errorf("invalid json payload: %w", err)
	}
	return nil
}

func isGzip(h http.Header) bool {
	return strings.EqualFold(strings.TrimSpace(h.Get("Content-Encoding")), "gzip")
}

type byteCountWriter struct {
	w io.Writer
	n int64
}

func (c *byteCountWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// encodeGzip writes v as compressed JSON.
func encodeGzip(w io.Writer, v any) error {
	_, err := encodeGzipCounted(w, v)
	return err
}

// encodeGzipCounted writes v as compressed JSON and returns the uncompressed byte count.
func encodeGzipCounted(w io.Writer, v any) (int64, error) {
	gz := acquireGzipWriter(w)
	defer releaseGzipWriter(gz)
	cw := &byteCountWriter{w: gz}
	if err := jsonv2.MarshalWrite(cw, v, streamEncodeOptions); err != nil {
		return cw.n, err
	}
	return cw.n, gz.Close()
}

// StreamJSON answers with v without ever holding its whole text, for answers as large as the
// configuration. An error once the answer has started cuts the connection, so that nobody takes
// the beginning for the whole.
func StreamJSON(w http.ResponseWriter, r *http.Request, v any) {
	w.Header().Set("Content-Type", "application/json")
	var err error
	if acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		err = encodeGzip(w, v)
	} else {
		err = jsonv2.MarshalWrite(w, v, streamEncodeOptions)
	}
	if err != nil {
		panic(http.ErrAbortHandler)
	}
}

// GetCompressed returns the JSON found at url, still compressed: see ReadCompressed.
func (c *Client) GetCompressed(ctx context.Context, url string) ([]byte, error) {
	var body compressedBody
	if err := c.doJSON(ctx, http.MethodGet, url, nil, &body); err != nil {
		return nil, err
	}
	return body.data, nil
}

// compressedBody receives an answer without decoding it.
type compressedBody struct{ data []byte }

func (b *compressedBody) readFrom(resp *http.Response) error {
	var out bytes.Buffer
	if isGzip(resp.Header) {
		if _, err := io.Copy(&out, http.MaxBytesReader(nil, resp.Body, LargeBodyLimit())); err != nil {
			return err
		}
	} else {
		gz := acquireGzipWriter(&out)
		defer releaseGzipWriter(gz)
		if _, err := io.Copy(gz, http.MaxBytesReader(nil, resp.Body, maxConfigBytes())); err != nil {
			return err
		}
		if err := gz.Close(); err != nil {
			return err
		}
	}
	b.data = bytes.Clone(out.Bytes()) // out may have grown to twice what it holds
	return nil
}

// ReadCompressed decompresses what GetCompressed returned.
func ReadCompressed(data []byte) (io.ReadCloser, error) {
	gz, err := acquireGzipReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid gzip payload: %w", err)
	}
	limit := maxConfigBytes()
	return &compressedReader{Reader: &boundedReader{r: gz, remaining: limit, limit: limit}, release: func() { releaseGzipReader(gz) }}, nil
}

type compressedReader struct {
	io.Reader
	release func()
}

func (r *compressedReader) Close() error {
	r.release()
	r.Reader, r.release = bytes.NewReader(nil), func() {}
	return nil
}
