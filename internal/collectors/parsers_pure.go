// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// parseVMwareVMs decodes a VMware vSphere REST /rest/vcenter/vm JSON response
// into CollectedAsset records, skipping powered-off virtual machines.
func parseVMwareVMs(body []byte, defaultFolder, realm string) ([]CollectedAsset, error) {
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
	if err := json.Unmarshal(body, &vmList); err != nil {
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
			Folder:     firstNonEmpty(vm.Folder, defaultFolder),
			Realm:      realm,
			Tags:       append([]string{"vmware"}, vm.Tags...),
			Labels:     vm.Labels,
		})
	}
	return assets, nil
}

// parseCloudInventoryPayload decodes multi-cloud JSON inventory payloads across
// AWS (Reservations/Instances), Azure (value[]), GCP (items[] / zones),
// OVH (bare array), and Scaleway (servers[]).
func parseCloudInventoryPayload(provider, realm string, body []byte) ([]CollectedAsset, error) {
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

// parseKubernetesNodes decodes a Kubernetes /api/v1/nodes JSON list into CollectedAssets.
func parseKubernetesNodes(body []byte, realm string) ([]CollectedAsset, error) {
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
	if err := json.Unmarshal(body, &nodeList); err != nil {
		return nil, fmt.Errorf("decode kubernetes nodes: %w", err)
	}
	assets := make([]CollectedAsset, 0, len(nodeList.Items))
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
			Realm:      realm,
			Labels:     n.Metadata.Labels,
			Tags:       []string{"kubernetes", "k8s-node"},
			OpenPorts:  []int{10250},
		})
	}
	return assets, nil
}

// parseKubernetesServices decodes a Kubernetes /api/v1/.../services JSON list
// into CollectedAssets, skipping headless services (ClusterIP == "" or "None").
func parseKubernetesServices(body []byte, realm string) ([]CollectedAsset, error) {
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
	if err := json.Unmarshal(body, &svcList); err != nil {
		return nil, fmt.Errorf("decode kubernetes services: %w", err)
	}
	assets := make([]CollectedAsset, 0, len(svcList.Items))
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
			Realm:      realm,
			Labels:     s.Metadata.Labels,
			Tags:       []string{"kubernetes", "k8s-service"},
			OpenPorts:  ports,
		})
	}
	return assets, nil
}

// parseCSVAssets parses an inventory CSV payload (header row + data rows) into CollectedAssets.
func parseCSVAssets(data []byte, defaultRealm string) ([]CollectedAsset, error) {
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
			Realm:      firstNonEmpty(cell(row, "realm"), defaultRealm),
			Groups:     splitNonEmpty(cell(row, "groups"), ";"),
			Tags:       splitNonEmpty(cell(row, "tags"), ";"),
			OpenPorts:  ports,
		})
	}
	return assets, nil
}

// parseHTTPJSONAssets decodes either a direct JSON array of CollectedAsset or
// an object wrapping assets/items/hosts.
func parseHTTPJSONAssets(body []byte) ([]CollectedAsset, error) {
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

// mapLDAPEntriesToAssets maps decoded LDAP directory attribute maps into host
// (computer/dNSHostName) and contact (mail) CollectedAssets.
func mapLDAPEntriesToAssets(entries []map[string]string, baseDN, realm string) []CollectedAsset {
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
				Realm:      realm,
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
	return assets
}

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

func splitNonEmpty(raw, sep string) []string {
	var out []string
	for _, s := range strings.Split(raw, sep) {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}
