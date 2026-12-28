// SPDX-License-Identifier: AGPL-3.0-or-later

package graph

import (
	"fmt"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func buildScaleGraph(numHosts, svcsPerHost int) (*DependencyGraph, map[string]*domain.HostStatus, map[domain.ServiceKey]*domain.ServiceStatus) {
	hostsCfg := make([]domain.Host, numHosts)
	svcsCfg := make([]domain.Service, 0, numHosts*svcsPerHost)
	hostsSt := make(map[string]*domain.HostStatus, numHosts)
	svcsSt := make(map[domain.ServiceKey]*domain.ServiceStatus, numHosts*svcsPerHost)

	for i := range numHosts {
		name := fmt.Sprintf("host-%05d", i)
		var parents []string
		if i > 0 {
			parents = []string{fmt.Sprintf("host-%05d", (i-1)/4)}
		}
		hostsCfg[i] = domain.Host{
			Name:           name,
			Parents:        parents,
			BusinessImpact: domain.ImpactMedium,
		}
		hostsSt[name] = &domain.HostStatus{
			Name:                    name,
			State:                   domain.HostUp,
			BusinessImpact:          domain.ImpactMedium,
			EffectiveBusinessImpact: domain.ImpactMedium,
		}
		for s := range svcsPerHost {
			desc := fmt.Sprintf("svc-%02d", s)
			svcsCfg = append(svcsCfg, domain.Service{
				HostName:       name,
				Description:    desc,
				BusinessImpact: domain.ImpactHigh,
			})
			key := domain.ServiceKey{HostName: name, Description: desc}
			svcsSt[key] = &domain.ServiceStatus{
				HostName:                name,
				Description:             desc,
				State:                   domain.ServiceOK,
				BusinessImpact:          domain.ImpactHigh,
				EffectiveBusinessImpact: domain.ImpactHigh,
			}
		}
	}

	g := New(hostsCfg, svcsCfg, nil, nil, nil)
	return g, hostsSt, svcsSt
}

func BenchmarkAnalyze_SteadyState_10kObjects(b *testing.B) {
	g, hosts, svcs := buildScaleGraph(1000, 10)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res := Analyze(g, hosts, svcs)
		if len(res.ChangedHosts) != 0 || len(res.ChangedServices) != 0 {
			b.Fatalf("expected 0 changes in steady state")
		}
	}
}

func BenchmarkAnalyze_OutageCascade_10kObjects(b *testing.B) {
	g, hosts, svcs := buildScaleGraph(1000, 10)
	// Simulate root outage on host-00000 cascading to 250 downstream hosts and 2,500 services.
	hosts["host-00000"].State = domain.HostDown
	for i := 1; i < 250; i++ {
		hName := fmt.Sprintf("host-%05d", i)
		hosts[hName].State = domain.HostDown
		for s := range 10 {
			svcs[domain.ServiceKey{HostName: hName, Description: fmt.Sprintf("svc-%02d", s)}].State = domain.ServiceCritical
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		Analyze(g, hosts, svcs)
	}
}
