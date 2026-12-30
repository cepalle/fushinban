// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestPerfdataFileModule_Modes(t *testing.T) {
	dir := t.TempDir()
	ts := time.Unix(1700000123, 0).UTC()
	warn := 80.0
	crit := 95.0
	minV := 0.0
	maxV := 100.0
	brok := mustBrok(t, 1, domain.BrokPerfdata, ts, domain.PerfdataBatchPayload{
		Points: []domain.PerfdataPoint{
			{Time: ts, HostName: "web-1", ServiceDesc: "CPU", Metric: "user", Value: 42.5, UOM: "%", Warn: &warn, Crit: &crit, Min: &minV, Max: &maxV},
			{Time: ts, HostName: "web-1", ServiceDesc: "CPU", Metric: "sys", Value: 3.2, UOM: "%"},
			{Time: ts, HostName: "web-1", Metric: "rta\tbad", Value: 1.5, UOM: "ms"},
		},
	})

	svcPath := filepath.Join(dir, "service-perfdata")
	svcMod := &perfdataFileModule{name: "service-perfdata", mode: "service"}
	if err := svcMod.Init(context.Background(), map[string]any{"path": svcPath}); err != nil {
		t.Fatalf("init service-perfdata: %v", err)
	}
	if err := svcMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("handle service-perfdata: %v", err)
	}
	_ = svcMod.Close()
	svcRaw, err := os.ReadFile(svcPath)
	if err != nil {
		t.Fatalf("read service-perfdata: %v", err)
	}
	wantSvc := "DATATYPE::SERVICEPERFDATA\tTIMET::1700000123\tHOSTNAME::web-1\tSERVICEDESC::CPU\tSERVICEPERFDATA::'user'=42.5%;80;95;0;100 'sys'=3.2%;;;;"
	if !strings.Contains(string(svcRaw), wantSvc) {
		t.Errorf("service-perfdata mismatch:\ngot:  %q\nwant: %q", string(svcRaw), wantSvc)
	}
	if strings.Contains(string(svcRaw), "HOSTPERFDATA") {
		t.Errorf("service-perfdata should not contain host perfdata: %q", string(svcRaw))
	}

	hostPath := filepath.Join(dir, "host-perfdata")
	hostMod := &perfdataFileModule{name: "host-perfdata", mode: "host"}
	if err := hostMod.Init(context.Background(), map[string]any{"path": hostPath}); err != nil {
		t.Fatalf("init host-perfdata: %v", err)
	}
	if err := hostMod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatalf("handle host-perfdata: %v", err)
	}
	_ = hostMod.Close()
	hostRaw, err := os.ReadFile(hostPath)
	if err != nil {
		t.Fatalf("read host-perfdata: %v", err)
	}
	wantHost := "DATATYPE::HOSTPERFDATA\tTIMET::1700000123\tHOSTNAME::web-1\tHOSTPERFDATA::'rta bad'=1.5ms;;;;"
	if !strings.Contains(string(hostRaw), wantHost) {
		t.Errorf("host-perfdata mismatch:\ngot:  %q\nwant: %q", string(hostRaw), wantHost)
	}
	if strings.Contains(string(hostRaw), "SERVICEPERFDATA") {
		t.Errorf("host-perfdata should not contain service perfdata: %q", string(hostRaw))
	}
}
