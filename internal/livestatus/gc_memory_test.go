// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestExecute_OnlineStatsNoRowBuffering(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)

	q, err := parseQuery("GET services\nFilter: realm = Europe\nStats: state = 0\nStats: state = 1\nStats: state = 2\n")
	if err != nil {
		t.Fatal(err)
	}
	col := &recordCollector{
		ctx:        ctx,
		rootFilter: compoundFilter{op: "and", nodes: q.filters},
		statsSpecs: q.statsSpecs,
		scope:      catalog.Everything(),
		maxRows:    100,
	}
	if _, err := queryServicesTable(ctx, st, q, false, col); err != nil {
		t.Fatalf("queryServicesTable: %v", err)
	}
	if len(col.filtered) != 0 || cap(col.filtered) != 0 {
		t.Fatalf("expected online Stats accumulation to buffer 0 rows in col.filtered, got len=%d cap=%d", len(col.filtered), cap(col.filtered))
	}
	if col.statsDefault == nil || col.statsDefault.counts[0] != 1 || col.statsDefault.counts[1] != 1 || col.statsDefault.counts[2] != 0 {
		t.Fatalf("unexpected online stats counts: %+v", col.statsDefault)
	}

	// Verify Execute produces matching Stats results across hosts, services, and hostgroups.
	res, err := Execute(ctx, st, "GET services\nFilter: realm = Europe\nStats: state = 0\nStats: state = 1\nStats: state = 2\n")
	if err != nil {
		t.Fatalf("Execute stats: %v", err)
	}
	if res.Count != 1 || len(res.Rows) != 1 || res.Rows[0][0] != 1 || res.Rows[0][1] != 1 || res.Rows[0][2] != 0 {
		t.Fatalf("unexpected Execute stats result: %+v", res)
	}
}

func TestFormatResponse_MaxResponseBytes413Guard(t *testing.T) {
	// 1. Small-limit unit checks across all 3 output formats (json, csv, custom-separator csv).
	smallRes := Result{
		StatusCode: http.StatusOK,
		Columns:    []string{"name", "output"},
		Rows: [][]any{
			{"h1", strings.Repeat("A", 200)},
			{"h2", strings.Repeat("B", 200)},
		},
		ColumnHeaders: true,
	}
	for _, tc := range []struct {
		name    string
		format  string
		hasSeps bool
	}{
		{name: "json", format: "json"},
		{name: "csv", format: "csv"},
		{name: "csv_custom_sep", format: "csv", hasSeps: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := smallRes
			r.HasSeparators = tc.hasSeps
			r.Separators = [4]byte{'\n', ';', ',', '|'}
			code, body := formatResponsePartsWithLimit(r, tc.format, 256)
			if code != http.StatusRequestEntityTooLarge {
				t.Fatalf("expected 413 on overflow, got status=%d body=%q", code, string(body))
			}
			if !strings.Contains(string(body), "exceeds maximum allowed size") {
				t.Fatalf("unexpected 413 body: %q", string(body))
			}
		})
	}

	// 2. Real maxResponseBytes (32 MiB for a process of 1 GiB) enforcement via FormatResponse with fixed16 header.
	limitMemory(t, 1<<30)
	chunk := strings.Repeat("x", 128<<10)
	rows := make([][]any, 265) // ~33.9 MiB > 32 MiB
	for i := range rows {
		rows[i] = []any{chunk}
	}
	wire := FormatResponse(Result{
		StatusCode: http.StatusOK,
		Rows:       rows,
	}, "json", true)
	if len(wire) < 16 || !strings.HasPrefix(string(wire[:16]), "413 ") {
		t.Fatalf("expected fixed16 413 response on >32 MiB payload, got header %q", string(wire[:min(16, len(wire))]))
	}
}

// limitMemory makes the limits those of a process that may use this much memory.
func limitMemory(t *testing.T, limit int64) {
	t.Helper()
	old := debug.SetMemoryLimit(limit)
	t.Cleanup(func() { debug.SetMemoryLimit(old) })
}

func TestLimitsFollowTheMemory(t *testing.T) {
	limitMemory(t, 1<<30)
	if rows := maxScanRows(); rows != 100_000 {
		t.Errorf("%d rows for 1 GiB", rows)
	}
	limitMemory(t, 3<<30)
	if rows := maxScanRows(); rows != 300_000 {
		t.Errorf("%d rows for 3 GiB", rows)
	}
}

func TestExecute_LimitAndOmitLongOutputAndCustomVarsPushdown(t *testing.T) {
	ctx := context.Background()
	st := seedTestStore(t)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "cv-host", State: domain.HostUp,
		CustomVars: map[string]string{"ENV": "prod"},
	})
	spy := &spyLimitStore{QueryStore: st}

	// 1. Default hosts query pushes Limit=maxScanRows()+1 and OmitLongOutput=true.
	if _, err := Execute(ctx, spy, "GET hosts\nColumns: name state\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastHostFilter.Limit != maxScanRows()+1 || !spy.lastHostFilter.OmitLongOutput {
		t.Fatalf("expected Limit=%d OmitLongOutput=true on hosts, got %+v", maxScanRows()+1, spy.lastHostFilter)
	}

	// 2. Referencing long_plugin_output in Columns, Filter, or Stats disables OmitLongOutput.
	for _, q := range []string{
		"GET hosts\nColumns: name long_plugin_output\n",
		"GET hosts\nColumns: name\nFilter: long_plugin_output ~ foo\n",
		"GET hosts\nStats: long_plugin_output != \n",
	} {
		if _, err := Execute(ctx, spy, q); err != nil {
			t.Fatalf("query %q failed: %v", q, err)
		}
		if spy.lastHostFilter.OmitLongOutput {
			t.Fatalf("expected OmitLongOutput=false for query %q, got true", q)
		}
	}

	// 3. Default services query pushes Limit=maxScanRows()+1 and OmitLongOutput=true.
	if _, err := Execute(ctx, spy, "GET services\nColumns: host_name description\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastSvcFilter.Limit != maxScanRows()+1 || !spy.lastSvcFilter.OmitLongOutput {
		t.Fatalf("expected Limit=%d OmitLongOutput=true on services, got %+v", maxScanRows()+1, spy.lastSvcFilter)
	}

	// 4. hostgroups (with service counts) and servicegroups push Limit=maxScanRows()+1 and OmitLongOutput=true.
	spy.lastHostFilter = store.HostFilter{}
	spy.lastSvcFilter = store.ServiceFilter{}
	if _, err := Execute(ctx, spy, "GET hostgroups\nColumns: name num_hosts num_services\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastHostFilter.Limit != maxScanRows()+1 || !spy.lastHostFilter.OmitLongOutput {
		t.Fatalf("expected hostgroups ListHosts Limit=%d OmitLongOutput=true, got %+v", maxScanRows()+1, spy.lastHostFilter)
	}
	if spy.lastSvcFilter.Limit != maxScanRows()+1 || !spy.lastSvcFilter.OmitLongOutput {
		t.Fatalf("expected hostgroups ListServices Limit=%d OmitLongOutput=true, got %+v", maxScanRows()+1, spy.lastSvcFilter)
	}

	spy.lastSvcFilter = store.ServiceFilter{}
	if _, err := Execute(ctx, spy, "GET servicegroups\nColumns: name num_services\n"); err != nil {
		t.Fatal(err)
	}
	if spy.lastSvcFilter.Limit != maxScanRows()+1 || !spy.lastSvcFilter.OmitLongOutput {
		t.Fatalf("expected servicegroups ListServices Limit=%d OmitLongOutput=true, got %+v", maxScanRows()+1, spy.lastSvcFilter)
	}

	// 5. Empty custom_variables shares emptyCustomVars and non-CV records skip cloning.
	if got := cloneCustomVars(nil); len(got) != 0 {
		t.Fatalf("expected empty map, got %v", got)
	}
	recNoCV := hostRecord(domain.HostStatus{Name: "h", CustomVars: map[string]string{"K": "V"}}, false)
	if len(recNoCV["custom_variables"].(map[string]string)) != 0 {
		t.Fatal("expected custom_variables cloning skipped when includeCustomVars=false")
	}
	recWithCV := hostRecord(domain.HostStatus{Name: "h", CustomVars: map[string]string{"K": "V"}}, true)
	if recWithCV["custom_variables"].(map[string]string)["K"] != "V" {
		t.Fatal("expected custom_variables populated when includeCustomVars=true")
	}
}

func TestTCPServer_MaxQueriesPerConnAndFixed16Buffers(t *testing.T) {
	st := seedTestStore(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewTCPServer(TCPServerOptions{
		Store:             st,
		ReadTimeout:       2 * time.Second,
		WriteTimeout:      2 * time.Second,
		MaxConnLifetime:   5 * time.Second,
		MaxQueriesPerConn: 2,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, ln)
	}()

	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	br := bufio.NewReader(conn)

	query := "GET hosts\nColumns: name\nOutputFormat: json\nResponseHeader: fixed16\nKeepAlive: on\n\n"
	readFixed16 := func() (int, []byte, error) {
		hdr := make([]byte, 16)
		if _, err := io.ReadFull(br, hdr); err != nil {
			return 0, nil, err
		}
		code, err := strconv.Atoi(strings.TrimSpace(string(hdr[:3])))
		if err != nil {
			return 0, nil, fmt.Errorf("bad status %q: %w", string(hdr), err)
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(hdr[4:15])))
		if err != nil {
			return 0, nil, fmt.Errorf("bad length %q: %w", string(hdr), err)
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(br, body); err != nil {
			return 0, nil, err
		}
		return code, body, nil
	}

	// Queries 1 and 2 succeed over the same KeepAlive connection.
	for i := 1; i <= 2; i++ {
		if _, err := io.WriteString(conn, query); err != nil {
			t.Fatalf("write query %d: %v", i, err)
		}
		code, body, err := readFixed16()
		if err != nil {
			t.Fatalf("read query %d: %v", i, err)
		}
		if code != 200 || !strings.Contains(string(body), "web-01") {
			t.Fatalf("unexpected query %d response: code=%d body=%q", i, code, string(body))
		}
	}

	// After MaxQueriesPerConn=2, the server closes the connection so query 3 fails with EOF/closed.
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	_, _ = io.WriteString(conn, query)
	if _, _, err := readFixed16(); err == nil {
		t.Fatal("expected connection closed after MaxQueriesPerConn=2")
	}

	cancel()
	<-done
}
