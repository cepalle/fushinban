// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/discovery"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/netguard"
)

const (
	maxCollectorBodyBytes         = 16 << 20 // 16 MiB
	maxCollectorErrorSnippetBytes = 512
)

func isInsecureOption(src domain.CollectorSource) bool {
	v := strings.ToLower(strings.TrimSpace(src.Options["insecure"]))
	return v == "1" || v == "true" || v == "yes"
}

type httpFetchConfig struct {
	method        string
	label         string
	accept        string
	headers       map[string]string
	maxBytes      int64
	tokenHeader   string // non-empty: attach creds.Token directly to this header instead of Bearer
	disableAuth   bool
	bearerOnly    bool
	basicAuthOnly bool
}

type httpFetchOption func(*httpFetchConfig)

func withHTTPMethod(method string) httpFetchOption {
	return func(c *httpFetchConfig) { c.method = method }
}

func withHTTPLabel(label string) httpFetchOption {
	return func(c *httpFetchConfig) { c.label = label }
}

func withHTTPAccept(accept string) httpFetchOption {
	return func(c *httpFetchConfig) { c.accept = accept }
}

func withHTTPHeader(key, value string) httpFetchOption {
	return func(c *httpFetchConfig) {
		if value == "" {
			return
		}
		if c.headers == nil {
			c.headers = make(map[string]string)
		}
		c.headers[key] = value
	}
}

func withHTTPMaxBytes(maxBytes int64) httpFetchOption {
	return func(c *httpFetchConfig) { c.maxBytes = maxBytes }
}

func withHTTPTokenHeader(header string) httpFetchOption {
	return func(c *httpFetchConfig) { c.tokenHeader = header }
}

func withHTTPNoDefaultAuth() httpFetchOption {
	return func(c *httpFetchConfig) { c.disableAuth = true }
}

func withHTTPBearerOnly() httpFetchOption {
	return func(c *httpFetchConfig) { c.bearerOnly = true }
}

func withHTTPBasicAuthOnly() httpFetchOption {
	return func(c *httpFetchConfig) { c.basicAuthOnly = true }
}

func (r *Registry) fetchHTTP(ctx context.Context, src domain.CollectorSource, targetURL string, creds Credentials, opts ...httpFetchOption) ([]byte, error) {
	cfg := httpFetchConfig{
		method:   http.MethodGet,
		label:    "collector HTTP",
		maxBytes: maxCollectorBodyBytes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	req, err := http.NewRequestWithContext(ctx, cfg.method, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if !cfg.disableAuth {
		switch {
		case cfg.basicAuthOnly:
			if creds.Username != "" {
				req.SetBasicAuth(creds.Username, creds.Password)
			}
		case creds.Token != "":
			if cfg.tokenHeader != "" {
				req.Header.Set(cfg.tokenHeader, creds.Token)
			} else {
				req.Header.Set("Authorization", "Bearer "+creds.Token)
			}
		case !cfg.bearerOnly && creds.Username != "":
			req.SetBasicAuth(creds.Username, creds.Password)
		}
	}
	if cfg.accept != "" {
		req.Header.Set("Accept", cfg.accept)
	}
	for k, v := range cfg.headers {
		req.Header.Set(k, v)
	}

	resp, err := r.httpClient(isInsecureOption(src)).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s request failed: %w", cfg.label, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 {
		if snippet, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCollectorErrorSnippetBytes)); readErr == nil {
			if detail := strings.Join(strings.Fields(string(snippet)), " "); detail != "" {
				if len(detail) > 160 {
					detail = detail[:160] + "..."
				}
				return nil, fmt.Errorf("%s HTTP %d: %s", cfg.label, resp.StatusCode, detail)
			}
		}
		return nil, fmt.Errorf("%s HTTP %d", cfg.label, resp.StatusCode)
	}
	return fsutil.ReadBounded(resp.Body, cfg.maxBytes, cfg.label)
}

// ---------- 1. VMware vSphere / ESXi REST Collector ----------

type vmwareCollector struct {
	reg *Registry
}

func (c *vmwareCollector) registry() *Registry { return c.reg }

func (c *vmwareCollector) Collect(ctx context.Context, src domain.CollectorSource, creds Credentials) ([]CollectedAsset, error) {
	base := strings.TrimRight(strings.TrimSpace(src.Address), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "https://" + base
	}

	// Authenticate with vSphere CIS REST session API when username/password provided.
	sessionID := creds.Token
	if sessionID == "" && creds.Username != "" {
		body, err := c.reg.fetchHTTP(
			ctx, src, base+"/rest/com/vmware/cis/session", creds,
			withHTTPMethod(http.MethodPost),
			withHTTPLabel("vmware session login"),
			withHTTPBasicAuthOnly(),
			withHTTPMaxBytes(1<<20),
		)
		if err != nil {
			return nil, err
		}
		var sess struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(body, &sess); err != nil || sess.Value == "" {
			return nil, fmt.Errorf("vmware session response missing token")
		}
		sessionID = sess.Value
		defer func() {
			dCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			delReq, delErr := http.NewRequestWithContext(dCtx, http.MethodDelete, base+"/rest/com/vmware/cis/session", nil)
			if delErr != nil {
				return
			}
			delReq.Header.Set("vmware-api-session-id", sessionID)
			if delResp, doErr := c.reg.httpClient(isInsecureOption(src)).Do(delReq); doErr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(delResp.Body, 4096)) //nolint:errcheck // best-effort drain of CIS logout response
				_ = delResp.Body.Close()
			}
		}()
	}

	vmURL := "/rest/vcenter/vm"
	if folder := strings.TrimSpace(src.Options["folder"]); folder != "" {
		vmURL += "?filter.folders.1=" + url.QueryEscape(folder)
	}
	vmBody, err := c.reg.fetchHTTP(
		ctx, src, base+vmURL, Credentials{},
		withHTTPLabel("vmware "+vmURL),
		withHTTPNoDefaultAuth(),
		withHTTPHeader("vmware-api-session-id", sessionID),
	)
	if err != nil {
		return nil, err
	}
	return parseVMwareVMs(vmBody, src.Options["folder"], src.Realm)
}

// ---------- 2. Multi-Cloud Collector (AWS, Azure, GCP, OVH, Scaleway) ----------

type cloudCollector struct {
	reg      *Registry
	provider string
}

func (c *cloudCollector) registry() *Registry { return c.reg }

func (c *cloudCollector) Collect(ctx context.Context, src domain.CollectorSource, creds Credentials) ([]CollectedAsset, error) {
	opts := []httpFetchOption{
		withHTTPLabel(c.provider + " cloud inventory"),
		withHTTPAccept("application/json"),
	}
	if c.provider == "scaleway" {
		opts = append(opts, withHTTPTokenHeader("X-Auth-Token"))
	}
	body, err := c.reg.fetchHTTP(ctx, src, strings.TrimSpace(src.Address), creds, opts...)
	if err != nil {
		return nil, err
	}
	return parseCloudInventoryPayload(c.provider, src.Realm, body)
}

// ---------- 3. Kubernetes API Collector (Nodes, Services, Ingresses) ----------

type kubernetesCollector struct {
	reg *Registry
}

func (c *kubernetesCollector) registry() *Registry { return c.reg }

func (c *kubernetesCollector) Collect(ctx context.Context, src domain.CollectorSource, creds Credentials) ([]CollectedAsset, error) {
	base := strings.TrimRight(strings.TrimSpace(src.Address), "/")
	ns := strings.TrimSpace(src.Options["namespace"])

	fetch := func(path string) ([]byte, error) {
		return c.reg.fetchHTTP(
			ctx, src, base+path, creds,
			withHTTPLabel("kubernetes "+path),
			withHTTPBearerOnly(),
		)
	}

	// Nodes
	nodeBody, err := fetch("/api/v1/nodes")
	if err != nil {
		return nil, err
	}
	assets, err := parseKubernetesNodes(nodeBody, src.Realm)
	if err != nil {
		return nil, err
	}

	// Services (best-effort if RBAC allows)
	svcPath := "/api/v1/services"
	if ns != "" {
		svcPath = "/api/v1/namespaces/" + url.PathEscape(ns) + "/services"
	}
	if svcBody, sErr := fetch(svcPath); sErr == nil {
		if svcAssets, pErr := parseKubernetesServices(svcBody, src.Realm); pErr == nil {
			assets = append(assets, svcAssets...)
		}
	}

	return assets, nil
}

// ---------- 4. CSV & HTTP JSON Inventory Collectors ----------

type csvCollector struct {
	reg *Registry
}

func (c *csvCollector) registry() *Registry { return c.reg }

func (c *csvCollector) Collect(ctx context.Context, src domain.CollectorSource, creds Credentials) ([]CollectedAsset, error) {
	addr := strings.TrimSpace(src.Address)
	var data []byte
	var err error
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		data, err = c.reg.fetchHTTP(ctx, src, addr, creds, withHTTPLabel("csv source"))
	} else {
		csvDir := ""
		if c.reg != nil {
			csvDir = c.reg.AllowedCSVDir
		}
		data, err = fsutil.ReadConfinedFile(csvDir, addr, maxCollectorBodyBytes, "csv source")
	}
	if err != nil {
		return nil, err
	}
	return parseCSVAssets(data, src.Realm)
}

type httpJSONCollector struct {
	reg *Registry
}

func (c *httpJSONCollector) registry() *Registry { return c.reg }

func (c *httpJSONCollector) Collect(ctx context.Context, src domain.CollectorSource, creds Credentials) ([]CollectedAsset, error) {
	body, err := c.reg.fetchHTTP(
		ctx, src, strings.TrimSpace(src.Address), creds,
		withHTTPLabel("http_json source"),
		withHTTPAccept("application/json"),
	)
	if err != nil {
		return nil, err
	}
	return parseHTTPJSONAssets(body)
}

// ---------- 5. Scheduled Chunked Network Collector (>256 addresses) ----------

type networkCollector struct {
	reg *Registry
}

func (c *networkCollector) registry() *Registry { return c.reg }

func (c *networkCollector) Collect(ctx context.Context, src domain.CollectorSource, _ Credentials) ([]CollectedAsset, error) {
	chunks, err := ExpandCIDRChunks(src.Address, 128)
	if err != nil {
		return nil, err
	}
	var ports []int
	for _, ps := range strings.Split(src.Options["ports"], ",") {
		if p, pErr := strconv.Atoi(strings.TrimSpace(ps)); pErr == nil && p > 0 && p <= 65535 {
			ports = append(ports, p)
		}
	}
	pol := c.reg.effectivePolicy()
	scanner := discovery.NewScanner(discovery.ScannerOptions{Policy: &pol})
	community := strings.TrimSpace(src.Options["community"])

	var assets []CollectedAsset
	for _, chunk := range chunks {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		run, sErr := scanner.Scan(ctx, discovery.ScanRequest{
			Targets: strings.Join(chunk, ","),
			Ports:   ports,
			Timeout: 400 * time.Millisecond,
		})
		if sErr != nil {
			return nil, sErr
		}
		for _, h := range run.Results {
			osStr := ""
			banner := h.HTTPTitle
			if community != "" {
				if sysDescr, err := snmpGetString(ctx, pol, h.Address, 161, community, "1.3.6.1.2.1.1.1.0"); err == nil {
					banner = strings.TrimSpace(banner + " " + sysDescr)
					osStr = detectOSFromSysDescr(sysDescr)
				}
			}
			assets = append(assets, CollectedAsset{
				Kind:       "host",
				ExternalID: "net:" + h.Address,
				HostName:   h.Hostname,
				Address:    h.Address,
				OS:         osStr,
				Banner:     banner,
				OpenPorts:  h.OpenPorts,
				Realm:      src.Realm,
				Tags:       []string{"network-scan"},
			})
		}
	}
	return assets, nil
}

// ---------- 6. LDAP / Active Directory Inventory Collector (Inventory ONLY, not auth!) ----------

type ldapInventoryCollector struct {
	reg *Registry
}

func (c *ldapInventoryCollector) registry() *Registry { return c.reg }

func (c *ldapInventoryCollector) Collect(ctx context.Context, src domain.CollectorSource, creds Credentials) ([]CollectedAsset, error) {
	addr := strings.TrimSpace(src.Address)
	// Support HTTP/HTTPS LDAP gateway/bridge JSON endpoints as well as native ldap:// / ldaps:// TCP!
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return (&httpJSONCollector{reg: c.reg}).Collect(ctx, src, creds)
	}
	lowerAddr := strings.ToLower(addr)
	useTLS := strings.HasPrefix(lowerAddr, "ldaps://")
	hostPort := addr
	if useTLS {
		hostPort = addr[len("ldaps://"):]
	} else if strings.HasPrefix(lowerAddr, "ldap://") {
		hostPort = addr[len("ldap://"):]
	}
	hostPort = strings.TrimRight(hostPort, "/")
	if _, _, splitErr := net.SplitHostPort(hostPort); splitErr != nil {
		defaultPort := "389"
		if useTLS {
			defaultPort = "636"
		}
		hostPort = net.JoinHostPort(strings.Trim(hostPort, "[]"), defaultPort)
	}
	host, _, splitErr := net.SplitHostPort(hostPort)
	if splitErr != nil {
		return nil, fmt.Errorf("invalid ldap address %q: %w", src.Address, splitErr)
	}
	baseDN := strings.TrimSpace(src.Options["base_dn"])
	if baseDN == "" {
		return nil, fmt.Errorf("ldap source %q requires base_dn option", src.Name)
	}

	pol := c.reg.effectivePolicy()
	if pol.DialTimeout <= 0 || pol.DialTimeout > 8*time.Second {
		pol.DialTimeout = 8 * time.Second
	}
	safeDialer := netguard.NewSafeDialer(pol)
	rawConn, err := safeDialer.DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return nil, fmt.Errorf("ldap connect %s: %w", hostPort, err)
	}
	conn := rawConn
	if useTLS {
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName:         host,
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: isInsecureOption(src), //nolint:gosec // explicitly opted in per source config
		})
		if hsErr := tlsConn.HandshakeContext(ctx); hsErr != nil {
			_ = rawConn.Close()
			return nil, fmt.Errorf("ldap tls handshake %s: %w", hostPort, hsErr)
		}
		conn = tlsConn
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	in := bufio.NewReader(conn)
	if err := ldapSimpleBind(ctx, conn, in, creds.Username, creds.Password); err != nil {
		return nil, fmt.Errorf("ldap bind: %w", err)
	}
	entries, err := ldapSearchSubtree(ctx, conn, in, baseDN)
	if err != nil {
		return nil, fmt.Errorf("ldap search: %w", err)
	}

	return mapLDAPEntriesToAssets(entries, baseDN, src.Realm), nil
}

// ldapReadMessage reads one LDAPMessage, in as many reads as the network needs. It returns the
// operation, its value, and the controls.
func ldapReadMessage(in *bufio.Reader) (op byte, val, controls []byte, err error) {
	head, err := in.Peek(2)
	if err != nil {
		return 0, nil, nil, err
	}
	if head[0] != 0x30 {
		return 0, nil, nil, fmt.Errorf("unexpected answer: this is not an LDAP message")
	}
	hdr, size := 2, int(head[1])
	if size&0x80 != 0 {
		num := size & 0x7f
		if num == 0 || num > 4 {
			return 0, nil, nil, fmt.Errorf("unexpected length of an LDAP message")
		}
		if head, err = in.Peek(2 + num); err != nil {
			return 0, nil, nil, err
		}
		size = 0
		for _, b := range head[2:] {
			size = size<<8 | int(b)
		}
		hdr += num
	}
	if size > ldapMaxMessageBytes {
		return 0, nil, nil, fmt.Errorf("LDAP message of %d bytes, over the limit of %d", size, ldapMaxMessageBytes)
	}
	msg := make([]byte, hdr+size)
	if _, err := io.ReadFull(in, msg); err != nil {
		return 0, nil, nil, err
	}
	return parseLDAPMessagePayload(msg[hdr:])
}

func ldapSimpleBind(ctx context.Context, conn io.Writer, in *bufio.Reader, bindDN, password string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	msg := buildLDAPSimpleBindMessage(1, bindDN, password)
	if _, err := conn.Write(msg); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	op, val, _, err := ldapReadMessage(in)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	if op != 0x61 { // BindResponse
		return fmt.Errorf("unexpected answer 0x%x", op)
	}
	return ldapResult(val)
}

// ldapSearchSubtree reads every entry below baseDN, page by page: a directory refuses to give more
// than its limit at once, which is 1000 entries in Active Directory. A part of the entries is never
// returned as the whole, because the hosts of the rest would be reported as missing.
func ldapSearchSubtree(ctx context.Context, conn io.Writer, in *bufio.Reader, baseDN string) ([]map[string]string, error) {
	search := buildLDAPSearchRequest(baseDN)

	var entries []map[string]string
	var cookie []byte
	for page := 0; ; page++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("after %d entries: %w", len(entries), err)
		}
		msg := buildLDAPPagedSearchMessage(2+page%100, search, cookie, ldapPageSize)
		if _, err := conn.Write(msg); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("after %d entries: %w", len(entries), ctxErr)
			}
			return nil, err
		}
		for {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("after %d entries: %w", len(entries), err)
			}
			op, val, controls, err := ldapReadMessage(in)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return nil, fmt.Errorf("after %d entries: %w", len(entries), ctxErr)
				}
				return nil, fmt.Errorf("after %d entries: %w", len(entries), err)
			}
			if op == 0x65 { // SearchResultDone
				if err := ldapResult(val); err != nil {
					return nil, fmt.Errorf("after %d entries: %w", len(entries), err)
				}
				cookie = ldapPageCookie(controls)
				break
			}
			if op != 0x64 { // SearchResultEntry; references to other servers are not followed
				continue
			}
			if len(entries) >= ldapMaxEntries {
				return nil, fmt.Errorf("more than %d entries: choose a narrower base_dn", ldapMaxEntries)
			}
			if e, ok := ldapEntry(val); ok {
				entries = append(entries, e)
			}
		}
		if len(cookie) == 0 {
			return entries, nil
		}
	}
}
