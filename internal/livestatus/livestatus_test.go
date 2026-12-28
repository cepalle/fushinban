// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func seedTestStore(t *testing.T) store.Store {
	t.Helper()
	ctx := context.Background()
	st := memory.New()
	now := time.Now().UTC()

	hosts := []domain.HostStatus{
		{
			Name: "web-01", Alias: "Frontend Web 01", Address: "10.0.1.11", Realm: "Europe",
			HostGroups: []string{"web-servers", "prod"}, State: domain.HostUp, StateType: domain.StateHard,
			Output: "OK - host alive", BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh,
			EventHandler: "restart_nginx", EventHandlerEnabled: true, ActiveModulations: []string{"peak_hours"},
			LastCheck: &now, UpdatedAt: now,
		},
		{
			Name: "payment-gw-01", Alias: "Payment GW", Address: "10.0.2.5", Realm: "US",
			HostGroups: []string{"payments", "prod"}, State: domain.HostDown, StateType: domain.StateHard,
			Output: "CRITICAL - link down", IsProblem: true, BusinessImpact: domain.ImpactHigh,
			EffectiveBusinessImpact: domain.ImpactCritical, LastCheck: &now, UpdatedAt: now,
		},
		{
			Name: "checkout-01", Alias: "Checkout", Address: "10.0.2.12", Realm: "US",
			HostGroups: []string{"payments"}, State: domain.HostUnreachable, StateType: domain.StateHard,
			Output: "UNREACHABLE", IsImpact: true, BusinessImpact: domain.ImpactCritical,
			EffectiveBusinessImpact: domain.ImpactCritical, LastCheck: &now, UpdatedAt: now,
		},
	}
	for _, h := range hosts {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatal(err)
		}
	}

	svcs := []domain.ServiceStatus{
		{
			HostName: "web-01", Description: "HTTP", DisplayName: "HTTP", Realm: "Europe",
			ServiceGroups: []string{"http-tier"}, State: domain.ServiceOK, StateType: domain.StateHard,
			Output: "HTTP OK", BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh,
			LastCheck: &now, UpdatedAt: now,
		},
		{
			HostName: "payment-gw-01", Description: "Gateway Link", DisplayName: "Gateway Link", Realm: "US",
			ServiceGroups: []string{"critical-tier"}, State: domain.ServiceCritical, StateType: domain.StateHard,
			Output: "CRITICAL - packet loss 100%", IsProblem: true, BusinessImpact: domain.ImpactCritical,
			EffectiveBusinessImpact: domain.ImpactCritical, LastCheck: &now, UpdatedAt: now,
		},
		{
			HostName: "web-01", Description: "TLS Cert", DisplayName: "TLS Cert", Realm: "Europe",
			ServiceGroups: []string{"http-tier", "critical-tier"}, State: domain.ServiceWarning, StateType: domain.StateSoft,
			Output: "WARNING - expires in 10d", BusinessImpact: domain.ImpactMedium, EffectiveBusinessImpact: domain.ImpactMedium,
			LastCheck: &now, UpdatedAt: now,
		},
	}
	for _, s := range svcs {
		if err := st.UpsertServiceStatus(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-1", ObjectType: domain.ObjectHost, HostName: "web-01", Author: "admin",
		Comment: "patch", StartTime: now.Add(-time.Minute), EndTime: now.Add(time.Hour), Active: true, CreatedAt: now,
	})
	_ = st.UpsertComment(ctx, domain.Comment{
		ID: "cmt-1", ObjectType: domain.ObjectHost, HostName: "payment-gw-01", Author: "ops",
		Content: "escalated to carrier", Persistent: true, CreatedAt: now,
	})
	_ = st.UpsertDaemon(ctx, domain.DaemonInfo{
		Name: "scheduler-1", Role: domain.RoleScheduler, Realm: "All", Address: "127.0.0.1", Port: 7768,
		Active: true, Healthy: true, Version: "2.0.0", LastHeartbeat: now, StartedAt: now,
	})
	return st
}

func TestExecute_TablesFiltersStatsAndFormats(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)

	// 1. Filters with Or: 2 and And: 2, regex (~, !~), numeric (>=, <).
	res, err := Execute(ctx, st, strings.Join([]string{
		"GET hosts",
		"Columns: name state effective_business_impact",
		"Filter: state = 1",
		"Filter: state = 2",
		"Or: 2",
		"Filter: realm = US",
		"Filter: name !~ checkout",
		"OutputFormat: json",
		"ResponseHeader: fixed16",
	}, "\n"))
	if err != nil {
		t.Fatalf("Execute hosts: %v", err)
	}
	if res.Count != 1 || res.Rows[0][0] != "payment-gw-01" || res.Rows[0][1] != 1 || res.Rows[0][2] != 5 {
		t.Fatalf("unexpected hosts result: %+v", res)
	}
	if !res.Fixed16 || res.OutputFormat != "json" {
		t.Fatalf("unexpected response metadata: %+v", res)
	}

	// Verify FormatResponse JSON + exact 16-byte fixed16 header.
	wire := FormatResponse(res, "json", true)
	if len(wire) < 16 {
		t.Fatalf("fixed16 response too short: %q", string(wire))
	}
	hdr := string(wire[:16])
	if hdr[len(hdr)-1] != '\n' {
		t.Fatalf("fixed16 header must end in newline: %q", hdr)
	}
	statusStr := strings.TrimSpace(hdr[:3])
	lenStr := strings.TrimSpace(hdr[4:15])
	bodyLen, err := strconv.Atoi(lenStr)
	if err != nil {
		t.Fatalf("parse fixed16 length %q: %v", lenStr, err)
	}
	if statusStr != "200" {
		t.Fatalf("expected status 200, got %q", statusStr)
	}
	body := wire[16:]
	if len(body) != bodyLen {
		t.Fatalf("fixed16 length mismatch: header says %d, actual body len %d", bodyLen, len(body))
	}
	var jsonRows [][]any
	if err := json.Unmarshal(body, &jsonRows); err != nil {
		t.Fatalf("unmarshal json body %q: %v", string(body), err)
	}
	if len(jsonRows) != 1 || jsonRows[0][0] != "payment-gw-01" {
		t.Fatalf("unexpected decoded json rows: %+v", jsonRows)
	}

	// 2. CSV formatting + Limit.
	csvRes, err := Execute(ctx, st, "GET hosts\nColumns: name state realm\nFilter: effective_business_impact >= 3\nLimit: 2\nOutputFormat: csv\n")
	if err != nil {
		t.Fatalf("Execute csv: %v", err)
	}
	if csvRes.Count != 2 {
		t.Fatalf("expected limit 2, got %d", csvRes.Count)
	}
	csvBytes := FormatResponse(csvRes, "csv", false)
	records, err := csv.NewReader(strings.NewReader(string(csvBytes))).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV %q: %v", string(csvBytes), err)
	}
	if len(records) != 2 || len(records[0]) != 3 {
		t.Fatalf("unexpected CSV records: %+v", records)
	}

	// 3. Stats aggregation.
	statsRes, err := Execute(ctx, st, "GET services\nStats: state = 0\nStats: state = 1\nStats: state = 2\n")
	if err != nil {
		t.Fatalf("Execute stats: %v", err)
	}
	if statsRes.Count != 1 || len(statsRes.Rows) != 1 {
		t.Fatalf("unexpected stats rows: %+v", statsRes)
	}
	if statsRes.Rows[0][0] != 1 || statsRes.Rows[0][1] != 1 || statsRes.Rows[0][2] != 1 {
		t.Fatalf("unexpected stats counts: %+v", statsRes.Rows[0])
	}

	// 4. All other tables: hostgroups, servicegroups, downtimes, comments, status, daemons.
	hgRes, err := Execute(ctx, st, "GET hostgroups\nColumns: name num_hosts num_hosts_down worst_host_state\nFilter: name = payments\n")
	if err != nil {
		t.Fatalf("Execute hostgroups: %v", err)
	}
	if hgRes.Count != 1 || hgRes.Rows[0][0] != "payments" || hgRes.Rows[0][1] != 2 || hgRes.Rows[0][2] != 1 || hgRes.Rows[0][3] != 1 {
		t.Fatalf("unexpected hostgroups result: %+v", hgRes)
	}

	sgRes, err := Execute(ctx, st, "GET servicegroups\nColumns: name num_services num_services_crit worst_service_state\nFilter: name ~ critical\n")
	if err != nil {
		t.Fatalf("Execute servicegroups: %v", err)
	}
	if sgRes.Count != 1 || sgRes.Rows[0][0] != "critical-tier" || sgRes.Rows[0][1] != 2 || sgRes.Rows[0][2] != 1 || sgRes.Rows[0][3] != 2 {
		t.Fatalf("unexpected servicegroups result: %+v", sgRes)
	}

	dtRes, err := Execute(ctx, st, "GET downtimes\nColumns: id host_name active\n")
	if err != nil || dtRes.Count != 1 || dtRes.Rows[0][0] != "dt-1" {
		t.Fatalf("unexpected downtimes result: %+v err=%v", dtRes, err)
	}

	cmtRes, err := Execute(ctx, st, "GET comments\nColumns: id host_name content\n")
	if err != nil || cmtRes.Count != 1 || cmtRes.Rows[0][0] != "cmt-1" {
		t.Fatalf("unexpected comments result: %+v err=%v", cmtRes, err)
	}

	stRes, err := Execute(ctx, st, "GET status\nColumns: total_hosts total_services daemons_healthy\n")
	if err != nil || stRes.Count != 1 || stRes.Rows[0][0] != 3 || stRes.Rows[0][1] != 3 || stRes.Rows[0][2] != 1 {
		t.Fatalf("unexpected status result: %+v err=%v", stRes, err)
	}

	dmRes, err := Execute(ctx, st, "GET daemons\nColumns: name role healthy\nFilter: role == scheduler\n")
	if err != nil || dmRes.Count != 1 || dmRes.Rows[0][0] != "scheduler-1" || dmRes.Rows[0][2] != 1 {
		t.Fatalf("unexpected daemons result: %+v err=%v", dmRes, err)
	}
}

func readFixed16Response(t *testing.T, r *bufio.Reader) (int, []byte) {
	t.Helper()
	hdr := make([]byte, 16)
	if _, err := io.ReadFull(r, hdr); err != nil {
		t.Fatalf("read fixed16 header: %v", err)
	}
	if hdr[15] != '\n' {
		t.Fatalf("fixed16 header missing trailing newline: %q", string(hdr))
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(hdr[:3])))
	if err != nil {
		t.Fatalf("parse status code from %q: %v", string(hdr), err)
	}
	length, err := strconv.Atoi(strings.TrimSpace(string(hdr[4:15])))
	if err != nil {
		t.Fatalf("parse body length from %q: %v", string(hdr), err)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		t.Fatalf("read body (%d bytes): %v", length, err)
	}
	return code, body
}

func TestTCPServer_KeepAliveConcurrentAndErrors(t *testing.T) {
	st := seedTestStore(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr := ln.Addr().String()

	ctx, cancel := context.WithCancel(context.Background())
	srv := &TCPServer{
		Store:        st,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ctx, ln)
	}()

	// 1. KeepAlive multi-query over a single TCP connection.
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial keepalive: %v", err)
	}
	br := bufio.NewReader(conn)

	// Query 1: JSON + fixed16 + KeepAlive: on.
	q1 := "GET hosts\nColumns: name state\nFilter: name = web-01\nOutputFormat: json\nResponseHeader: fixed16\nKeepAlive: on\n\n"
	if _, err := conn.Write([]byte(q1)); err != nil {
		t.Fatalf("write q1: %v", err)
	}
	code, body := readFixed16Response(t, br)
	if code != 200 {
		t.Fatalf("q1 expected 200, got %d (%s)", code, string(body))
	}
	var rows1 [][]any
	if err := json.Unmarshal(body, &rows1); err != nil {
		t.Fatalf("unmarshal q1 body: %v", err)
	}
	if len(rows1) != 1 || rows1[0][0] != "web-01" {
		t.Fatalf("unexpected q1 rows: %+v", rows1)
	}

	// Query 2 on SAME connection: CSV + Stats + KeepAlive: on.
	q2 := "GET services\nStats: state >= 1\nOutputFormat: csv\nResponseHeader: fixed16\nKeepAlive: on\n\n"
	if _, err := conn.Write([]byte(q2)); err != nil {
		t.Fatalf("write q2: %v", err)
	}
	code, body = readFixed16Response(t, br)
	if code != 200 || strings.TrimSpace(string(body)) != "2" {
		t.Fatalf("q2 expected 200 '2', got %d %q", code, string(body))
	}

	// Query 3 on SAME connection: KeepAlive: off (closes after response).
	q3 := "GET daemons\nColumns: name\nOutputFormat: csv\nResponseHeader: fixed16\nKeepAlive: off\n\n"
	if _, err := conn.Write([]byte(q3)); err != nil {
		t.Fatalf("write q3: %v", err)
	}
	code, body = readFixed16Response(t, br)
	if code != 200 || strings.TrimSpace(string(body)) != "scheduler-1" {
		t.Fatalf("q3 expected 200 'scheduler-1', got %d %q", code, string(body))
	}
	_ = conn.Close()

	// 2. Bad query returns fixed16 400 response.
	badConn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial bad query: %v", err)
	}
	if _, err := badConn.Write([]byte("INVALID_VERB hosts\nResponseHeader: fixed16\n\n")); err != nil {
		t.Fatalf("write bad query: %v", err)
	}
	code, body = readFixed16Response(t, bufio.NewReader(badConn))
	if code != 400 || !strings.Contains(string(body), "expected GET") {
		t.Fatalf("expected 400 fixed16 error, got %d %q", code, string(body))
	}
	_ = badConn.Close()

	// Bad table without explicit ResponseHeader also returns fixed16 400.
	badTblConn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial bad table: %v", err)
	}
	if _, err := badTblConn.Write([]byte("GET bogus_table\n\n")); err != nil {
		t.Fatalf("write bad table: %v", err)
	}
	code, body = readFixed16Response(t, bufio.NewReader(badTblConn))
	if code != 400 || !strings.Contains(string(body), "unsupported livestatus table") {
		t.Fatalf("expected 400 for bogus table, got %d %q", code, string(body))
	}
	_ = badTblConn.Close()

	// 3. Multiple concurrent clients.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, dialErr := net.DialTimeout("tcp", addr, 2*time.Second)
			if dialErr != nil {
				t.Errorf("concurrent dial: %v", dialErr)
				return
			}
			defer c.Close()
			_, _ = c.Write([]byte("GET status\nColumns: total_hosts\nOutputFormat: json\nResponseHeader: fixed16\n\n"))
			code, b := readFixed16Response(t, bufio.NewReader(c))
			if code != 200 || strings.TrimSpace(string(b)) != "[[3]]" {
				t.Errorf("concurrent client got %d %q", code, string(b))
			}
		}()
	}
	wg.Wait()

	// 4. Graceful shutdown on context cancel (even with an idle KeepAlive connection open).
	idleConn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial idle: %v", err)
	}
	defer idleConn.Close()
	_, _ = idleConn.Write([]byte("GET status\nColumns: total_hosts\nResponseHeader: fixed16\nKeepAlive: on\n\n"))
	code, _ = readFixed16Response(t, bufio.NewReader(idleConn))
	if code != 200 {
		t.Fatalf("idle conn expected 200, got %d", code)
	}

	cancel()
	select {
	case srvErr := <-errCh:
		if srvErr != nil {
			t.Fatalf("Serve returned error on graceful shutdown: %v", srvErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TCPServer did not shut down promptly on context cancel")
	}
}
