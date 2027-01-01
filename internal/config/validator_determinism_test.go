// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestValidate_DeterministicParallelOrder(t *testing.T) {
	cfg := &CompiledConfig{
		Realms: map[string]domain.Realm{
			"All": {Name: "All"},
		},
		Commands: map[string]domain.Command{
			"ok_cmd": {Name: "ok_cmd", CommandLine: "builtin://check_dummy 0 OK"},
		},
		TimePeriod: map[string]domain.TimePeriod{
			"24x7": {Name: "24x7"},
		},
		Hosts:    make(map[string]domain.Host, 1200),
		Services: make(map[domain.ServiceKey]domain.Service, 2200),
	}

	// Exceed both parallel thresholds (>1024 hosts and >2048 services) and inject
	// both errors and warnings across hosts and services so order drift is exposed.
	for i := range 1200 {
		name := fmt.Sprintf("host-%04d", i)
		h := domain.Host{
			Name:                name,
			Realm:               "All",
			ActiveChecksEnabled: true,
			MaxCheckAttempts:    3,
			CheckInterval:       time.Minute,
			CheckCommand:        "ok_cmd",
		}
		switch i % 100 {
		case 0:
			h.CheckCommand = fmt.Sprintf("missing-cmd-%04d", i)
		case 50:
			h.CheckCommand = ""
		}
		cfg.Hosts[name] = h
	}

	for i := range 2200 {
		hostName := fmt.Sprintf("host-%04d", i%1200)
		desc := fmt.Sprintf("svc-%04d", i)
		k := domain.ServiceKey{HostName: hostName, Description: desc}
		s := domain.Service{
			HostName:            hostName,
			Description:         desc,
			ActiveChecksEnabled: true,
			MaxCheckAttempts:    3,
			CheckInterval:       time.Minute,
			CheckCommand:        "ok_cmd",
		}
		switch i % 200 {
		case 0:
			s.CheckCommand = fmt.Sprintf("missing-svc-cmd-%04d", i)
		case 100:
			s.CheckCommand = ""
		}
		cfg.Services[k] = s
	}

	refErrs, refWarns := Validate(cfg)
	if len(refErrs) == 0 || len(refWarns) == 0 {
		t.Fatalf("expected non-empty errors and warnings, got errs=%d warns=%d", len(refErrs), len(refWarns))
	}

	for run := range 8 {
		errs, warns := Validate(cfg)
		if !slices.Equal(errs, refErrs) {
			t.Fatalf("run %d: non-deterministic Validate errors order:\n got[0..3]=%+v\nwant[0..3]=%+v", run, errs[:min(4, len(errs))], refErrs[:min(4, len(refErrs))])
		}
		if !slices.Equal(warns, refWarns) {
			t.Fatalf("run %d: non-deterministic Validate warnings order:\n got[0..3]=%+v\nwant[0..3]=%+v", run, warns[:min(4, len(warns))], refWarns[:min(4, len(refWarns))])
		}
	}
}
