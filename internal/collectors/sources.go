// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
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
	var vmList struct {
		Value []struct {
			VM         string            `json:"vm"`
			Name       string            `json:"name"`
			PowerState string            `json:"power_state"`
			GuestOS    string            `json:"guest_os"`
			IPAddress  string            `json:"ip_address"`
			Folder     string            `json:"folder"`
			Tags       []string          `json:"tags"`
			Labels     map[string]string `json:"labels"`
		} `json:"value"`
	}
	if err := json.Unmarshal(vmBody, &vmList); err != nil {
		return nil, fmt.Errorf("decode vmware vm list: %w", err)
	}

	assets := make([]CollectedAsset, 0, len(vmList.Value))
	for _, vm := range vmList.Value {
		if strings.EqualFold(vm.PowerState, "POWERED_OFF") {
			continue
		}
		addr := firstNonEmpty(vm.IPAddress, vm.Name)
		assets = append(assets, CollectedAsset{
			Kind:       "host",
			ExternalID: "vmware:" + firstNonEmpty(vm.VM, vm.Name),
			HostName:   vm.Name,
			Address:    addr,
			OS:         vm.GuestOS,
			Folder:     firstNonEmpty(vm.Folder, src.Options["folder"]),
			Realm:      src.Realm,
			Tags:       append([]string{"vmware"}, vm.Tags...),
			Labels:     vm.Labels,
		})
	}
	return assets, nil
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

func parseCloudInventoryPayload(provider, realm string, body []byte) ([]CollectedAsset, error) {
	// Support unified JSON envelopes across AWS (Reservations/Instances), Azure (value[]),
	// GCP (items[]), OVH (array of instances/servers), and Scaleway (servers[]).
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(body, &generic); err != nil {
		// Bare JSON array (OVH / custom cloud adapter).
		var items []cloudRawItem
		if err2 := json.Unmarshal(body, &items); err2 != nil {
			return nil, fmt.Errorf("decode %s cloud inventory: %w", provider, err)
		}
		return convertCloudItems(provider, realm, items), nil
	}

	// A list that cannot be read is an error: taken for an empty one, it would report every host of
	// the source as missing.
	var items []cloudRawItem
	found := false
	for _, key := range []string{"instances", "servers", "items", "value", "assets"} {
		raw, ok := generic[key]
		if !ok {
			continue
		}
		found = true
		list, err := parseCloudList(raw)
		if err != nil {
			return nil, fmt.Errorf("decode %s cloud inventory, field %q: %w", provider, key, err)
		}
		items = append(items, list...)
	}
	// AWS EC2 DescribeInstances shape: {"Reservations": [{"Instances": [...]}]}
	if rawRes, ok := generic["Reservations"]; ok {
		found = true
		var res []struct {
			Instances []cloudRawItem `json:"Instances"`
		}
		if err := json.Unmarshal(rawRes, &res); err != nil {
			return nil, fmt.Errorf("decode %s cloud inventory, field \"Reservations\": %w", provider, err)
		}
		for _, r := range res {
			items = append(items, r.Instances...)
		}
	}
	if !found {
		return nil, fmt.Errorf("decode %s cloud inventory: the answer has no list of instances", provider)
	}
	return convertCloudItems(provider, realm, items), nil
}

// parseCloudList reads a list of instances, or the GCP aggregated list: {"zones/z": {"instances": []}}.
func parseCloudList(raw json.RawMessage) ([]cloudRawItem, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		var list []cloudRawItem
		err := json.Unmarshal(raw, &list)
		return list, err
	}
	var zones map[string]struct {
		Instances []cloudRawItem `json:"instances"`
	}
	if err := json.Unmarshal(raw, &zones); err != nil {
		return nil, err
	}
	var list []cloudRawItem
	for _, zone := range slices.Sorted(maps.Keys(zones)) {
		list = append(list, zones[zone].Instances...)
	}
	return list, nil
}

// cloudText reads a text that some providers give as a number, or as an object with an address.
type cloudText string

func (t *cloudText) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		return nil
	case bytes.HasPrefix(b, []byte(`"`)):
		return json.Unmarshal(b, (*string)(t))
	case bytes.HasPrefix(b, []byte("{")):
		var obj struct {
			Address string `json:"address"`
		}
		err := json.Unmarshal(b, &obj)
		*t = cloudText(obj.Address)
		return err
	default:
		var n json.Number
		err := json.Unmarshal(b, &n)
		*t = cloudText(n)
		return err
	}
}

// cloudTags reads the tags of every provider: a list of texts (OVH, Scaleway), a list of keys and
// values (AWS), an object (Azure), or an object that holds the list (GCP).
type cloudTags struct {
	names  []string
	values map[string]string
}

func (t *cloudTags) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	if t.values == nil {
		t.values = make(map[string]string)
	}
	if bytes.HasPrefix(b, []byte("{")) {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(b, &obj); err != nil {
			return err
		}
		if raw, ok := obj["items"]; ok && json.Unmarshal(raw, &t.names) == nil {
			return nil
		}
		for k, raw := range obj {
			var v cloudText
			if err := json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("tag %q: %w", k, err)
			}
			t.values[k] = string(v)
		}
		return nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	for _, raw := range list {
		if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			var name cloudText
			if err := json.Unmarshal(raw, &name); err != nil {
				return err
			}
			t.names = append(t.names, string(name))
			continue
		}
		var kv struct {
			Key   string    `json:"key"`
			Value cloudText `json:"value"`
		}
		if err := json.Unmarshal(raw, &kv); err != nil {
			return err
		}
		t.values[kv.Key] = string(kv.Value)
	}
	return nil
}

type cloudRawItem struct {
	ID         cloudText         `json:"id"`
	InstanceID string            `json:"InstanceId"`
	Name       string            `json:"name"`
	HostName   string            `json:"host_name"`
	Address    string            `json:"address"`
	PrivateIP  cloudText         `json:"private_ip"`
	PublicIP   cloudText         `json:"public_ip"`
	AWSPrivIP  string            `json:"PrivateIpAddress"`
	AWSPubIP   string            `json:"PublicIpAddress"`
	OS         string            `json:"os"`
	Platform   string            `json:"Platform"`
	Zone       string            `json:"zone"`
	Region     string            `json:"region"`
	Location   string            `json:"location"` // Azure
	Tags       cloudTags         `json:"tags"`
	Labels     map[string]string `json:"labels"`
	Networks   []struct {
		NetworkIP string `json:"networkIP"`
	} `json:"networkInterfaces"` // GCP
}

func convertCloudItems(provider, realm string, items []cloudRawItem) []CollectedAsset {
	out := make([]CollectedAsset, 0, len(items))
	for _, it := range items {
		labels := make(map[string]string, len(it.Labels)+len(it.Tags.values)+1)
		labels["cloud"] = provider
		for k, v := range it.Labels {
			labels[k] = v
		}
		tagName := ""
		for k, v := range it.Tags.values {
			if strings.EqualFold(k, "Name") {
				tagName = v
			}
			labels[k] = v
		}
		networkIP := ""
		if len(it.Networks) > 0 {
			networkIP = it.Networks[0].NetworkIP
		}
		extID := firstNonEmpty(string(it.ID), it.InstanceID, it.Name)
		name := firstNonEmpty(it.HostName, it.Name, tagName, extID)
		addr := firstNonEmpty(it.Address, string(it.PrivateIP), it.AWSPrivIP, networkIP, string(it.PublicIP), it.AWSPubIP, name)
		if name == "" {
			continue
		}
		out = append(out, CollectedAsset{
			Kind:       "host",
			ExternalID: provider + ":" + extID,
			HostName:   name,
			Address:    addr,
			OS:         firstNonEmpty(it.OS, it.Platform),
			Folder:     firstNonEmpty(it.Region, it.Location, it.Zone),
			Realm:      realm,
			Labels:     labels,
			Tags:       append([]string{"cloud-" + provider}, it.Tags.names...),
		})
	}
	return out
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

	var assets []CollectedAsset

	// Nodes
	nodeBody, err := fetch("/api/v1/nodes")
	if err != nil {
		return nil, err
	}
	var nodeList struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				UID    string            `json:"uid"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Addresses []struct {
					Type    string `json:"type"`
					Address string `json:"address"`
				} `json:"addresses"`
				NodeInfo struct {
					OSImage string `json:"osImage"`
				} `json:"nodeInfo"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(nodeBody, &nodeList); err != nil {
		return nil, fmt.Errorf("decode kubernetes nodes: %w", err)
	}
	for _, n := range nodeList.Items {
		ip := n.Metadata.Name
		for _, a := range n.Status.Addresses {
			if a.Type == "InternalIP" && a.Address != "" {
				ip = a.Address
				break
			}
		}
		assets = append(assets, CollectedAsset{
			Kind:       "host",
			ExternalID: "k8s-node:" + firstNonEmpty(n.Metadata.UID, n.Metadata.Name),
			HostName:   n.Metadata.Name,
			Address:    ip,
			OS:         firstNonEmpty(n.Status.NodeInfo.OSImage, "linux"),
			Realm:      src.Realm,
			Labels:     n.Metadata.Labels,
			Tags:       []string{"kubernetes", "k8s-node"},
			OpenPorts:  []int{10250},
		})
	}

	// Services (best-effort if RBAC allows)
	svcPath := "/api/v1/services"
	if ns != "" {
		svcPath = "/api/v1/namespaces/" + url.PathEscape(ns) + "/services"
	}
	if svcBody, sErr := fetch(svcPath); sErr == nil {
		var svcList struct {
			Items []struct {
				Metadata struct {
					Name      string            `json:"name"`
					Namespace string            `json:"namespace"`
					UID       string            `json:"uid"`
					Labels    map[string]string `json:"labels"`
				} `json:"metadata"`
				Spec struct {
					ClusterIP string `json:"clusterIP"`
					Ports     []struct {
						Port int `json:"port"`
					} `json:"ports"`
				} `json:"spec"`
			} `json:"items"`
		}
		if json.Unmarshal(svcBody, &svcList) == nil {
			for _, s := range svcList.Items {
				if s.Spec.ClusterIP == "" || s.Spec.ClusterIP == "None" {
					continue
				}
				var ports []int
				for _, p := range s.Spec.Ports {
					if p.Port > 0 {
						ports = append(ports, p.Port)
					}
				}
				assets = append(assets, CollectedAsset{
					Kind:       "host",
					ExternalID: "k8s-svc:" + firstNonEmpty(s.Metadata.UID, s.Metadata.Namespace+"/"+s.Metadata.Name),
					HostName:   s.Metadata.Namespace + "-" + s.Metadata.Name,
					Address:    s.Spec.ClusterIP,
					Folder:     s.Metadata.Namespace,
					Realm:      src.Realm,
					Labels:     s.Metadata.Labels,
					Tags:       []string{"kubernetes", "k8s-service"},
					OpenPorts:  ports,
				})
			}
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

	r := csv.NewReader(bytes.NewReader(data))
	r.TrimLeadingSpace = true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse csv source: %w", err)
	}
	if len(rows) < 2 {
		return nil, nil
	}
	colIdx := make(map[string]int, len(rows[0]))
	for i, h := range rows[0] {
		colIdx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	cell := func(row []string, key string) string {
		if idx, ok := colIdx[key]; ok && idx < len(row) {
			return strings.TrimSpace(row[idx])
		}
		return ""
	}
	var assets []CollectedAsset
	for _, row := range rows[1:] {
		hn := firstNonEmpty(cell(row, "host_name"), cell(row, "hostname"), cell(row, "name"))
		ip := firstNonEmpty(cell(row, "address"), cell(row, "ip"), hn)
		if hn == "" && ip == "" {
			continue
		}
		var ports []int
		for _, pStr := range strings.Split(cell(row, "ports"), ";") {
			if p, pErr := strconv.Atoi(strings.TrimSpace(pStr)); pErr == nil && p > 0 && p <= 65535 {
				ports = append(ports, p)
			}
		}
		assets = append(assets, CollectedAsset{
			Kind:       firstNonEmpty(cell(row, "kind"), "host"),
			ExternalID: cell(row, "external_id"),
			HostName:   firstNonEmpty(hn, ip),
			Address:    ip,
			OS:         cell(row, "os"),
			Folder:     cell(row, "folder"),
			Realm:      firstNonEmpty(cell(row, "realm"), src.Realm),
			Groups:     splitNonEmpty(cell(row, "groups"), ";"),
			Tags:       splitNonEmpty(cell(row, "tags"), ";"),
			OpenPorts:  ports,
		})
	}
	return assets, nil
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
	var direct []CollectedAsset
	if json.Unmarshal(body, &direct) == nil && len(direct) > 0 {
		return direct, nil
	}
	var wrapped struct {
		Assets []CollectedAsset `json:"assets"`
		Items  []CollectedAsset `json:"items"`
		Hosts  []CollectedAsset `json:"hosts"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return nil, fmt.Errorf("decode http_json inventory: %w", err)
	}
	if len(wrapped.Assets) > 0 {
		return wrapped.Assets, nil
	}
	if len(wrapped.Items) > 0 {
		return wrapped.Items, nil
	}
	return wrapped.Hosts, nil
}

// ---------- 5. Scheduled Chunked Network Collector (>256 addresses) ----------

type networkCollector struct {
	reg *Registry
}

func (c *networkCollector) registry() *Registry { return c.reg }

// ExpandCIDRChunks splits large CIDR blocks (e.g. /22 = 1024 addresses) into
// bounded chunks of at most chunkSize addresses so scheduled network discovery
// scales cleanly past the interactive 256-host scan cap.
func ExpandCIDRChunks(targets string, chunkSize int) ([][]string, error) {
	if chunkSize <= 0 {
		chunkSize = 128
	}
	var all []string
	for _, tok := range strings.FieldsFunc(targets, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.Contains(tok, "/") {
			pfx, err := netip.ParsePrefix(tok)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q: %w", tok, err)
			}
			if pfx.Addr().Is4() && pfx.Bits() < 16 {
				return nil, fmt.Errorf("CIDR %q too large (minimum prefix /16)", tok)
			}
			for addr := pfx.Masked().Addr(); pfx.Contains(addr); addr = addr.Next() {
				all = append(all, addr.String())
				if len(all) >= 4096 {
					break
				}
			}
		} else {
			all = append(all, tok)
		}
	}
	var chunks [][]string
	for i := 0; i < len(all); i += chunkSize {
		end := i + chunkSize
		if end > len(all) {
			end = len(all)
		}
		chunks = append(chunks, all[i:end])
	}
	return chunks, nil
}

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

	var assets []CollectedAsset
	for _, e := range entries {
		cn := firstNonEmpty(e["cn"], e["sAMAccountName"])
		dnsName := e["dNSHostName"]
		mail := e["mail"]
		if dnsName != "" || strings.Contains(strings.ToLower(e["objectClass"]), "computer") {
			assets = append(assets, CollectedAsset{
				Kind:       "host",
				ExternalID: "ldap:" + firstNonEmpty(e["dn"], dnsName, cn),
				HostName:   firstNonEmpty(cn, dnsName),
				Address:    firstNonEmpty(dnsName, cn),
				OS:         e["operatingSystem"],
				Folder:     baseDN,
				Realm:      src.Realm,
				Tags:       []string{"ldap-ad", "computer"},
			})
		} else if mail != "" {
			assets = append(assets, CollectedAsset{
				Kind:       "contact",
				ExternalID: "ldap-contact:" + firstNonEmpty(e["dn"], mail),
				HostName:   firstNonEmpty(cn, strings.Split(mail, "@")[0]),
				Alias:      firstNonEmpty(e["displayName"], cn),
				Email:      mail,
				Pager:      e["telephoneNumber"],
			})
		}
	}
	return assets, nil
}

// Minimal RFC 4511 BER encoder/decoder for LDAPv3 simple bind + subtree search.
func berEncodeLen(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	var buf []byte
	for v := n; v > 0; v >>= 8 {
		buf = append([]byte{byte(v & 0xff)}, buf...)
	}
	return append([]byte{byte(0x80 | len(buf))}, buf...)
}

func berWrap(tag byte, payload []byte) []byte {
	out := []byte{tag}
	out = append(out, berEncodeLen(len(payload))...)
	return append(out, payload...)
}

func berInt(v int) []byte {
	return berWrap(0x02, []byte{byte(v)})
}

func berOctet(s string) []byte {
	return berWrap(0x04, []byte(s))
}

const (
	ldapPageSize        = 500
	ldapMaxEntries      = 100_000
	ldapMaxMessageBytes = 16 << 20
	ldapPagedResultsOID = "1.2.840.113556.1.4.319" // RFC 2696
)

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
	msg = msg[hdr:]
	_, _, p, ok := berReadElem(msg, 0) // message ID
	if !ok {
		return 0, nil, nil, fmt.Errorf("malformed LDAP message")
	}
	op, val, p, ok = berReadElem(msg, p)
	if !ok {
		return 0, nil, nil, fmt.Errorf("malformed LDAP message")
	}
	if tag, c, _, ok := berReadElem(msg, p); ok && tag == 0xa0 {
		controls = c
	}
	return op, val, controls, nil
}

// ldapResult turns the LDAPResult of an answer into an error, unless it is a success.
func ldapResult(val []byte) error {
	tag, code, p, ok := berReadElem(val, 0)
	if !ok || tag != 0x0a || len(code) != 1 {
		return fmt.Errorf("malformed LDAP result")
	}
	if code[0] == 0 {
		return nil
	}
	_, _, p, _ = berReadElem(val, p) // matched DN
	_, diag, _, _ := berReadElem(val, p)
	name := map[byte]string{
		3: "timeLimitExceeded", 4: "sizeLimitExceeded", 8: "strongerAuthRequired", 10: "referral", 32: "noSuchObject",
		34: "invalidDNSyntax", 48: "inappropriateAuthentication", 49: "invalidCredentials", 50: "insufficientAccessRights",
		51: "busy", 52: "unavailable", 53: "unwillingToPerform",
	}[code[0]]
	return fmt.Errorf("the server answered with code %d %s: %s", code[0], name, strings.TrimSpace(string(diag)))
}

func ldapSimpleBind(conn io.Writer, in *bufio.Reader, bindDN, password string) error {
	bindBody := append(berInt(3), berOctet(bindDN)...)
	bindBody = append(bindBody, berWrap(0x80, []byte(password))...)
	msg := berWrap(0x30, append(berInt(1), berWrap(0x60, bindBody)...))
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
	// SearchRequest (tag 0x63): baseObject, scope=wholeSubtree(2), deref=0, sizeLimit=0 (none), timeLimit=10, typesOnly=false, filter=(objectClass=*), attrs=empty(all)
	body := berOctet(baseDN)
	body = append(body, berWrap(0x0a, []byte{2})...)             // scope: wholeSubtree
	body = append(body, berWrap(0x0a, []byte{0})...)             // derefAliases: never
	body = append(body, berInt(0)...)                            // sizeLimit: none, pages instead
	body = append(body, berInt(10)...)                           // timeLimit: 10s
	body = append(body, berWrap(0x01, []byte{0})...)             // typesOnly: false
	body = append(body, berWrap(0x87, []byte("objectClass"))...) // present filter (objectClass=*)
	body = append(body, berWrap(0x30, nil)...)                   // all attributes
	search := berWrap(0x63, body)

	var entries []map[string]string
	var cookie []byte
	for page := 0; ; page++ {
		// realSearchControlValue ::= SEQUENCE { size INTEGER, cookie OCTET STRING }
		pageSize := berWrap(0x02, []byte{ldapPageSize >> 8, ldapPageSize & 0xff})
		value := berWrap(0x30, append(pageSize, berWrap(0x04, cookie)...))
		control := berWrap(0x30, append(berOctet(ldapPagedResultsOID), berWrap(0x04, value)...))
		msg := append(berInt(2+page%100), search...)
		msg = append(msg, berWrap(0xa0, control)...)
		if _, err := conn.Write(berWrap(0x30, msg)); err != nil {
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

// ldapPageCookie returns what asks for the next page, empty after the last one.
func ldapPageCookie(controls []byte) []byte {
	for p := 0; p < len(controls); {
		_, control, next, ok := berReadElem(controls, p)
		if !ok {
			return nil
		}
		p = next
		_, oid, q, ok := berReadElem(control, 0)
		if !ok || string(oid) != ldapPagedResultsOID {
			continue
		}
		tag, val, q, ok := berReadElem(control, q)
		if ok && tag == 0x01 { // criticality
			_, val, _, ok = berReadElem(control, q)
		}
		if !ok {
			return nil
		}
		_, seq, _, ok := berReadElem(val, 0)
		if !ok {
			return nil
		}
		_, _, q, ok = berReadElem(seq, 0) // estimated size
		if !ok {
			return nil
		}
		_, cookie, _, _ := berReadElem(seq, q)
		return cookie
	}
	return nil
}

func ldapEntry(val []byte) (map[string]string, bool) {
	_, dnBytes, ap, ok := berReadElem(val, 0)
	if !ok {
		return nil, false
	}
	attrs := map[string]string{"dn": string(dnBytes)}
	_, attrList, _, _ := berReadElem(val, ap)
	for k := 0; k < len(attrList); {
		_, pa, kn, okPA := berReadElem(attrList, k)
		if !okPA {
			break
		}
		k = kn
		_, typeBytes, vp, okT := berReadElem(pa, 0)
		if !okT {
			continue
		}
		_, setBytes, _, okS := berReadElem(pa, vp)
		if !okS {
			continue
		}
		var vals []string
		for sp := 0; sp < len(setBytes); {
			_, vb, sn, okV := berReadElem(setBytes, sp)
			if !okV {
				break
			}
			sp = sn
			vals = append(vals, string(vb))
		}
		if len(vals) > 0 {
			attrs[string(typeBytes)] = strings.Join(vals, ",")
		}
	}
	return attrs, true
}

func berReadElem(b []byte, pos int) (byte, []byte, int, bool) {
	if pos+2 > len(b) {
		return 0, nil, pos, false
	}
	tag := b[pos]
	l := int(b[pos+1])
	hdr := 2
	if l&0x80 != 0 {
		num := l & 0x7f
		if num == 0 || num > 4 || pos+2+num > len(b) {
			return 0, nil, pos, false
		}
		l = 0
		for i := range num {
			l = (l << 8) | int(b[pos+2+i])
		}
		hdr = 2 + num
	}
	end := pos + hdr + l
	if end > len(b) {
		return 0, nil, pos, false
	}
	return tag, b[pos+hdr : end], end, true
}

func splitNonEmpty(raw, sep string) []string {
	var out []string
	for _, s := range strings.Split(raw, sep) {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}
