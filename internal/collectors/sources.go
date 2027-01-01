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
	"github.com/cepalle/fushinban/internal/netguard"
)

const maxCollectorBodyBytes = 16 << 20 // 16 MiB

func isInsecureOption(src domain.CollectorSource) bool {
	v := strings.ToLower(strings.TrimSpace(src.Options["insecure"]))
	return v == "1" || v == "true" || v == "yes"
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
	client := c.reg.httpClient(isInsecureOption(src))

	// Authenticate with vSphere CIS REST session API when username/password provided.
	sessionID := creds.Token
	if sessionID == "" && creds.Username != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/rest/com/vmware/cis/session", nil)
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(creds.Username, creds.Password)
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("vmware session login failed: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read vmware session response: %w", readErr)
		}
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("vmware session login HTTP %d", resp.StatusCode)
		}
		var sess struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(body, &sess); err != nil || sess.Value == "" {
			return nil, fmt.Errorf("vmware session response missing token")
		}
		sessionID = sess.Value
	}

	doGET := func(path string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, err
		}
		if sessionID != "" {
			req.Header.Set("vmware-api-session-id", sessionID)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxCollectorBodyBytes))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("vmware %s HTTP %d", path, resp.StatusCode)
		}
		return body, nil
	}

	vmURL := "/rest/vcenter/vm"
	if folder := strings.TrimSpace(src.Options["folder"]); folder != "" {
		vmURL += "?filter.folders.1=" + url.QueryEscape(folder)
	}
	vmBody, err := doGET(vmURL)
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
	urlStr := strings.TrimSpace(src.Address)
	client := c.reg.httpClient(isInsecureOption(src))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	if creds.Token != "" {
		req.Header.Set("Authorization", "Bearer "+creds.Token)
		req.Header.Set("X-Auth-Token", creds.Token)
	} else if creds.Username != "" {
		req.SetBasicAuth(creds.Username, creds.Password)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s cloud inventory request failed: %w", c.provider, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCollectorBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s cloud inventory HTTP %d", c.provider, resp.StatusCode)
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
	client := c.reg.httpClient(isInsecureOption(src))
	ns := strings.TrimSpace(src.Options["namespace"])

	fetch := func(path string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, err
		}
		if creds.Token != "" {
			req.Header.Set("Authorization", "Bearer "+creds.Token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxCollectorBodyBytes))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("kubernetes %s HTTP %d", path, resp.StatusCode)
		}
		return body, nil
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
		req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
		if rErr != nil {
			return nil, rErr
		}
		if creds.Token != "" {
			req.Header.Set("Authorization", "Bearer "+creds.Token)
		} else if creds.Username != "" {
			req.SetBasicAuth(creds.Username, creds.Password)
		}
		resp, dErr := c.reg.httpClient(isInsecureOption(src)).Do(req)
		if dErr != nil {
			return nil, dErr
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("csv source HTTP %d", resp.StatusCode)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxCollectorBodyBytes))
	} else {
		csvDir := ""
		if c.reg != nil {
			csvDir = c.reg.AllowedCSVDir
		}
		data, err = readConfinedFile(csvDir, addr, maxCollectorBodyBytes, "csv source")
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(src.Address), nil)
	if err != nil {
		return nil, err
	}
	if creds.Token != "" {
		req.Header.Set("Authorization", "Bearer "+creds.Token)
	} else if creds.Username != "" {
		req.SetBasicAuth(creds.Username, creds.Password)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.reg.httpClient(isInsecureOption(src)).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCollectorBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("http_json source HTTP %d", resp.StatusCode)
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
	var conn net.Conn = rawConn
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

	in := bufio.NewReader(conn)
	if err := ldapSimpleBind(conn, in, creds.Username, creds.Password); err != nil {
		return nil, fmt.Errorf("ldap bind: %w", err)
	}
	entries, err := ldapSearchSubtree(conn, in, baseDN)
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

func ldapSimpleBind(conn io.Writer, in *bufio.Reader, bindDN, password string) error {
	msg := buildLDAPSimpleBindMessage(1, bindDN, password)
	if _, err := conn.Write(msg); err != nil {
		return err
	}
	op, val, _, err := ldapReadMessage(in)
	if err != nil {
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
func ldapSearchSubtree(conn io.Writer, in *bufio.Reader, baseDN string) ([]map[string]string, error) {
	search := buildLDAPSearchRequest(baseDN)

	var entries []map[string]string
	var cookie []byte
	for page := 0; ; page++ {
		msg := buildLDAPPagedSearchMessage(2+page%100, search, cookie, ldapPageSize)
		if _, err := conn.Write(msg); err != nil {
			return nil, err
		}
		for {
			op, val, controls, err := ldapReadMessage(in)
			if err != nil {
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
