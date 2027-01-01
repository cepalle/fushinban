// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/wire/ber"
)

func TestLot5_VMwareSyncLifecycle_CreateDisappearAndErrorSafety(t *testing.T) {
	ctx := context.Background()
	mode := "two_vms"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/com/vmware/cis/session" {
			_, _ = w.Write([]byte(`{"value":"tok-123"}`))
			return
		}
		if r.URL.Path == "/rest/vcenter/vm" {
			switch mode {
			case "error":
				w.WriteHeader(http.StatusInternalServerError)
				return
			case "two_vms":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"value": []map[string]any{
						{"vm": "vm-101", "name": "pay-api-01", "power_state": "POWERED_ON", "guest_os": "Ubuntu Linux", "ip_address": "10.20.1.10", "folder": "Production/Payments", "labels": map[string]string{"env": "prod"}},
						{"vm": "vm-102", "name": "pay-api-02", "power_state": "POWERED_ON", "guest_os": "Ubuntu Linux", "ip_address": "10.20.1.11", "folder": "Production/Payments", "labels": map[string]string{"env": "prod"}},
					},
				})
				return
			case "one_vm":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"value": []map[string]any{
						{"vm": "vm-101", "name": "pay-api-01", "power_state": "POWERED_ON", "guest_os": "Ubuntu Linux", "ip_address": "10.20.1.10", "folder": "Production/Payments", "labels": map[string]string{"env": "prod"}},
					},
				})
				return
			}
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	reg := &Registry{HTTPClient: srv.Client()}
	col, err := reg.For("vmware")
	if err != nil {
		t.Fatal(err)
	}
	src := domain.CollectorSource{
		Name:       "vcenter-prod",
		SourceType: "vmware",
		Address:    srv.URL,
		OutputFile: "sources/vcenter-prod.cfg",
		Realm:      "eu-west",
		Enabled:    true,
		Interval:   15 * time.Minute,
	}
	rules := []domain.DiscoveryRule{
		{
			Name:          "payments-linux",
			OS:            "linux",
			MatchesFolder: "Production/Payments",
			MatchesLabels: []string{"env=prod"},
			HostPattern:   "pay-api-*",
			HostTemplate:  "pack-linux-host",
			AddHostGroups: []string{"payments"},
		},
	}

	// 1. Two VMs created -> proposed draft applies template + group + external ID!
	out1, err := SyncSource(ctx, src, col, map[string]string{}, rules, "admin")
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if out1.Run.Status != "ok" || out1.Run.AddedCount != 2 || out1.Draft == nil {
		t.Fatalf("expected 2 added assets and a staged draft, got %+v", out1)
	}
	if !strings.Contains(out1.ProposedCfg, "pack-linux-host") || !strings.Contains(out1.ProposedCfg, "payments") {
		t.Fatalf("expected discovery rule template/group applied, got:\n%s", out1.ProposedCfg)
	}

	// 2. VM pay-api-02 disappears -> flagged in MissingAssets, NEVER auto-deleted!
	mode = "one_vm"
	out2, err := SyncSource(ctx, src, col, map[string]string{src.OutputFile: out1.ProposedCfg}, rules, "admin")
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if out2.Run.MissingCount != 1 || len(out2.MissingAssets) != 1 || out2.MissingAssets[0] != "pay-api-02" {
		t.Fatalf("expected pay-api-02 flagged missing, got %+v", out2)
	}
	if !strings.Contains(out2.ProposedCfg, "pay-api-02") {
		t.Fatalf("safety violation: missing VM must NOT be auto-deleted from config:\n%s", out2.ProposedCfg)
	}

	// 3. vCenter returns 500 error -> Status="error", ZERO draft, ZERO deletions!
	mode = "error"
	out3, err := SyncSource(ctx, src, col, map[string]string{src.OutputFile: out1.ProposedCfg}, rules, "admin")
	if err == nil || out3.Run.Status != "error" || out3.Draft != nil || out3.Run.MissingCount != 0 {
		t.Fatalf("expected error status with zero deletions and no draft, got err=%v out=%+v", err, out3)
	}
}

func TestLot5_CloudKubernetesCSVAndChunkedNetworkCollectors(t *testing.T) {
	ctx := context.Background()

	// AWS EC2 Reservations JSON mock
	awsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Reservations":[{"Instances":[{"InstanceId":"i-abc","PrivateIpAddress":"10.0.1.5","Tags":[{"Key":"Name","Value":"ec2-web-1"},{"Key":"env","Value":"prod"}]}]}]}`))
	}))
	defer awsSrv.Close()

	// Kubernetes API mock
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/nodes" {
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"k8s-node-1","uid":"u1","labels":{"role":"worker"}},"status":{"addresses":[{"type":"InternalIP","address":"10.50.0.2"}],"nodeInfo":{"osImage":"Ubuntu 24.04"}}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer k8sSrv.Close()

	// CSV HTTP mock
	csvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("host_name,address,os,groups,ports\ncmdb-01,10.9.0.1,Linux,core,22;443\n"))
	}))
	defer csvSrv.Close()

	reg := &Registry{HTTPClient: awsSrv.Client()}
	awsCol, _ := reg.For("aws")
	awsAssets, err := awsCol.Collect(ctx, domain.CollectorSource{Name: "aws", SourceType: "aws", Address: awsSrv.URL}, Credentials{})
	if err != nil || len(awsAssets) != 1 || awsAssets[0].HostName != "ec2-web-1" {
		t.Fatalf("aws collector: assets=%+v err=%v", awsAssets, err)
	}

	k8sCol, _ := reg.For("kubernetes")
	k8sAssets, err := k8sCol.Collect(ctx, domain.CollectorSource{Name: "k8s", SourceType: "kubernetes", Address: k8sSrv.URL}, Credentials{Token: "t"})
	if err != nil || len(k8sAssets) != 1 || k8sAssets[0].HostName != "k8s-node-1" {
		t.Fatalf("k8s collector: assets=%+v err=%v", k8sAssets, err)
	}

	csvCol, _ := reg.For("csv")
	csvAssets, err := csvCol.Collect(ctx, domain.CollectorSource{Name: "csv", SourceType: "csv", Address: csvSrv.URL}, Credentials{})
	if err != nil || len(csvAssets) != 1 || csvAssets[0].HostName != "cmdb-01" || len(csvAssets[0].OpenPorts) != 2 {
		t.Fatalf("csv collector: assets=%+v err=%v", csvAssets, err)
	}

	// Chunked CIDR expansion past 256 addresses (/22 = 1024 addresses -> 8 chunks of 128).
	chunks, err := ExpandCIDRChunks("10.10.0.0/22", 128)
	if err != nil || len(chunks) != 8 || len(chunks[0]) != 128 {
		t.Fatalf("expected 8 chunks of 128 for /22, got len=%d err=%v", len(chunks), err)
	}
}

func TestLot5_HostAnalyzer_WinRMAndSNMP(t *testing.T) {
	ctx := context.Background()

	// 1. Mock WinRM server returning OS, logical disks, and auto-start services.
	winrmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf strings.Builder
		_, _ = buf.WriteString("")
		bodyBytes := make([]byte, 4096)
		n, _ := r.Body.Read(bodyBytes)
		q := string(bodyBytes[:n])
		w.Header().Set("Content-Type", "application/soap+xml")
		switch {
		case strings.Contains(q, "Win32_OperatingSystem"):
			_, _ = w.Write([]byte(`<Envelope><Body><Items><OS><Caption>Windows Server 2022</Caption></OS></Items></Body></Envelope>`))
		case strings.Contains(q, "Win32_LogicalDisk"):
			_, _ = w.Write([]byte(`<Envelope><Body><Items><D><DeviceID>C:</DeviceID></D><D><DeviceID>D:</DeviceID></D></Items></Body></Envelope>`))
		case strings.Contains(q, "Win32_Service"):
			_, _ = w.Write([]byte(`<Envelope><Body><Items><S><Name>W3SVC</Name><State>Running</State></S></Items></Body></Envelope>`))
		}
	}))
	defer winrmSrv.Close()

	winRes, err := AnalyzeHost(ctx, HostAnalyzeRequest{
		HostName: "win-app-01",
		Address:  winrmSrv.URL,
		Protocol: "winrm",
		Username: "admin",
		Password: "secret",
	}, winrmSrv.Client(), netguard.Policy{AllowLoopback: true})
	if err != nil {
		t.Fatalf("WinRM AnalyzeHost: %v", err)
	}
	if len(winRes.DiscoveredDisks) != 2 || len(winRes.DiscoveredServices) != 1 || !strings.Contains(winRes.GeneratedCfg, "pack-windows-host") {
		t.Fatalf("unexpected WinRM analysis: %+v", winRes)
	}

	// 2. Mock SNMPv2c UDP responder echoing request-id & community and serving multi-OID varbinds.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	var snmpMu sync.Mutex
	var seenPeers []string
	var seenReqIDs []int64
	oidValues := map[string]string{
		"1.3.6.1.2.1.1.1.0":        "Linux app-edge 6.8.0 Ubuntu",
		"1.3.6.1.2.1.1.5.0":        "app-edge-sysname",
		"1.3.6.1.2.1.25.2.3.1.3.1": "/",
		"1.3.6.1.2.1.2.2.1.2.1":    "eth0",
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, rErr := pc.ReadFrom(buf)
			if rErr != nil || n == 0 {
				return
			}
			msgBody, _, err := ber.ExpectTLV(buf[:n], ber.TagSequence, "msg")
			if err != nil {
				continue
			}
			_, rest, err := ber.ExpectTLV(msgBody, ber.TagInteger, "ver")
			if err != nil {
				continue
			}
			commBytes, rest, err := ber.ExpectTLV(rest, ber.TagOctetString, "comm")
			if err != nil {
				continue
			}
			pduBody, _, err := ber.ExpectTLV(rest, ber.PDUGetRequest, "pdu")
			if err != nil {
				continue
			}
			reqIDBytes, pduRest, err := ber.ExpectTLV(pduBody, ber.TagInteger, "reqid")
			if err != nil {
				continue
			}
			reqID, err := ber.DecodeInt(reqIDBytes)
			if err != nil {
				continue
			}
			_, pduRest, _ = ber.ExpectTLV(pduRest, ber.TagInteger, "err")
			_, pduRest, _ = ber.ExpectTLV(pduRest, ber.TagInteger, "erridx")
			vbListBytes, _, err := ber.ExpectTLV(pduRest, ber.TagSequence, "vblist")
			if err != nil {
				continue
			}
			vbs, err := ber.DecodeVarBindList(vbListBytes, ber.MaxVarBinds)
			if err != nil {
				continue
			}
			snmpMu.Lock()
			seenPeers = append(seenPeers, addr.String())
			seenReqIDs = append(seenReqIDs, reqID)
			snmpMu.Unlock()

			// First send a stray packet with wrong request-id to verify validation ignores it.
			var vbOut []byte
			for _, vb := range vbs {
				oidB, _ := ber.EncodeOID(vb.OID)
				var valTLV []byte
				if s, ok := oidValues[vb.OID]; ok {
					valTLV = berOctet(s)
				} else {
					valTLV = ber.EncodeTLV(ber.TagNoSuchInstance, nil)
				}
				vbOut = append(vbOut, ber.EncodeTLV(ber.TagSequence, append(oidB, valTLV...))...)
			}
			vbList := ber.EncodeTLV(ber.TagSequence, vbOut)
			buildResp := func(id int64, comm string) []byte {
				rb := append(ber.EncodeInt(id), ber.EncodeInt(0)...)
				rb = append(rb, ber.EncodeInt(0)...)
				rb = append(rb, vbList...)
				mb := append(ber.EncodeInt(ber.SNMPVersion2c), berOctet(comm)...)
				mb = append(mb, ber.EncodeTLV(ber.PDUGetResponse, rb)...)
				return ber.EncodeTLV(ber.TagSequence, mb)
			}
			_, _ = pc.WriteTo(buildResp(reqID+999, string(commBytes)), addr)
			_, _ = pc.WriteTo(buildResp(reqID, "wrong-comm"), addr)
			_, _ = pc.WriteTo(buildResp(reqID, string(commBytes)), addr)
		}
	}()
	udpAddr := pc.LocalAddr().(*net.UDPAddr)
	snmpRes, err := AnalyzeHost(ctx, HostAnalyzeRequest{
		HostName:  "linux-edge-01",
		Address:   "127.0.0.1",
		Port:      udpAddr.Port,
		Protocol:  "snmp",
		Community: "public",
	}, nil, netguard.Policy{AllowLoopback: true})
	if err != nil {
		t.Fatalf("SNMP AnalyzeHost: %v", err)
	}
	if snmpRes.DetectedOS != "Linux" || !strings.Contains(snmpRes.GeneratedCfg, "pack-linux-host") {
		t.Fatalf("unexpected SNMP analysis: %+v", snmpRes)
	}
	if len(snmpRes.DiscoveredDisks) != 1 || snmpRes.DiscoveredDisks[0] != "/" || len(snmpRes.Interfaces) != 1 || snmpRes.Interfaces[0] != "eth0" {
		t.Fatalf("expected multi-OID storage/interface discovery, got %+v", snmpRes)
	}
	// All SNMP exchanges in one AnalyzeHost call should share one client UDP socket and vary reqID.
	snmpMu.Lock()
	peers := append([]string(nil), seenPeers...)
	reqIDs := append([]int64(nil), seenReqIDs...)
	snmpMu.Unlock()
	if len(peers) < 4 {
		t.Fatalf("expected >=4 SNMP exchanges, got %d", len(peers))
	}
	for i := 1; i < len(peers); i++ {
		if peers[i] != peers[0] {
			t.Fatalf("expected single reused UDP socket, got peers %v", peers)
		}
		if reqIDs[i] == reqIDs[i-1] {
			t.Fatalf("expected varying SNMP request IDs, got %v", reqIDs)
		}
	}
}
