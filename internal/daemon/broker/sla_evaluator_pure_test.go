// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/sla"
)

func TestSLAEvaluatorPureHelpers(t *testing.T) {
	targets := []sla.ConfiguredTarget{
		{ObjectType: domain.ObjectHost, HostName: "a", Window: "24h"},
		{ObjectType: domain.ObjectHost, HostName: "b", Window: "24h"},
		{ObjectType: domain.ObjectHost, HostName: "c", Window: "invalid-window"},
		{ObjectType: domain.ObjectHost, HostName: "d", Window: "7d"},
	}

	rot := rotateSLATargets(targets, targets[2])
	gotOrder := []string{rot[0].HostName, rot[1].HostName, rot[2].HostName, rot[3].HostName}
	if !slices.Equal(gotOrder, []string{"c", "d", "a", "b"}) {
		t.Fatalf("rotateSLATargets = %v, want [c d a b]", gotOrder)
	}

	chunks := chunkSLATargets(rot, 2)
	if len(chunks) != 2 || len(chunks[0]) != 2 || len(chunks[1]) != 2 {
		t.Fatalf("unexpected chunks: %+v", chunks)
	}

	now := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	valid := filterResolvableSLATargets(targets, now)
	if len(valid) != 3 {
		t.Fatalf("expected 3 resolvable targets, got %d", len(valid))
	}

	seg := sla.Period{From: now.Add(-time.Hour), To: now}
	fSingleHost := buildBrokerSLASegmentHistoryFilter([]sla.Object{{Type: domain.ObjectHost, HostName: "h1"}}, seg)
	if fSingleHost.HostName != "h1" || !fSingleHost.HostsOnly || fSingleHost.ServiceDesc != "" {
		t.Errorf("single host filter mismatch: %+v", fSingleHost)
	}
	fSingleSvc := buildBrokerSLASegmentHistoryFilter([]sla.Object{{Type: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP"}}, seg)
	if fSingleSvc.HostName != "h1" || fSingleSvc.ServiceDesc != "HTTP" || fSingleSvc.HostsOnly {
		t.Errorf("single svc filter mismatch: %+v", fSingleSvc)
	}
	fBatch := buildBrokerSLASegmentHistoryFilter([]sla.Object{
		{Type: domain.ObjectHost, HostName: "h1"},
		{Type: domain.ObjectService, HostName: "h2", ServiceDesc: "PG"},
	}, seg)
	if len(fBatch.AllowedHosts) != 1 || len(fBatch.AllowedServices) != 1 || fBatch.HostsOnly {
		t.Errorf("mixed batch filter mismatch: %+v", fBatch)
	}

	dtFilter := buildBrokerSLADowntimeFilter(sla.ComplianceBatchPlan{
		ServiceKeys: []domain.ServiceKey{{HostName: "h2", Description: "PG"}},
	})
	if dtFilter.AllowedHosts == nil || len(dtFilter.AllowedHosts) != 0 || len(dtFilter.AllowedServices) != 1 {
		t.Errorf("downtime filter must keep non-nil empty AllowedHosts when service-only: %+v", dtFilter)
	}

	// Host-vs-service chunk separation and canonical window grouping.
	mixed := []sla.ConfiguredTarget{
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP", Window: "7d"},
		{ObjectType: domain.ObjectHost, HostName: "h2", Window: "24h"},
		{ObjectType: domain.ObjectHost, HostName: "h1", Window: "1d"},
		{ObjectType: domain.ObjectService, HostName: "h2", ServiceDesc: "SSH", Window: "24h"},
		{ObjectType: domain.ObjectHost, HostName: "h3", Window: "7d"},
	}
	ordered := orderSLATargetsForEval(mixed)
	// Hosts come strictly before services; "1d" and "24h" group contiguously before "7d".
	if ordered[0].ObjectType != domain.ObjectHost || ordered[1].ObjectType != domain.ObjectHost || ordered[2].ObjectType != domain.ObjectHost {
		t.Fatalf("expected all hosts first, got %+v", ordered)
	}
	if ordered[0].HostName != "h1" || ordered[1].HostName != "h2" || ordered[2].HostName != "h3" {
		t.Fatalf("expected h1(1d), h2(24h), h3(7d) order, got %+v", ordered[:3])
	}
	if ordered[3].ObjectType != domain.ObjectService || ordered[4].ObjectType != domain.ObjectService {
		t.Fatalf("expected services after hosts, got %+v", ordered[3:])
	}

	typedChunks := chunkSLATargetsByType(ordered, 4)
	if len(typedChunks) != 2 || len(typedChunks[0]) != 3 || len(typedChunks[1]) != 2 {
		t.Fatalf("expected 2 homogeneous chunks (3 hosts, 2 services), got %+v", typedChunks)
	}
	for ci, ch := range typedChunks {
		wantType := ch[0].ObjectType
		for _, item := range ch {
			if item.ObjectType != wantType {
				t.Fatalf("chunk %d mixed object types: %+v", ci, ch)
			}
		}
	}

	// planRunRollupQuery computes union range once across all windows.
	qHost, qSvc, rFrom, rTo, ok := planRunRollupQuery(ordered, now)
	if !ok || qHost != "" || qSvc != "" || !rTo.Equal(time.Date(2027, 3, 31, 0, 0, 0, 0, time.UTC)) || !rFrom.Equal(time.Date(2027, 3, 26, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("unexpected planRunRollupQuery: host=%q svc=%q from=%v to=%v ok=%v", qHost, qSvc, rFrom, rTo, ok)
	}

	// indexSLARollupsByObject + selectSLARollupsForTargets filters linearly per batch.
	allRollups := []sla.DailyRollup{
		{ObjectType: domain.ObjectHost, HostName: "h1", Day: rTo},
		{ObjectType: domain.ObjectHost, HostName: "h2", Day: rTo},
		{ObjectType: domain.ObjectService, HostName: "h1", ServiceDesc: "HTTP", Day: rTo},
	}
	idx := indexSLARollupsByObject(allRollups)
	sel := selectSLARollupsForTargets(idx, []sla.ConfiguredTarget{{ObjectType: domain.ObjectHost, HostName: "h2"}})
	if len(sel) != 1 || sel[0].HostName != "h2" {
		t.Fatalf("selectSLARollupsForTargets = %+v, want only h2", sel)
	}

	// orderBatchesByChunk preserves chunk appearance order so per-batch resume never livelocks.
	hostChunk := ordered[:3] // h1(1d), h2(24h), h3(7d)
	plan := sla.PlanComplianceBatchesWithOptions(hostChunk, sla.Period{}, false, true, now)
	orderedBatches := orderBatchesByChunk(plan.Batches, hostChunk)
	if len(orderedBatches) != 2 {
		t.Fatalf("expected 2 batches (24h and 7d), got %d", len(orderedBatches))
	}
	if first := firstChunkTargetInBatch(hostChunk, orderedBatches[0]); first.HostName != "h1" {
		t.Fatalf("expected first batch to start at h1, got %+v", first)
	}
	if second := firstChunkTargetInBatch(hostChunk, orderedBatches[1]); second.HostName != "h3" {
		t.Fatalf("expected second batch to start at h3, got %+v", second)
	}
}
