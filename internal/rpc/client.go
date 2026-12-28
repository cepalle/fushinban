// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Client sends authenticated JSON requests between Shinken daemons.
type Client struct {
	token      string
	httpClient *http.Client
}

// NewClient constructs a pooled RPC Client.
func NewClient(token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Client{
		token: token,
		httpClient: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				MaxIdleConns:        100,
				MaxIdleConnsPerHost: 20,
				IdleConnTimeout:     60 * time.Second,
			},
		},
	}
}

// NewClientWithTLS constructs a pooled RPC Client configured with optional TLS / mTLS.
func NewClientWithTLS(token string, timeout time.Duration, tlsCfg TLSConfig) (*Client, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 20,
		IdleConnTimeout:     60 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	if tlsCfg.Enabled() {
		tc, err := tlsCfg.ClientTLSConfig()
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = tc
	}
	return &Client{
		token: token,
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
	}, nil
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
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set(TokenHeader, c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("rpc %s %s returned HTTP %d: %s", method, url, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if dst != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, dst); err != nil {
			return fmt.Errorf("decode rpc response from %s: %w", url, err)
		}
	}
	return nil
}
