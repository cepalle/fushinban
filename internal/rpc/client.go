// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/outputcodec"
)

// HTTPError represents a non-2xx HTTP response returned by an RPC peer.
type HTTPError struct {
	StatusCode int
	Method     string
	URL        string
	Body       string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("rpc %s %s returned HTTP %d", e.Method, e.URL, e.StatusCode)
	}
	return fmt.Sprintf("rpc %s %s returned HTTP %d: %s", e.Method, e.URL, e.StatusCode, e.Body)
}

// HTTPStatusCode returns the HTTP status code from an *HTTPError in err's chain,
// or 0 if err does not wrap an *HTTPError.
func HTTPStatusCode(err error) int {
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr != nil {
		return httpErr.StatusCode
	}
	return 0
}

// IsHTTPStatus reports whether err wraps an *HTTPError with the given status code.
func IsHTTPStatus(err error, code int) bool {
	return HTTPStatusCode(err) == code
}

const (
	// For a process of 1 GiB.
	maxRPCResponseBytes   int64 = 128 << 20 // prevents silent truncation on standard RPC payloads
	largeRPCResponseBytes int64 = 512 << 20 // for InitialSync / RetentionSnapshot on huge clusters

	maxPooledReqBufSize = 256 << 10 // Don't retain giant buffers in sync.Pool
	defaultGzipMinBytes = 1024      // Avoid compressing tiny RPC payloads when GzipRequests is enabled with 0
)

func joinURL(baseURL, path string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/") + path
}

var rpcReqBufPool = sync.Pool{
	New: func() any {
		b := &bytes.Buffer{}
		b.Grow(1024)
		return b
	},
}

func newPooledTransport(timeout time.Duration) *http.Transport {
	_ = timeout // Per-call deadlines are enforced by ctx in doJSONWithOptions.
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   3 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   256,
		MaxConnsPerHost:       512,
		IdleConnTimeout:       45 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ReadBufferSize:        32 << 10,
		WriteBufferSize:       32 << 10,
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
	}
}

// pooledBodyReader returns reqBuf to rpcReqBufPool only after net/http invokes Close
// (safe on both HTTP/1.1 and HTTP/2, including early responses and canceled requests).
type pooledBodyReader struct {
	r    bytes.Reader
	buf  *bytes.Buffer
	once sync.Once
}

func newPooledBodyReader(buf *bytes.Buffer) *pooledBodyReader {
	p := &pooledBodyReader{buf: buf}
	p.r.Reset(buf.Bytes())
	return p
}

func (p *pooledBodyReader) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *pooledBodyReader) Close() error {
	p.once.Do(func() {
		recycleReqBuf(p.buf)
		p.buf = nil
	})
	return nil
}

// ClientOptions configures an RPC Client including optional TLS, role header, and gzip compression.
type ClientOptions struct {
	Token                string
	Timeout              time.Duration
	TLS                  TLSConfig
	Role                 string
	GzipRequests         bool
	GzipMinBytes         int
	DisableOutputSidecar bool
}

// Client sends authenticated JSON requests between Fushinban daemons.
type Client struct {
	mu                   sync.RWMutex
	token                string
	role                 string
	timeout              time.Duration
	gzipRequests         bool
	gzipMinBytes         int
	disableOutputSidecar bool
	httpClient           *http.Client
	tlsRel               *ReloadableTLS
	bytesSent            atomic.Int64
	rawBytesSent         atomic.Int64
	bytesReceived        atomic.Int64
}

// BandwidthStats returns cumulative RPC wire bytes sent, uncompressed bytes sent, and wire bytes received.
func (c *Client) BandwidthStats() (sent, rawSent, received int64) {
	if c == nil {
		return 0, 0, 0
	}
	return c.bytesSent.Load(), c.rawBytesSent.Load(), c.bytesReceived.Load()
}

// CheckinSatellite sends an outbound heartbeat & config pull request from a passive DMZ
// Poller or Reactionner to an Arbiter.
func (c *Client) CheckinSatellite(ctx context.Context, arbiterURL string, req SatelliteCheckinRequest) (SatelliteCheckinResponse, error) {
	var resp SatelliteCheckinResponse
	err := c.doJSON(ctx, http.MethodPost, joinURL(arbiterURL, "/rpc/satellite/checkin"), req, &resp)
	return resp, err
}

type countingReadCloser struct {
	rc    io.ReadCloser
	count *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if n > 0 {
		c.count.Add(int64(n))
	}
	return n, err
}

func (c *countingReadCloser) Close() error { return c.rc.Close() }

// NewClient constructs a high-throughput pooled RPC Client.
func NewClient(token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Client{
		token:   token,
		timeout: timeout,
		httpClient: &http.Client{
			// Leave Timeout unset so callers passing a longer context deadline
			// for large PushConfig/FetchRetention transfers are never truncated.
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
	var tlsRel *ReloadableTLS
	if opts.TLS.Enabled() {
		rel, err := NewReloadableTLSConfig(opts.TLS)
		if err != nil {
			return nil, err
		}
		tlsRel = rel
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
	gzipMinBytes := opts.GzipMinBytes
	if opts.GzipRequests && gzipMinBytes <= 0 {
		gzipMinBytes = defaultGzipMinBytes
	}
	return &Client{
		token:                opts.Token,
		role:                 strings.TrimSpace(opts.Role),
		timeout:              timeout,
		gzipRequests:         opts.GzipRequests,
		gzipMinBytes:         gzipMinBytes,
		disableOutputSidecar: opts.DisableOutputSidecar,
		httpClient: &http.Client{
			// Leave Timeout unset so callers passing a longer context deadline
			// for large PushConfig/FetchRetention transfers are never truncated.
			Transport: transport,
		},
		tlsRel: tlsRel,
	}, nil
}

// SetGzipRequests enables or disables optional gzip request body compression.
func (c *Client) SetGzipRequests(enabled bool) {
	c.mu.Lock()
	c.gzipRequests = enabled
	if enabled && c.gzipMinBytes <= 0 {
		c.gzipMinBytes = defaultGzipMinBytes
	}
	c.mu.Unlock()
}

// SetRole sets the X-Fushinban-Role header transmitted on outgoing RPC calls.
func (c *Client) SetRole(role string) {
	c.mu.Lock()
	c.role = strings.TrimSpace(role)
	c.mu.Unlock()
}

// CloseIdleConnections releases idle keep-alive sockets held by the RPC transport.
func (c *Client) CloseIdleConnections() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

func (c *Client) Ping(ctx context.Context, baseURL string) (PingResponse, error) {
	var out PingResponse
	err := c.doJSON(ctx, http.MethodGet, joinURL(baseURL, "/rpc/ping"), nil, &out)
	return out, err
}

func (c *Client) PushConfig(ctx context.Context, baseURL string, req PushConfigRequest) error {
	return c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/config"), req, nil)
}

func (c *Client) LeaseChecks(ctx context.Context, baseURL string, req LeaseChecksRequest) (LeaseChecksResponse, error) {
	var out LeaseChecksResponse
	err := c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/checks/lease"), req, &out)
	return out, err
}

func (c *Client) SubmitResults(ctx context.Context, baseURL string, req SubmitResultsRequest) error {
	return c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/checks/results"), req, nil)
}

func (c *Client) LeaseActions(ctx context.Context, baseURL string, req LeaseActionsRequest) (LeaseActionsResponse, error) {
	var out LeaseActionsResponse
	err := c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/actions/lease"), req, &out)
	return out, err
}

func (c *Client) SubmitActionResults(ctx context.Context, baseURL string, req SubmitActionResultsRequest) error {
	return c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/actions/results"), req, nil)
}

func (c *Client) FetchBroks(ctx context.Context, baseURL string, after uint64, limit int) (BrokBatchResponse, error) {
	return c.FetchBroksWithWait(ctx, baseURL, after, limit, 0)
}

// FetchBroksWithWait polls GET /rpc/broks with an optional long-poll ?wait=<duration>
// hint when wait > 0 so idle Brokers reduce RPC chatter while keeping wakeup latency low.
func (c *Client) FetchBroksWithWait(ctx context.Context, baseURL string, after uint64, limit int, wait time.Duration) (BrokBatchResponse, error) {
	var out BrokBatchResponse
	u := fmt.Sprintf("%s?after=%d&limit=%d", joinURL(baseURL, "/rpc/broks"), after, limit)
	if wait > 0 {
		u += "&wait=" + url.QueryEscape(wait.String())
	}
	var headers map[string]string
	if !c.disableOutputSidecar {
		headers = map[string]string{CapabilitiesHeader: CapabilityOutputSidecar}
	}
	_, _, err := c.doJSONWithOptions(ctx, http.MethodGet, u, nil, &out, headers, memlimit.Scale(largeRPCResponseBytes), false)
	return out, err
}

// FetchBroksColdStart requests an initial sync accompanied by early append-only broks
// still present in the Scheduler's ring buffer (used only when no durable brok cursor exists).
func (c *Client) FetchBroksColdStart(ctx context.Context, baseURL string, limit int) (BrokBatchResponse, error) {
	var out BrokBatchResponse
	u := fmt.Sprintf("%s?after=0&limit=%d&cold_start=1", joinURL(baseURL, "/rpc/broks"), limit)
	var headers map[string]string
	if !c.disableOutputSidecar {
		headers = map[string]string{CapabilitiesHeader: CapabilityOutputSidecar}
	}
	_, _, err := c.doJSONWithOptions(ctx, http.MethodGet, u, nil, &out, headers, memlimit.Scale(largeRPCResponseBytes), false)
	return out, err
}

func (c *Client) SendCommand(ctx context.Context, baseURL string, cmd domain.ExternalCommand) error {
	return c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/command"), cmd, nil)
}

func (c *Client) SendCommandRequest(ctx context.Context, baseURL string, req CommandRequest) error {
	return c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/command"), req, nil)
}

func (c *Client) SubmitPassive(ctx context.Context, baseURL string, req PassiveCheckRequest) error {
	return c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/passive"), req, nil)
}

func (c *Client) GetTopology(ctx context.Context, baseURL string) (TopologySnapshot, error) {
	var out TopologySnapshot
	err := c.doJSON(ctx, http.MethodGet, joinURL(baseURL, "/rpc/topology"), nil, &out)
	return out, err
}

func (c *Client) TriggerReload(ctx context.Context, baseURL string) (ReloadResponse, error) {
	var out ReloadResponse
	err := c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/reload"), nil, &out)
	return out, err
}

// ResyncDaemon asks an Arbiter to push current configuration immediately to a single satellite.
func (c *Client) ResyncDaemon(ctx context.Context, baseURL, name string) (ResyncDaemonResponse, error) {
	var out ResyncDaemonResponse
	err := c.doJSON(ctx, http.MethodPost, joinURL(baseURL, "/rpc/daemons/"+url.PathEscape(name)+"/resync"), nil, &out)
	return out, err
}

// FetchRetention requests persisted state from a Broker for scheduler hydration.
func (c *Client) FetchRetention(ctx context.Context, brokerURL string, req RetentionRequest) (domain.RetentionSnapshot, error) {
	var out domain.RetentionSnapshot
	var headers map[string]string
	if !c.disableOutputSidecar {
		headers = map[string]string{CapabilitiesHeader: CapabilityOutputSidecar}
	}
	_, _, err := c.doJSONWithOptions(ctx, http.MethodPost, joinURL(brokerURL, "/rpc/retention"), req, &out, headers, memlimit.Scale(largeRPCResponseBytes), false)
	return out, err
}

// FetchOutputDictionaryByID retrieves a single shared Zstd dictionary by ID from a Broker.
func (c *Client) FetchOutputDictionaryByID(ctx context.Context, baseURL, realm string, dictID int32) (outputcodec.Dictionary, error) {
	var out OutputDictionariesResponse
	u := joinURL(baseURL, "/rpc/output-dicts") + "?dict_id=" + strconv.FormatInt(int64(dictID), 10)
	if r := strings.TrimSpace(realm); r != "" && !strings.EqualFold(r, "all") {
		u += "&realm=" + url.QueryEscape(r)
	}
	_, _, err := c.doJSONWithOptions(ctx, http.MethodGet, u, nil, &out, nil, memlimit.Scale(maxRPCResponseBytes), false)
	if err != nil {
		if IsHTTPStatus(err, http.StatusNotFound) {
			return outputcodec.Dictionary{}, fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
		}
		return outputcodec.Dictionary{}, err
	}
	if len(out.Dictionaries) == 0 {
		return outputcodec.Dictionary{}, fmt.Errorf("%w: %d", zstd.ErrUnknownDictionary, dictID)
	}
	return out.Dictionaries[0], nil
}

// FetchOutputDictionaries retrieves shared Zstd dictionaries from a Broker.
func (c *Client) FetchOutputDictionaries(ctx context.Context, baseURL string) (OutputDictionariesResponse, error) {
	resp, _, _, err := c.FetchOutputDictionariesWithOptions(ctx, baseURL, "", false, "")
	return resp, err
}

// FetchOutputDictionariesWithOptions retrieves shared Zstd dictionaries with optional realm filtering,
// active-only projection, and ETag conditional requests (returning notModified=true on HTTP 304).
func (c *Client) FetchOutputDictionariesWithOptions(ctx context.Context, baseURL, realm string, activeOnly bool, etag string) (OutputDictionariesResponse, string, bool, error) {
	var out OutputDictionariesResponse
	u := joinURL(baseURL, "/rpc/output-dicts")
	var qs []string
	if activeOnly {
		qs = append(qs, "active_only=true")
	}
	if r := strings.TrimSpace(realm); r != "" && !strings.EqualFold(r, "all") {
		qs = append(qs, "realm="+url.QueryEscape(r))
	}
	if len(qs) > 0 {
		u += "?" + strings.Join(qs, "&")
	}
	var headers map[string]string
	if strings.TrimSpace(etag) != "" {
		headers = map[string]string{"If-None-Match": strings.TrimSpace(etag)}
	}
	respETag, notMod, err := c.doJSONWithOptions(ctx, http.MethodGet, u, nil, &out, headers, memlimit.Scale(maxRPCResponseBytes), true)
	return out, respETag, notMod, err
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

func recycleReqBuf(b *bytes.Buffer) {
	if b != nil && b.Cap() <= maxPooledReqBufSize {
		b.Reset()
		rpcReqBufPool.Put(b)
	}
}

func (c *Client) doJSON(ctx context.Context, method, url string, body any, dst any) error {
	_, _, err := c.doJSONWithOptions(ctx, method, url, body, dst, nil, memlimit.Scale(maxRPCResponseBytes), false)
	return err
}

func (c *Client) encodeRequestBody(body any, gzipRequests bool, gzipMinBytes int) (reqBuf *bytes.Buffer, compressed bool, err error) {
	if body == nil {
		return nil, false, nil
	}
	buf := rpcReqBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if push, ok := body.(PushConfigRequest); ok && push.Slice != nil && gzipRequests {
		rawLen, err := encodeGzipCounted(buf, body)
		if err != nil {
			recycleReqBuf(buf)
			return nil, false, err
		}
		c.rawBytesSent.Add(rawLen)
		return buf, true, nil
	}
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		recycleReqBuf(buf)
		return nil, false, err
	}
	if gzipRequests && buf.Len() >= gzipMinBytes {
		rawLen := int64(buf.Len())
		gzBuf := rpcReqBufPool.Get().(*bytes.Buffer)
		gzBuf.Reset()
		gw := acquireGzipWriter(gzBuf)
		_, writeErr := gw.Write(buf.Bytes())
		closeErr := gw.Close()
		releaseGzipWriter(gw)
		recycleReqBuf(buf)
		if writeErr != nil {
			recycleReqBuf(gzBuf)
			return nil, false, writeErr
		}
		if closeErr != nil {
			recycleReqBuf(gzBuf)
			return nil, false, closeErr
		}
		c.rawBytesSent.Add(rawLen)
		return gzBuf, true, nil
	}
	c.rawBytesSent.Add(int64(buf.Len()))
	return buf, false, nil
}

func decodeResponseBody(resp *http.Response, url string, dst any, maxRespBytes int64) error {
	if dst == nil {
		// Drain body so net/http reuses the persistent keep-alive TCP socket.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) //nolint:errcheck // best-effort keep-alive drain
		return nil
	}
	if raw, ok := dst.(*compressedBody); ok {
		if err := raw.readFrom(resp); err != nil {
			return fmt.Errorf("read rpc response from %s: %w", url, err)
		}
		return nil
	}
	var respReader io.Reader = resp.Body
	if isGzip(resp.Header) {
		gz, gzErr := acquireGzipReader(&boundedReader{r: resp.Body, remaining: maxRespBytes, limit: maxRespBytes})
		if gzErr != nil {
			return fmt.Errorf("decode gzip rpc response from %s: %w", url, gzErr)
		}
		defer releaseGzipReader(gz)
		respReader = gz
	}
	dec := json.NewDecoder(&boundedReader{r: respReader, remaining: maxRespBytes, limit: maxRespBytes})
	if decErr := dec.Decode(dst); decErr != nil {
		if errors.Is(decErr, io.EOF) {
			return fmt.Errorf("decode rpc response from %s: %w", url, io.ErrUnexpectedEOF)
		}
		return fmt.Errorf("decode rpc response from %s: %w", url, decErr)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck // best-effort keep-alive drain
	return nil
}

func (c *Client) doJSONWithOptions(ctx context.Context, method, url string, body any, dst any, extraHeaders map[string]string, maxRespBytes int64, allowNotModified bool) (respETag string, notModified bool, err error) {
	if maxRespBytes <= 0 {
		maxRespBytes = memlimit.Scale(maxRPCResponseBytes)
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}

	c.mu.RLock()
	role := c.role
	gzipRequests := c.gzipRequests
	gzipMinBytes := c.gzipMinBytes
	c.mu.RUnlock()

	safeToRecycle := true
	var reqBuf *bytes.Buffer
	defer func() {
		if safeToRecycle {
			recycleReqBuf(reqBuf)
		}
	}()

	buf, compressed, err := c.encodeRequestBody(body, gzipRequests, gzipMinBytes)
	if err != nil {
		return "", false, err
	}
	reqBuf = buf

	var bodyReader io.Reader
	if reqBuf != nil {
		bodyReader = newPooledBodyReader(reqBuf)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		// reqBuf is recycled exactly once by the deferred recycleReqBuf(reqBuf)
		// because safeToRecycle is still true here.
		return "", false, err
	}
	if reqBuf != nil {
		req.ContentLength = int64(reqBuf.Len())
		c.bytesSent.Add(int64(reqBuf.Len()))
		// Prevent http.Transport/Client from retaining or replaying the pooled
		// buffer via GetBody on redirects or transport retries.
		req.GetBody = nil
		// Ownership transferred to pooledBodyReader.Close invoked by http.Transport.
		safeToRecycle = false
	}
	req.Header.Set(ProtocolVersionHeader, ProtocolVersion)
	if dst != nil {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		if compressed {
			req.Header.Set("Content-Encoding", "gzip")
		}
	}
	if c.token != "" {
		req.Header.Set(TokenHeader, c.token)
	}
	if role != "" {
		req.Header.Set(RoleHeader, role)
	}
	for k, v := range extraHeaders {
		if k != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	if reqID := sanitizeTraceHeader(RequestIDFromContext(ctx)); reqID != "" {
		req.Header.Set(RequestIDHeader, reqID)
	}
	if tp := sanitizeTraceHeader(TraceparentFromContext(ctx)); tp != "" {
		req.Header.Set(TraceparentHeader, tp)
	}

	// Do not return reqBuf to the pool if Do fails, ctx is canceled, a redirect
	// occurred, HTTP/2 may still be streaming request body frames on an early
	// response, or the server replied with a non-2xx status (which may finish
	// before persistConn.writeLoop stops reading from bytes.NewReader).
	safeToRecycle = false
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", false, err
	}
	resp.Body = &countingReadCloser{rc: resp.Body, count: &c.bytesReceived}
	defer resp.Body.Close()

	respETag = strings.TrimSpace(resp.Header.Get("ETag"))
	if allowNotModified && resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) //nolint:errcheck // best-effort drain
		return respETag, true, nil
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errReader := io.Reader(resp.Body)
		if isGzip(resp.Header) {
			if gz, gzErr := acquireGzipReader(io.LimitReader(resp.Body, maxRespBytes)); gzErr == nil {
				defer releaseGzipReader(gz)
				errReader = gz
			}
		}
		errBody, readErr := io.ReadAll(io.LimitReader(errReader, 4096))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
		bodyStr := strings.TrimSpace(string(errBody))
		if readErr != nil && len(errBody) == 0 {
			bodyStr = fmt.Sprintf("(read body: %v)", readErr)
		}
		return "", false, &HTTPError{
			StatusCode: resp.StatusCode,
			Method:     method,
			URL:        url,
			Body:       bodyStr,
		}
	}
	if decErr := decodeResponseBody(resp, url, dst, maxRespBytes); decErr != nil {
		return "", false, decErr
	}
	return respETag, false, nil
}
