// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

var metricsTime = time.Unix(1700000000, 0).UTC()

func perfBrok(t *testing.T, points ...domain.PerfdataPoint) []domain.Brok {
	t.Helper()
	for i := range points {
		points[i].Time = metricsTime
	}
	return []domain.Brok{
		mustBrok(t, 1, domain.BrokComment, metricsTime, domain.Comment{}),
		mustBrok(t, 2, domain.BrokPerfdata, metricsTime, domain.PerfdataBatchPayload{Points: points}),
	}
}

func samplePoints() []domain.PerfdataPoint {
	return []domain.PerfdataPoint{
		{HostName: "web.example.com", ServiceDesc: "Disk C:\\", Metric: "/ used", Value: 1.5e9, UOM: "B", Warn: new(2e9), Max: new(4e9)},
		{HostName: "web.example.com", Metric: "rta", Value: 0.25, UOM: "ms"},
	}
}

func TestGraphiteModule(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	conns := make(chan net.Conn, 4)
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			conns <- conn
		}
	}()

	m := &graphiteModule{}
	if err := m.Init(t.Context(), map[string]any{"addr": ln.Addr().String(), "prefix": "prod.", "thresholds": "yes", "allow_loopback": true}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	read := func(conn net.Conn, want ...string) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		r := bufio.NewReader(conn)
		for _, line := range want {
			got, err := r.ReadString('\n')
			if err != nil || got != line+"\n" {
				t.Fatalf("got %q (%v), want %q", got, err, line)
			}
		}
	}
	want := []string{
		"prod.web_example_com.Disk_C__.__used 1500000000 1700000000",
		"prod.web_example_com.Disk_C__.__used_warn 2000000000 1700000000",
		"prod.web_example_com.Disk_C__.__used_max 4000000000 1700000000",
		"prod.web_example_com.__HOST__.rta 0.25 1700000000",
	}
	if err := m.HandleBroks(t.Context(), perfBrok(t, samplePoints()...)); err != nil {
		t.Fatal(err)
	}
	first := <-conns
	read(first, want...)

	// Carbon restarted: nothing is lost.
	_ = first.Close()
	time.Sleep(20 * time.Millisecond)
	if err := m.HandleBroks(t.Context(), perfBrok(t, samplePoints()...)); err != nil {
		t.Fatal(err)
	}
	second := <-conns
	defer func() { _ = second.Close() }()
	read(second, want...)
}

func TestGraphiteModuleOverUDP(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	m := &graphiteModule{}
	if err := m.Init(t.Context(), map[string]any{"addr": pc.LocalAddr().String(), "network": "udp", "allow_loopback": true}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	points := make([]domain.PerfdataPoint, 100)
	for i := range points {
		points[i] = domain.PerfdataPoint{HostName: "web", ServiceDesc: "load", Metric: "load1", Value: float64(i)}
	}
	if err := m.HandleBroks(t.Context(), perfBrok(t, points...)); err != nil {
		t.Fatal(err)
	}
	buf, lines := make([]byte, 4096), 0
	for lines < len(points) {
		_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			t.Fatalf("after %d lines: %v", lines, err)
		}
		if n > graphiteDatagram || buf[n-1] != '\n' {
			t.Fatalf("bad datagram of %d bytes", n)
		}
		lines += strings.Count(string(buf[:n]), "\n")
	}
}

func TestInfluxModule(t *testing.T) {
	type request struct{ path, auth, body string }
	got := make(chan request, 4)
	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body, _ := io.ReadAll(zr)
		got <- request{r.URL.String(), r.Header.Get("Authorization"), string(body)}
		w.WriteHeader(status)
	}))
	defer srv.Close()

	secret := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &influxModule{}
	if err := m.Init(t.Context(), map[string]any{"url": srv.URL + "/", "org": "ops", "bucket": "fushinban", "token_file": secret, "allow_loopback": true}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if err := m.HandleBroks(t.Context(), perfBrok(t, samplePoints()...)); err != nil {
		t.Fatal(err)
	}
	req := <-got
	if req.path != "/api/v2/write?bucket=fushinban&org=ops&precision=s" || req.auth != "Token s3cret" {
		t.Fatalf("got %+v", req)
	}
	want := `perfdata,host=web.example.com,metric=/\ used,service=Disk\ C:,unit=B value=1500000000,warn=2000000000,max=4000000000 1700000000
perfdata,host=web.example.com,metric=rta,unit=ms value=0.25 1700000000
`
	if req.body != want {
		t.Fatalf("got\n%s\nwant\n%s", req.body, want)
	}

	// Version 1.
	v1 := &influxModule{}
	if err := v1.Init(t.Context(), map[string]any{"url": srv.URL, "database": "fushinban", "username": "u", "password": "p", "measurement": "nagios", "allow_loopback": true}); err != nil {
		t.Fatal(err)
	}
	if err := v1.HandleBroks(t.Context(), perfBrok(t, samplePoints()[1])); err != nil {
		t.Fatal(err)
	}
	if req = <-got; req.path != "/write?db=fushinban&precision=s" || !strings.HasPrefix(req.auth, "Basic ") || !strings.HasPrefix(req.body, "nagios,") {
		t.Fatalf("got %+v", req)
	}

	// Refused lines are not sent again, those that met a failure are.
	status = http.StatusBadRequest
	if err := m.HandleBroks(t.Context(), perfBrok(t, samplePoints()[1])); err == nil || len(m.out.pending) != 0 {
		t.Fatalf("err=%v pending=%d", err, len(m.out.pending))
	}
	status = http.StatusServiceUnavailable
	if err := m.HandleBroks(t.Context(), perfBrok(t, samplePoints()[1])); err == nil || len(m.out.pending) != 1 {
		t.Fatalf("err=%v pending=%d", err, len(m.out.pending))
	}
}

func TestMetricsModulesRefuseBadSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		mod BrokerModule
		cfg map[string]any
	}{
		"graphite without address": {&graphiteModule{}, nil},
		"graphite over sctp":       {&graphiteModule{}, map[string]any{"addr": "h:1", "network": "sctp"}},
		"influxdb without bucket":  {&influxModule{}, nil},
		"influxdb with both":       {&influxModule{}, map[string]any{"bucket": "b", "database": "d"}},
		"influxdb with a bad url":  {&influxModule{}, map[string]any{"url": "influx:8086", "bucket": "b"}},
	} {
		if err := tc.mod.Init(t.Context(), tc.cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMetricsExporterKeepsWhatDidNotArrive(t *testing.T) {
	now, down := metricsTime, true
	var received []string
	tries := 0
	e := newMetricsExporter("test", func(_ context.Context, lines []byte) error {
		if tries++; down {
			return errors.New("connection refused")
		}
		received = append(received, string(lines))
		return nil
	})
	e.now = func() time.Time { return now }
	e.maxPending = 2*metricsMaxPayload + 10

	chunk := []byte(strings.Repeat("x", metricsMaxPayload-1) + "\n")
	for range 3 {
		e.add(append([]byte(nil), chunk...))
		_ = e.flush(t.Context())
	}
	if tries != 1 || len(e.pending) != 2 || e.lost != metricsMaxPayload {
		t.Fatalf("tries=%d pending=%d lost=%d", tries, len(e.pending), e.lost)
	}
	down, now = false, now.Add(metricsRetryDelay)
	if err := e.flush(t.Context()); err != nil || len(received) != 2 || e.size != 0 || e.lost != 0 {
		t.Fatalf("err=%v received=%d size=%d", err, len(received), e.size)
	}
}

func TestMetricsAndSyslogModulesEnforceNetguardAndSecretCap(t *testing.T) {
	// Default policy blocks loopback and cloud IMDS.
	gm := &graphiteModule{}
	if err := gm.Init(t.Context(), map[string]any{"addr": "127.0.0.1:2003"}); err != nil {
		t.Fatal(err)
	}
	if err := gm.HandleBroks(t.Context(), perfBrok(t, samplePoints()[1])); !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("expected netguard.ErrBlockedAddress for graphite loopback, got %v", err)
	}

	im := &influxModule{}
	if err := im.Init(t.Context(), map[string]any{"url": "http://169.254.169.254:8086", "bucket": "b"}); err != nil {
		t.Fatal(err)
	}
	if err := im.HandleBroks(t.Context(), perfBrok(t, samplePoints()[1])); !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("expected netguard.ErrBlockedAddress for influxdb IMDS, got %v", err)
	}

	sm := &syslogModule{}
	if err := sm.Init(t.Context(), map[string]any{"network": "tcp", "addr": "127.0.0.1:514"}); err != nil {
		t.Fatal(err)
	}
	if err := sm.send(t.Context(), []byte("test\n")); !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("expected netguard.ErrBlockedAddress for syslog loopback, got %v", err)
	}

	// cfgSecret enforces 64 KiB cap.
	bigSecret := filepath.Join(t.TempDir(), "big.secret")
	if err := os.WriteFile(bigSecret, make([]byte, maxModuleSecretBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfgSecret(map[string]any{"token_file": bigSecret}, "token"); err == nil {
		t.Fatal("expected cfgSecret to reject file exceeding 64 KiB")
	}
}
