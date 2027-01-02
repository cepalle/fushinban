// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/sla"
)

func TestBuildSLAComplianceCacheKeys(t *testing.T) {
	t0 := time.Date(2027, 4, 10, 12, 0, 1, 0, time.UTC)
	t2 := time.Date(2027, 4, 10, 12, 0, 3, 0, time.UTC)   // 2s later, same 15s bucket
	t16 := time.Date(2027, 4, 10, 12, 0, 16, 0, time.UTC) // next 15s bucket

	base := slaComplianceCacheKeyInput{
		cfgHash:       "cfg-v1",
		unrestricted:  true,
		windowParam:   "30d",
		period:        sla.Period{From: t0.Add(-30 * 24 * time.Hour), To: t0},
		explicitRange: true,
		warningMargin: 0.5,
		now:           t0,
	}
	memo0, sf0 := buildSLAComplianceCacheKeys(base)

	// 2 seconds later (relative ?window=30d): identical memoKey AND identical 15s-bucketed sfKey!
	in2 := base
	in2.now = t2
	in2.period = sla.Period{From: t2.Add(-30 * 24 * time.Hour), To: t2}
	memo2, sf2 := buildSLAComplianceCacheKeys(in2)
	if memo0 != memo2 {
		t.Errorf("memoKey drifted across 2s relative refresh: %q vs %q", memo0, memo2)
	}
	if sf0 != sf2 {
		t.Errorf("sfKey drifted within 15s bucket: %q vs %q", sf0, sf2)
	}

	// Next 15s bucket: sfKey advances while memoKey stays stable for TTL lookup.
	in16 := base
	in16.now = t16
	memo16, sf16 := buildSLAComplianceCacheKeys(in16)
	if memo0 != memo16 {
		t.Errorf("memoKey changed across bucket boundary: %q vs %q", memo0, memo16)
	}
	if sf0 == sf16 {
		t.Errorf("sfKey did not advance on new 15s bucket: %q", sf16)
	}

	// Config hash change produces distinct keys.
	inCfg := base
	inCfg.cfgHash = "cfg-v2"
	memoCfg, sfCfg := buildSLAComplianceCacheKeys(inCfg)
	if memoCfg == memo0 || sfCfg == sf0 {
		t.Errorf("config hash change must invalidate cache keys")
	}

	// Contact-scoped viewer produces distinct keys from unrestricted admin.
	inScoped := base
	inScoped.unrestricted = false
	inScoped.contact = "alice"
	memoScoped, _ := buildSLAComplianceCacheKeys(inScoped)
	if memoScoped == memo0 {
		t.Errorf("scoped viewer must not share memoKey with unrestricted admin")
	}

	// Explicit from/to ranges include exact timestamps in memoKey.
	inExplicitA := base
	inExplicitA.hasExplicitFromTo = true
	inExplicitA.windowParam = ""
	memoA, _ := buildSLAComplianceCacheKeys(inExplicitA)
	inExplicitB := inExplicitA
	inExplicitB.period = sla.Period{From: t0.Add(-7 * 24 * time.Hour), To: t0}
	memoB, _ := buildSLAComplianceCacheKeys(inExplicitB)
	if memoA == memoB {
		t.Errorf("distinct explicit from/to ranges must not collide")
	}
}

func TestSLAComplianceMemoCore_TTLEvictionAndConfigInvalidation(t *testing.T) {
	var c slaComplianceMemoCore
	t0 := time.Date(2027, 4, 10, 12, 0, 0, 0, time.UTC)

	res1 := sla.ComplianceResult{Summary: sla.ComplianceSummary{Total: 3, Met: 3}}
	c.put("k1", "h1", res1, t0)

	// Hit 2 seconds later and 14 seconds later.
	if got, ok := c.get("k1", "h1", t0.Add(2*time.Second)); !ok || got.Summary.Total != 3 {
		t.Fatalf("expected hit at +2s, got ok=%v res=%+v", ok, got)
	}
	if got, ok := c.get("k1", "h1", t0.Add(14*time.Second)); !ok || got.Summary.Total != 3 {
		t.Fatalf("expected hit at +14s, got ok=%v res=%+v", ok, got)
	}

	// Expired at exact 15s boundary.
	if _, ok := c.get("k1", "h1", t0.Add(slaComplianceCacheTTL)); ok {
		t.Fatal("expected miss at 15s TTL expiry")
	}

	// Config hash mismatch misses immediately and clears stale entries on put.
	if _, ok := c.get("k1", "h2", t0.Add(2*time.Second)); ok {
		t.Fatal("expected miss when config hash rotates to h2")
	}
	res2 := sla.ComplianceResult{Summary: sla.ComplianceSummary{Total: 5, Met: 5}}
	c.put("k2", "h2", res2, t0.Add(2*time.Second))
	if len(c.entries) != 1 {
		t.Fatalf("expected stale h1 entries cleared on h2 put, got len=%d", len(c.entries))
	}

	// Bounded at slaComplianceCacheMaxEntries (64): inserting 80 entries keeps <= 64 and evicts oldest first.
	for i := range slaComplianceCacheMaxEntries + 16 {
		key := fmt.Sprintf("entry-%03d", i)
		ts := t0.Add(time.Duration(i) * 100 * time.Millisecond)
		c.put(key, "h3", sla.ComplianceResult{Summary: sla.ComplianceSummary{Total: i}}, ts)
	}
	if len(c.entries) != slaComplianceCacheMaxEntries {
		t.Fatalf("cache size = %d, want bounded %d", len(c.entries), slaComplianceCacheMaxEntries)
	}
	// Oldest entry-000 should be evicted; newest entry-079 must remain cached.
	checkAt := t0.Add(8 * time.Second)
	if _, ok := c.get("entry-000", "h3", checkAt); ok {
		t.Errorf("expected oldest entry-000 evicted")
	}
	if got, ok := c.get("entry-079", "h3", checkAt); !ok || got.Summary.Total != 79 {
		t.Errorf("expected newest entry-079 retained, got ok=%v res=%+v", ok, got)
	}
}
