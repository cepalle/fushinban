// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"slices"
	"testing"
)

func TestParseVMwareVMs(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		defaultFolder string
		realm         string
		wantCount     int
		wantHost      string
		wantFolder    string
		wantErr       bool
	}{
		{
			name:          "skips_powered_off_and_applies_default_folder",
			body:          `{"value":[{"vm":"vm-1","name":"app-01","power_state":"POWERED_ON","guest_os":"Ubuntu","ip_address":"10.0.0.1","tags":["tier1"]},{"vm":"vm-2","name":"off-01","power_state":"POWERED_OFF"}]}`,
			defaultFolder: "Prod",
			realm:         "eu",
			wantCount:     1,
			wantHost:      "app-01",
			wantFolder:    "Prod",
		},
		{
			name:    "invalid_json",
			body:    `{not-json`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseVMwareVMs([]byte(tc.body), tc.defaultFolder, tc.realm)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if len(got) != tc.wantCount {
				t.Fatalf("len = %d, want %d", len(got), tc.wantCount)
			}
			if got[0].HostName != tc.wantHost || got[0].Folder != tc.wantFolder || got[0].Realm != tc.realm {
				t.Fatalf("asset = %+v", got[0])
			}
		})
	}
}

func TestParseKubernetesNodesAndServices(t *testing.T) {
	nodeJSON := `{"items":[{"metadata":{"name":"node-1","uid":"u1","labels":{"role":"worker"}},"status":{"addresses":[{"type":"Hostname","address":"node-1"},{"type":"InternalIP","address":"10.1.0.5"}],"nodeInfo":{"osImage":"Debian 12"}}},{"metadata":{"name":"node-2"},"status":{}}]}`
	nodes, err := parseKubernetesNodes([]byte(nodeJSON), "k8s-eu")
	if err != nil || len(nodes) != 2 {
		t.Fatalf("nodes = %+v, err=%v", nodes, err)
	}
	if nodes[0].Address != "10.1.0.5" || nodes[0].ExternalID != "k8s-node:u1" || nodes[1].Address != "node-2" || nodes[1].OS != "linux" {
		t.Fatalf("unexpected nodes: %+v", nodes)
	}
	if _, err := parseKubernetesNodes([]byte(`bad`), ""); err == nil {
		t.Fatal("expected error for malformed nodes JSON")
	}

	svcJSON := `{"items":[{"metadata":{"name":"api","namespace":"prod","uid":"s1"},"spec":{"clusterIP":"10.96.0.10","ports":[{"port":80},{"port":443}]}},{"metadata":{"name":"headless","namespace":"prod"},"spec":{"clusterIP":"None"}}]}`
	svcs, err := parseKubernetesServices([]byte(svcJSON), "k8s-eu")
	if err != nil || len(svcs) != 1 {
		t.Fatalf("svcs = %+v, err=%v", svcs, err)
	}
	if svcs[0].HostName != "prod-api" || svcs[0].Address != "10.96.0.10" || !slices.Equal(svcs[0].OpenPorts, []int{80, 443}) {
		t.Fatalf("unexpected svc: %+v", svcs[0])
	}
	if _, err := parseKubernetesServices([]byte(`bad`), ""); err == nil {
		t.Fatal("expected error for malformed services JSON")
	}
}

func TestParseCSVAssets(t *testing.T) {
	tests := []struct {
		name      string
		csv       string
		realm     string
		wantCount int
		wantErr   bool
	}{
		{
			name:      "header_only",
			csv:       "host_name,address\n",
			wantCount: 0,
		},
		{
			name: "aliases_ports_groups_tags_and_blank_row",
			csv: "hostname,ip,os,groups,tags,ports,realm\n" +
				"web-1,10.0.0.1,Linux,web;prod,blue;canary,22;443;99999;bad,\n" +
				",,,,,,\n" +
				"db-1,10.0.0.2,Linux,db,,5432,us-east\n",
			realm:     "eu-west",
			wantCount: 2,
		},
		{
			name:    "malformed_quotes",
			csv:     "host_name,address\n\"unclosed,10.0.0.1\n",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCSVAssets([]byte(tc.csv), tc.realm)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if len(got) != tc.wantCount {
				t.Fatalf("len = %d, want %d (%+v)", len(got), tc.wantCount, got)
			}
			if tc.wantCount == 2 {
				if got[0].Realm != "eu-west" || !slices.Equal(got[0].OpenPorts, []int{22, 443}) || !slices.Equal(got[0].Groups, []string{"web", "prod"}) {
					t.Errorf("got[0] = %+v", got[0])
				}
				if got[1].Realm != "us-east" {
					t.Errorf("got[1].Realm = %q, want us-east", got[1].Realm)
				}
			}
		})
	}
}

func TestParseHTTPJSONAssets(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantHosts []string
		wantErr   bool
	}{
		{name: "direct_array", body: `[{"host_name":"a","address":"10.0.0.1"}]`, wantHosts: []string{"a"}},
		{name: "assets_wrapper", body: `{"assets":[{"host_name":"b","address":"10.0.0.2"}]}`, wantHosts: []string{"b"}},
		{name: "items_wrapper", body: `{"items":[{"host_name":"c","address":"10.0.0.3"}]}`, wantHosts: []string{"c"}},
		{name: "hosts_wrapper", body: `{"hosts":[{"host_name":"d","address":"10.0.0.4"}]}`, wantHosts: []string{"d"}},
		{name: "empty_wrapper", body: `{"hosts":[]}`, wantHosts: nil},
		{name: "invalid_json", body: `{bad`, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseHTTPJSONAssets([]byte(tc.body))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, tc.wantErr)
			}
			var names []string
			for _, a := range got {
				names = append(names, a.HostName)
			}
			if !slices.Equal(names, tc.wantHosts) {
				t.Fatalf("hosts = %v, want %v", names, tc.wantHosts)
			}
		})
	}
}

func TestMapLDAPEntriesToAssets(t *testing.T) {
	entries := []map[string]string{
		{"dn": "cn=srv1,dc=example", "cn": "srv1", "dNSHostName": "srv1.example.com", "operatingSystem": "Windows Server 2022"},
		{"dn": "cn=srv2,dc=example", "sAMAccountName": "srv2", "objectClass": "top,computer"},
		{"dn": "cn=alice,dc=example", "cn": "alice", "displayName": "Alice Smith", "mail": "alice@example.com", "telephoneNumber": "+33123456"},
		{"dn": "ou=empty,dc=example", "objectClass": "organizationalUnit"},
	}

	got := mapLDAPEntriesToAssets(entries, "dc=example", "corp")
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(got), got)
	}
	if got[0].Kind != "host" || got[0].Address != "srv1.example.com" || got[0].Realm != "corp" {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1].Kind != "host" || got[1].HostName != "srv2" || got[1].Address != "srv2" {
		t.Errorf("got[1] = %+v", got[1])
	}
	if got[2].Kind != "contact" || got[2].Email != "alice@example.com" || got[2].Alias != "Alice Smith" || got[2].Pager != "+33123456" {
		t.Errorf("got[2] = %+v", got[2])
	}
}

func TestExpandCIDRChunks_ErrorsAndDefaults(t *testing.T) {
	chunks, err := ExpandCIDRChunks("10.0.0.1, 10.0.0.2/30", 0)
	if err != nil || len(chunks) != 1 || len(chunks[0]) != 5 {
		t.Fatalf("chunks = %v, err=%v", chunks, err)
	}
	if _, err := ExpandCIDRChunks("not-a/cidr", 10); err == nil {
		t.Fatal("expected error for invalid CIDR")
	}
	if _, err := ExpandCIDRChunks("10.0.0.0/15", 10); err == nil {
		t.Fatal("expected error for CIDR larger than /16")
	}
}

func FuzzParseCSVAssets(f *testing.F) {
	f.Add([]byte("host_name,address,ports\nweb-1,10.0.0.1,22;443\n"))
	f.Add([]byte("hostname,ip,groups,tags\na,b,g1;g2,t1\n"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = parseCSVAssets(data, "default")
	})
}
