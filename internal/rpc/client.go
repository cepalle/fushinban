// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	maxRPCResponseBytes = 128 << 20 // 128 MiB cap prevents silent truncation on large retention/config snapshots
	maxPooledReqBufSize = 256 << 10 // Don't retain giant buffers in sync.Pool
)

var rpcReqBufPool = sync.Pool{
	New: func() any {
		b := &bytes.Buffer{}
		b.Grow(1024)
		return b
	},
}

func newPooledTransport(timeout time.Duration) *http.Transport {
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   256,
		MaxConnsPerHost:       512,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: timeout,
		ForceAttemptHTTP2:     true,
	}
}

// ClientOptions configures an RPC Client including optional TLS, role header, and gzip compression.
type ClientOptions struct {
	Token        string
	Timeout      time.Duration
	TLS          TLSConfig
	Role         string
	GzipRequests bool
	GzipMinBytes int
}

// Client sends authenticated JSON requests between Shinken daemons.
type Client struct {
	token        string
	role         string
	gzipRequests bool
	gzipMinBytes int
	httpClient   *http.Client
}

// NewClient constructs a high-throughput pooled RPC Client.
func NewClient(token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Client{
		token: token,
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: newPooledTransport(timeout),
		},
	}
}

// NewClientWithTLS constructs a high-throughput pooled RPC Client configured with optional TLS / mTLS.
func NewClientWithTLS(token string, timeout time.Duration, tlsCfg TLSConfig) (*Client, error) {
	return NewClientWithOptions(ClientOptions{
		Token:   token,
		Timeout: timeout,
		TLS:     tlsCfg,
	})
}

// NewClientWithOptions constructs an RPC Client with full TLS, role, and compression options.
func NewClientWithOptions(opts ClientOptions) (*Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	transport := newPooledTransport(timeout)
	if opts.TLS.Enabled() {
		rel, err := NewReloadableTLSConfig(opts.TLS)
		if err != nil {
			return nil, err
		}
		tc, err := rel.ClientTLSConfig()
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = tc
		if opts.TLS.CAFile != "" && !opts.TLS.InsecureSkipVerify {
			// RFC 6066 omits IP literals from TLS SNI (cs.ServerName == ""). DialTLSContext
			// captures the exact dialed host (DNS or IP) so VerifyConnection validates IP SANs
			// as well as DNS hostnames against the hot-reloaded CA pool on every connection.
			dialer := &net.Dialer{
				Timeout:   3 * time.Second,
				KeepAlive: 30 * time.Second,
			}
			transport.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, _, splitErr := net.SplitHostPort(addr)
				if splitErr != nil {
					return nil, fmt.Errorf("rpc tls: invalid dial address %q: %w", addr, splitErr)
				}
				rawConn, dialErr := dialer.DialContext(ctx, network, addr)
				if dialErr != nil {
					return nil, dialErr
				}
				dialTLS := tc.Clone()
				dialTLS.ServerName = host
				dialTLS.NextProtos = []string{"h2", "http/1.1"}
				dialTLS.InsecureSkipVerify = true // #nosec G402 -- paired with strict VerifyConnection verifying chain, expiry, EKU, and dialed host
				dialTLS.VerifyConnection = func(cs tls.ConnectionState) error {
					return verifyServerCertificateForHost(cs, host, rel.getCAPool())
				}
				hsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				tlsConn := tls.Client(rawConn, dialTLS)
				if hsErr := tlsConn.HandshakeContext(hsCtx); hsErr != nil {
					_ = rawConn.Close()
					return nil, hsErr
				}
				return tlsConn, nil
			}
		}
	}
	return &Client{
		token:        opts.Token,
		role:         strings.TrimSpace(opts.Role),
		gzipRequests: opts.GzipRequests,
		gzipMinBytes: opts.GzipMinBytes,
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
	}, nil
}

// SetGzipRequests enables or disables optional gzip request body compression.
func (c *Client) SetGzipRequests(enabled bool) {
	c.gzipRequests = enabled
}

// SetRole sets the X-Shinken-Role header transmitted on outgoing RPC calls.
func (c *Client) SetRole(role string) {
	c.role = strings.TrimSpace(role)
}

// CloseIdleConnections releases idle keep-alive sockets held by the RPC transport.
func (c *Client) CloseIdleConnections() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

func (c *Client) Ping(ctx context.Context, baseURL string) (PingResponse, error) {
	var out PingResponse
	err := c.doJSON(ctx, http.MethodGet, baseURL+"/rpc/ping", nil, &out)
	return out, err
}

func (c *Client) PushConfig(ctx context.Context, baseURL string, req PushConfigRequest) error {
	return c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/config", req, nil)
}

func (c *Client) LeaseChecks(ctx context.Context, baseURL string, req LeaseChecksRequest) (LeaseChecksResponse, error) {
	var out LeaseChecksResponse
	err := c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/checks/lease", req, &out)
	return out, err
}

func (c *Client) SubmitResults(ctx context.Context, baseURL string, req SubmitResultsRequest) error {
	return c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/checks/results", req, nil)
}

func (c *Client) LeaseActions(ctx context.Context, baseURL string, req LeaseActionsRequest) (LeaseActionsResponse, error) {
	var out LeaseActionsResponse
	err := c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/actions/lease", req, &out)
	return out, err
}

func (c *Client) SubmitActionResults(ctx context.Context, baseURL string, req SubmitActionResultsRequest) error {
	return c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/actions/results", req, nil)
}

func (c *Client) FetchBroks(ctx context.Context, baseURL string, after uint64, limit int) (BrokBatchResponse, error) {
	var out BrokBatchResponse
	url := fmt.Sprintf("%s/rpc/broks?after=%d&limit=%d", strings.TrimRight(baseURL, "/"), after, limit)
	err := c.doJSON(ctx, http.MethodGet, url, nil, &out)
	return out, err
}

func (c *Client) SendCommand(ctx context.Context, baseURL string, cmd domain.ExternalCommand) error {
	return c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/command", cmd, nil)
}

func (c *Client) SubmitPassive(ctx context.Context, baseURL string, req PassiveCheckRequest) error {
	return c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/passive", req, nil)
}

func (c *Client) GetTopology(ctx context.Context, baseURL string) (TopologySnapshot, error) {
	var out TopologySnapshot
	err := c.doJSON(ctx, http.MethodGet, baseURL+"/rpc/topology", nil, &out)
	return out, err
}

func (c *Client) TriggerReload(ctx context.Context, baseURL string) (ReloadResponse, error) {
	var out ReloadResponse
	err := c.doJSON(ctx, http.MethodPost, baseURL+"/rpc/reload", nil, &out)
	return out, err
}

// FetchRetention requests persisted state from a Broker for scheduler hydration.
func (c *Client) FetchRetention(ctx context.Context, brokerURL string, req RetentionRequest) (domain.RetentionSnapshot, error) {
	var out domain.RetentionSnapshot
	url := strings.TrimRight(brokerURL, "/") + "/rpc/retention"
	err := c.doJSON(ctx, http.MethodPost, url, req, &out)
	return out, err
}

// GetJSON performs an authenticated GET request and decodes the JSON response into dst.
func (c *Client) GetJSON(ctx context.Context, url string, dst any) error {
	return c.doJSON(ctx, http.MethodGet, url, nil, dst)
}

// PutJSON performs an authenticated PUT request with JSON body and decodes the response into dst.
func (c *Client) PutJSON(ctx context.Context, url string, body, dst any) error {
	return c.doJSON(ctx, http.MethodPut, url, body, dst)
}

// DeleteJSON performs an authenticated DELETE request and decodes the response into dst.
func (c *Client) DeleteJSON(ctx context.Context, url string, dst any) error {
	return c.doJSON(ctx, http.MethodDelete, url, nil, dst)
}

// PostJSON performs an authenticated POST request with JSON body and decodes the response into dst.
func (c *Client) PostJSON(ctx context.Context, url string, body, dst any) error {
	return c.doJSON(ctx, http.MethodPost, url, body, dst)
}

func (c *Client) doJSON(ctx context.Context, method, url string, body any, dst any) error {
	var reader io.Reader
	var buf *bytes.Buffer
	var gzBuf *bytes.Buffer
	compressed := false

	if body != nil {
		buf = rpcReqBufPool.Get().(*bytes.Buffer)
		buf.Reset()
		defer func() {
			if buf.Cap() <= maxPooledReqBufSize {
				buf.Reset()
				rpcReqBufPool.Put(buf)
			}
		}()
		enc := json.NewEncoder(buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return err
		}
		if c.gzipRequests && buf.Len() >= c.gzipMinBytes {
			gzBuf = rpcReqBufPool.Get().(*bytes.Buffer)
			gzBuf.Reset()
			defer func() {
				if gzBuf.Cap() <= maxPooledReqBufSize {
					gzBuf.Reset()
					rpcReqBufPool.Put(gzBuf)
				}
			}()
			gw := gzip.NewWriter(gzBuf)
			if _, err := gw.Write(buf.Bytes()); err != nil {
				_ = gw.Close()
				return err
			}
			if err := gw.Close(); err != nil {
				return err
			}
			reader = bytes.NewReader(gzBuf.Bytes())
			compressed = true
		} else {
			reader = bytes.NewReader(buf.Bytes())
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return err
	}
	req.Header.Set(ProtocolVersionHeader, ProtocolVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		if compressed {
			req.Header.Set("Content-Encoding", "gzip")
		}
	}
	if c.token != "" {
		req.Header.Set(TokenHeader, c.token)
	}
	if c.role != "" {
		req.Header.Set(RoleHeader, c.role)
	}
	if reqID := sanitizeTraceHeader(RequestIDFromContext(ctx), maxTraceHeaderLen); reqID != "" {
		req.Header.Set(RequestIDHeader, reqID)
	}
	if tp := sanitizeTraceHeader(TraceparentFromContext(ctx), maxTraceHeaderLen); tp != "" {
		req.Header.Set(TraceparentHeader, tp)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
		if readErr != nil && len(errBody) == 0 {
			return fmt.Errorf("rpc %s %s returned HTTP %d (read body: %w)", method, url, resp.StatusCode, readErr)
		}
		return fmt.Errorf("rpc %s %s returned HTTP %d: %s", method, url, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	if dst == nil {
		// Drain body so net/http reuses the persistent keep-alive TCP socket.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
		return nil
	}

	var respReader io.Reader = resp.Body
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(io.LimitReader(resp.Body, maxRPCResponseBytes))
		if err != nil {
			return fmt.Errorf("decode gzip rpc response from %s: %w", url, err)
		}
		defer gz.Close()
		respReader = gz
	}

	dec := json.NewDecoder(io.LimitReader(respReader, maxRPCResponseBytes))
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("decode rpc response from %s: %w", url, io.ErrUnexpectedEOF)
		}
		return fmt.Errorf("decode rpc response from %s: %w", url, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
	return nil
}
