// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// FullStore is the complete persistence contract exercised by RunContractSuite.
// All required interfaces are embedded directly in store.Store.
type FullStore interface {
	store.Store
}

// Factory creates an isolated, clean store instance for a subtest and registers any
// cleanup via t.Cleanup.
type Factory func(t *testing.T) FullStore

// RunContractSuite executes the full behavioral parity contract suite against any
// FullStore implementation (memory.Store, postgres.Store, etc.).
func RunContractSuite(t *testing.T, factory Factory) {
	t.Helper()

	t.Run("AuthSecurityAndConflict", func(t *testing.T) {
		testAuthSecurity(t, factory(t))
	})
	t.Run("PaginationSortUnhandledAndLikeEscape", func(t *testing.T) {
		testPaginationSortUnhandledAndLike(t, factory(t))
	})
	t.Run("HistoryOffsetQueryOrderAndLimitClamp", func(t *testing.T) {
		testHistoryParity(t, factory(t))
	})
	t.Run("OperationsOrderingAndAckExpiry", func(t *testing.T) {
		testOperationsParity(t, factory(t))
	})
	t.Run("RootProblemsPage", func(t *testing.T) {
		testRootProblemsPage(t, factory(t))
	})
	t.Run("StatesOnly", func(t *testing.T) {
		testStatesOnly(t, factory(t))
	})
	t.Run("LeasesAndMonotonicEpoch", func(t *testing.T) {
		testLeases(t, factory(t))
	})
	t.Run("CursorsFencingAndIdempotentBatch", func(t *testing.T) {
		testCursorsFencingAndBatch(t, factory(t))
	})
	t.Run("CanonicalConfigOptimisticLocking", func(t *testing.T) {
		testCanonicalConfig(t, factory(t))
	})
	t.Run("NotificationOutbox", func(t *testing.T) {
		testNotificationOutbox(t, factory(t))
	})
	t.Run("AlertOwnership", func(t *testing.T) {
		testAlertOwnership(t, factory(t))
	})
	t.Run("AlertClaimRace", func(t *testing.T) {
		testAlertClaimRace(t, factory(t))
	})
	t.Run("PerfdataDownsamplingCatalogAndRetention", func(t *testing.T) {
		testPerfdataAndRetention(t, factory(t))
	})
	t.Run("KeysetPaginationAndImpactSubgraph", func(t *testing.T) {
		testKeysetAndSubgraph(t, factory(t))
	})
	t.Run("FencedBatchLeaseAndStrictSeq", func(t *testing.T) {
		testFencedBatchLeaseAndStrictSeq(t, factory(t))
	})
	t.Run("SSETicketsCanonicalFencedSeedAndOutboxForHosts", func(t *testing.T) {
		testTicketsCanonicalSeedAndOutboxHosts(t, factory(t))
	})
	t.Run("LiteralBackslashU0000AndUnsanitizedFilters", func(t *testing.T) {
		testJSONNullAndUnsanitizedFilters(t, factory(t))
	})
	t.Run("BatchedSubgraphFetch", func(t *testing.T) {
		testBatchedSubgraphFetch(t, factory(t))
	})
	t.Run("KeysetSkipCountAndMixedDirectionTies", func(t *testing.T) {
		testKeysetSkipCountAndTies(t, factory(t))
	})
	t.Run("CommentsRetentionAndPolicyDefaults", func(t *testing.T) {
		testCommentsRetentionAndDefaults(t, factory(t))
	})
	t.Run("LastAdminGuardAndConcurrency", func(t *testing.T) {
		testLastAdminGuardAndConcurrency(t, factory(t))
	})
	t.Run("PerfdataValidationHistoricalAndNoLive", func(t *testing.T) {
		testPerfdataHistoricalAndNoLive(t, factory(t))
	})
	t.Run("ParitySearchValidationHotTicksAndConcurrentRetention", func(t *testing.T) {
		testParityValidationAndConcurrentRetention(t, factory(t))
	})
	t.Run("StatusRoundTrip", func(t *testing.T) {
		testStatusRoundTrip(t, factory(t))
	})
	t.Run("FlexibleDowntimes", func(t *testing.T) {
		testFlexibleDowntimes(t, factory(t))
	})
	t.Run("RuntimeOverrides", func(t *testing.T) {
		testRuntimeOverrides(t, factory(t))
	})
	t.Run("RuntimeOverridePruning", func(t *testing.T) {
		testRuntimeOverridePruning(t, factory(t))
	})
	t.Run("VisibilityFilters", func(t *testing.T) {
		testVisibilityFilters(t, factory(t))
	})
	t.Run("InventoryFacets", func(t *testing.T) {
		testInventoryFacets(t, factory(t))
	})
	t.Run("SavedViewsAndDelegation", func(t *testing.T) {
		testSavedViewsAndDelegation(t, factory(t))
	})
	t.Run("HistoryFilters", func(t *testing.T) {
		testHistoryFilters(t, factory(t))
	})
	t.Run("CanonicalConfigBatchFenced", func(t *testing.T) {
		testCanonicalConfigBatchFenced(t, factory(t))
	})
	t.Run("ConcurrentLeaseTakeoverVsFencedBatch", func(t *testing.T) {
		testConcurrentLeaseTakeoverVsFencedBatch(t, factory(t))
	})
	t.Run("EventBusPublishSubscribeParity", func(t *testing.T) {
		testEventBusPublishSubscribeParity(t, factory(t))
	})
}

func testAuthSecurity(t *testing.T, st FullStore) {
	ctx := context.Background()

	u, err := st.CreateUser(ctx, store.User{
		Username:     "contract-alice",
		PasswordHash: "hash-1",
		Role:         "viewer",
		DisplayName:  "Alice",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.AuthSource != "local" || u.TokenVersion != 1 {
		t.Fatalf("expected auth_source=local token_version=1, got %+v", u)
	}

	// Duplicate username -> store.ErrConflict.
	if _, err := st.CreateUser(ctx, store.User{
		Username:     "contract-alice",
		PasswordHash: "hash-dup",
		Role:         "viewer",
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate CreateUser expected ErrConflict, got %v", err)
	}

	ver, err := st.GetUserTokenVersion(ctx, u.ID)
	if err != nil || ver != 1 {
		t.Fatalf("GetUserTokenVersion initial: ver=%d err=%v", ver, err)
	}

	// Display-name-only update (same role, empty password) keeps token_version unchanged.
	u, err = st.UpdateUser(ctx, u.ID, "viewer", "Alice Renamed", "")
	if err != nil {
		t.Fatalf("UpdateUser display only: %v", err)
	}
	if u.TokenVersion != 1 {
		t.Fatalf("expected token_version=1 after display_name-only update, got %d", u.TokenVersion)
	}

	// Role change bumps token_version.
	u, err = st.UpdateUser(ctx, u.ID, "operator", "Alice Op", "")
	if err != nil {
		t.Fatalf("UpdateUser role change: %v", err)
	}
	if u.TokenVersion != 2 {
		t.Fatalf("expected token_version=2 after role change, got %d", u.TokenVersion)
	}

	// Password change bumps token_version.
	u, err = st.UpdateUser(ctx, u.ID, "operator", "Alice Op", "hash-2")
	if err != nil {
		t.Fatalf("UpdateUser password change: %v", err)
	}
	if u.TokenVersion != 3 {
		t.Fatalf("expected token_version=3 after password change, got %d", u.TokenVersion)
	}

	// Explicit BumpUserTokenVersion.
	if err := st.BumpUserTokenVersion(ctx, u.ID); err != nil {
		t.Fatalf("BumpUserTokenVersion: %v", err)
	}
	if ver, err := st.GetUserTokenVersion(ctx, u.ID); err != nil || ver != 4 {
		t.Fatalf("expected token_version=4 after bump, got %d err=%v", ver, err)
	}
	if err := st.BumpUserTokenVersion(ctx, 99999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("BumpUserTokenVersion missing expected ErrNotFound, got %v", err)
	}

	// DeleteUser revokes token immediately (GetUserTokenVersion -> ErrNotFound).
	if err := st.DeleteUser(ctx, u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if _, err := st.GetUserTokenVersion(ctx, u.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetUserTokenVersion after DeleteUser expected ErrNotFound, got %v", err)
	}

	// OIDC user creation and lookup by immutable (issuer, subject).
	oidcUser, err := st.CreateOIDCUser(ctx, store.User{
		Username:     "oidc-bob",
		PasswordHash: "!oidc-disabled!",
		Role:         "operator",
		DisplayName:  "Bob SSO",
	}, "https://idp.example.com", "sub-12345")
	if err != nil {
		t.Fatalf("CreateOIDCUser: %v", err)
	}
	if oidcUser.AuthSource != "oidc" || oidcUser.OIDCIssuer != "https://idp.example.com" || oidcUser.OIDCSubject != "sub-12345" || oidcUser.TokenVersion != 1 {
		t.Fatalf("CreateOIDCUser fields mismatch: %+v", oidcUser)
	}
	gotOIDC, err := st.GetUserByOIDC(ctx, "https://idp.example.com", "sub-12345")
	if err != nil || gotOIDC.ID != oidcUser.ID {
		t.Fatalf("GetUserByOIDC mismatch: %+v err=%v", gotOIDC, err)
	}
	if _, err := st.CreateOIDCUser(ctx, store.User{
		Username:     "oidc-bob-2",
		PasswordHash: "!oidc-disabled!",
		Role:         "viewer",
	}, "https://idp.example.com", "sub-12345"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate OIDC (issuer, subject) expected ErrConflict, got %v", err)
	}
	if _, err := st.GetUserByOIDC(ctx, "https://idp.example.com", "unknown-sub"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetUserByOIDC missing expected ErrNotFound, got %v", err)
	}

	// OIDC state single-use consume & expiry.
	now := time.Now().UTC()
	if err := st.SaveOIDCState(ctx, "st-valid", store.OIDCState{
		CodeVerifier:  "ver-1",
		Nonce:         "nonce-1",
		CookieBinding: "bind-1",
		ExpiresAt:     now.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("SaveOIDCState valid: %v", err)
	}
	gotState, ok, err := st.ConsumeOIDCState(ctx, "st-valid")
	if err != nil || !ok || gotState.CodeVerifier != "ver-1" || gotState.Nonce != "nonce-1" || gotState.CookieBinding != "bind-1" {
		t.Fatalf("ConsumeOIDCState first call mismatch: %+v ok=%v err=%v", gotState, ok, err)
	}
	if _, ok2, err := st.ConsumeOIDCState(ctx, "st-valid"); err != nil || ok2 {
		t.Fatalf("ConsumeOIDCState second call must return ok=false, got ok=%v err=%v", ok2, err)
	}

	if err := st.SaveOIDCState(ctx, "st-expired", store.OIDCState{
		CodeVerifier:  "ver-exp",
		Nonce:         "nonce-exp",
		CookieBinding: "bind-exp",
		ExpiresAt:     now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("SaveOIDCState expired: %v", err)
	}
	if _, okExp, err := st.ConsumeOIDCState(ctx, "st-expired"); err != nil || okExp {
		t.Fatalf("ConsumeOIDCState expired expected ok=false, got ok=%v err=%v", okExp, err)
	}
}

func testPaginationSortUnhandledAndLike(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC()

	hosts := []domain.HostStatus{
		{Name: "h-root-unhandled", Alias: "100% load", Address: "10.0.0.1", Realm: "All", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, BusinessImpact: domain.ImpactCritical, EffectiveBusinessImpact: domain.ImpactCritical, Output: `disk C:\full 100%`, UpdatedAt: now},
		{Name: "h-root-ack", Alias: "1000 ops", Address: "10.0.0.2", Realm: "All", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, Acknowledged: true, BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh, Output: "acked", UpdatedAt: now},
		{Name: "h-root-dt", Alias: "web_01", Address: "10.0.0.3", Realm: "All", State: domain.HostUnreachable, StateType: domain.StateHard, IsProblem: true, InDowntime: true, BusinessImpact: domain.ImpactCritical, EffectiveBusinessImpact: domain.ImpactCritical, Output: "downtime", UpdatedAt: now},
		{Name: "h-impacted", Alias: "webX01", Address: "10.0.0.4", Realm: "All", State: domain.HostUnreachable, StateType: domain.StateHard, IsProblem: false, IsImpact: true, BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactCritical, Output: "impacted child", UpdatedAt: now},
		{Name: "h-up", Alias: "healthy", Address: "10.0.0.5", Realm: "All", State: domain.HostUp, StateType: domain.StateHard, BusinessImpact: domain.ImpactMedium, EffectiveBusinessImpact: domain.ImpactMedium, Output: "OK", UpdatedAt: now},
	}
	for _, h := range hosts {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatalf("UpsertHostStatus %s: %v", h.Name, err)
		}
	}

	svcs := []domain.ServiceStatus{
		{HostName: "h-up", Description: "SVC_CRIT_UNHANDLED", Realm: "All", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true, BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh, Output: "crit 100%", UpdatedAt: now},
		{HostName: "h-up", Description: "SVC_WARN_HIGH", Realm: "All", State: domain.ServiceWarning, StateType: domain.StateHard, IsProblem: true, BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh, Output: "warn", UpdatedAt: now},
		{HostName: "h-up", Description: "SVC_IMPACTED", Realm: "All", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: false, IsImpact: true, BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh, Output: "impacted", UpdatedAt: now},
		{HostName: "h-up", Description: "SVC_OK", Realm: "All", State: domain.ServiceOK, StateType: domain.StateHard, BusinessImpact: domain.ImpactLow, EffectiveBusinessImpact: domain.ImpactLow, Output: "ok", UpdatedAt: now},
	}
	for _, svc := range svcs {
		if err := st.UpsertServiceStatus(ctx, svc); err != nil {
			t.Fatalf("UpsertServiceStatus %s: %v", svc.Description, err)
		}
	}

	// OverviewStats.StorageBackend + UnhandledProblems exact alignment!
	ov, err := st.GetOverview(ctx)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.StorageBackend == "" {
		t.Fatal("expected OverviewStats.StorageBackend to be populated")
	}
	unhandledHosts, err := st.ListHosts(ctx, store.HostFilter{Unhandled: true})
	if err != nil {
		t.Fatalf("ListHosts unhandled: %v", err)
	}
	unhandledSvcs, err := st.ListServices(ctx, store.ServiceFilter{Unhandled: true})
	if err != nil {
		t.Fatalf("ListServices unhandled: %v", err)
	}
	if len(unhandledHosts) != 1 || unhandledHosts[0].Name != "h-root-unhandled" {
		t.Fatalf("ListHosts(Unhandled:true) mismatch: %+v", unhandledHosts)
	}
	if len(unhandledSvcs) != 2 {
		t.Fatalf("ListServices(Unhandled:true) expected 2 (excluding impacted), got %d", len(unhandledSvcs))
	}
	if ov.UnhandledProblems != len(unhandledHosts)+len(unhandledSvcs) {
		t.Fatalf("OverviewStats.UnhandledProblems=%d != ListHosts+ListServices unhandled=%d",
			ov.UnhandledProblems, len(unhandledHosts)+len(unhandledSvcs))
	}

	// Pagination exact totals and slices.
	p1, totalH, err := st.ListHostsPage(ctx, store.HostFilter{Limit: 2, Offset: 0})
	if err != nil || totalH != 5 || len(p1) != 2 {
		t.Fatalf("ListHostsPage p1 mismatch: len=%d total=%d err=%v", len(p1), totalH, err)
	}
	p2, totalH2, err := st.ListHostsPage(ctx, store.HostFilter{Limit: 2, Offset: 2})
	if err != nil || totalH2 != 5 || len(p2) != 2 || p1[0].Name == p2[0].Name {
		t.Fatalf("ListHostsPage p2 mismatch: p2=%+v total=%d err=%v", p2, totalH2, err)
	}
	pOut, totalOut, err := st.ListHostsPage(ctx, store.HostFilter{Limit: 2, Offset: 99})
	if err != nil || totalOut != 5 || len(pOut) != 0 {
		t.Fatalf("ListHostsPage out-of-range offset mismatch: len=%d total=%d err=%v", len(pOut), totalOut, err)
	}

	// Service sort parity: Sort=="impact" breaks ties by state DESC; Sort=="state" sorts by state DESC.
	byImpact, totalS, err := st.ListServicesPage(ctx, store.ServiceFilter{HostName: "h-up", Sort: "impact", Limit: 10})
	if err != nil || totalS != 4 || len(byImpact) != 4 {
		t.Fatalf("ListServicesPage impact mismatch: len=%d total=%d err=%v", len(byImpact), totalS, err)
	}
	// All top 3 have ImpactHigh; CRITICAL (2) must precede WARNING (1).
	if byImpact[0].State != domain.ServiceCritical || byImpact[2].State != domain.ServiceWarning {
		t.Fatalf("ListServices(Sort=impact) secondary state DESC tie-breaker failed: %+v", byImpact)
	}
	byState, err := st.ListServices(ctx, store.ServiceFilter{HostName: "h-up", Sort: "state"})
	if err != nil || len(byState) != 4 || byState[0].State != domain.ServiceCritical || byState[3].State != domain.ServiceOK {
		t.Fatalf("ListServices(Sort=state) failed: %+v err=%v", byState, err)
	}

	// SQL LIKE wildcard escaping: %, _, and \ must match literally.
	pctHosts, err := st.ListHosts(ctx, store.HostFilter{Query: "100%"})
	if err != nil || len(pctHosts) != 1 || pctHosts[0].Name != "h-root-unhandled" {
		t.Fatalf("LIKE escape %% failed: got %+v err=%v", pctHosts, err)
	}
	underHosts, err := st.ListHosts(ctx, store.HostFilter{Query: "web_01"})
	if err != nil || len(underHosts) != 1 || underHosts[0].Name != "h-root-dt" {
		t.Fatalf("LIKE escape _ failed: got %+v err=%v", underHosts, err)
	}
	bsHosts, err := st.ListHosts(ctx, store.HostFilter{Query: `C:\full`})
	if err != nil || len(bsHosts) != 1 || bsHosts[0].Name != "h-root-unhandled" {
		t.Fatalf("LIKE escape \\ failed: got %+v err=%v", bsHosts, err)
	}
}

func testHistoryParity(t *testing.T, st FullStore) {
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)

	// Insert out-of-order timestamps to verify OccurredAt DESC, ID DESC ordering.
	entries := []domain.StateHistoryEntry{
		{ObjectType: domain.ObjectHost, HostName: "hist-h1", State: "DOWN", StateType: domain.StateHard, Output: "oldest 100%", OccurredAt: base.Add(-3 * time.Minute)},
		{ObjectType: domain.ObjectHost, HostName: "hist-h1", State: "UP", StateType: domain.StateHard, Output: "newest 1000", OccurredAt: base.Add(-1 * time.Minute)},
		{ObjectType: domain.ObjectHost, HostName: "hist-h1", State: "DOWN", StateType: domain.StateSoft, Output: "middle", OccurredAt: base.Add(-2 * time.Minute)},
	}
	for _, e := range entries {
		if err := st.AppendStateHistory(ctx, e); err != nil {
			t.Fatalf("AppendStateHistory: %v", err)
		}
	}
	histPage, err := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "hist-h1", Limit: 1, Offset: 1})
	if err != nil || len(histPage) != 1 || histPage[0].Output != "middle" {
		t.Fatalf("ListStateHistory order+offset mismatch: %+v err=%v", histPage, err)
	}
	histPct, err := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "hist-h1", Query: "100%"})
	if err != nil || len(histPct) != 1 || histPct[0].Output != "oldest 100%" {
		t.Fatalf("ListStateHistory LIKE escape mismatch: %+v err=%v", histPct, err)
	}

	// The services of a host may change often enough to push its own changes out of a page.
	for i := range 3 {
		e := domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "hist-h1", ServiceDesc: "noisy", State: "CRITICAL",
			StateType: domain.StateHard, Output: "noise", OccurredAt: base.Add(-time.Duration(i+1) * time.Second),
		}
		if err := st.AppendStateHistory(ctx, e); err != nil {
			t.Fatalf("AppendStateHistory(service): %v", err)
		}
	}
	histHost, err := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "hist-h1", HostsOnly: true, Limit: 3})
	if err != nil || len(histHost) != 3 || histHost[0].Output == "noise" || histHost[2].Output != "oldest 100%" {
		t.Fatalf("ListStateHistory HostsOnly mismatch: %+v err=%v", histHost, err)
	}

	// Notifications: ordering, offset, and Query filter.
	notifs := []store.NotificationLogEntry{
		{ObjectType: domain.ObjectHost, HostName: "hist-h1", NotificationType: "PROBLEM", State: "DOWN", ContactName: "alice", Output: "first alert", Success: true, OccurredAt: base.Add(-3 * time.Minute)},
		{ObjectType: domain.ObjectHost, HostName: "hist-h1", NotificationType: "RECOVERY", State: "UP", ContactName: "bob_ops", Output: "third alert", Success: true, OccurredAt: base.Add(-1 * time.Minute)},
		{ObjectType: domain.ObjectHost, HostName: "hist-h1", NotificationType: "PROBLEM", State: "DOWN", ContactName: "carol", Output: "second alert", Success: true, OccurredAt: base.Add(-2 * time.Minute)},
	}
	for _, n := range notifs {
		if err := st.AppendNotification(ctx, n); err != nil {
			t.Fatalf("AppendNotification: %v", err)
		}
	}
	notifPage, err := st.ListNotifications(ctx, store.HistoryFilter{HostName: "hist-h1", Limit: 1, Offset: 1})
	if err != nil || len(notifPage) != 1 || notifPage[0].ContactName != "carol" {
		t.Fatalf("ListNotifications order+offset mismatch: %+v err=%v", notifPage, err)
	}
	notifQuery, err := st.ListNotifications(ctx, store.HistoryFilter{Query: "bob_ops"})
	if err != nil || len(notifQuery) != 1 || notifQuery[0].ContactName != "bob_ops" {
		t.Fatalf("ListNotifications Query filter mismatch: %+v err=%v", notifQuery, err)
	}

	// Audit: offset, query, and limit > 500 clamped to 500 (NOT silently reset to 100!).
	for i := range 105 {
		actor := "ops"
		target := fmt.Sprintf("target-%03d", i)
		if i == 104 {
			actor = "sec_admin"
		}
		if err := st.AppendAudit(ctx, actor, "ACTION", target, json.RawMessage(`{}`)); err != nil {
			t.Fatalf("AppendAudit %d: %v", i, err)
		}
	}
	auditClamped, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 600})
	if err != nil || len(auditClamped) < 105 {
		t.Fatalf("ListAudit Limit=600 should clamp to 500 (not reset to 100), got len=%d err=%v", len(auditClamped), err)
	}
	auditOffset, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 2, Offset: 1})
	if err != nil || len(auditOffset) != 2 || auditOffset[0].Target == auditClamped[0].Target {
		t.Fatalf("ListAudit offset mismatch: %+v err=%v", auditOffset, err)
	}
	auditQ, err := st.ListAudit(ctx, store.HistoryFilter{Query: "sec_admin"})
	if err != nil || len(auditQ) != 1 || auditQ[0].Actor != "sec_admin" {
		t.Fatalf("ListAudit Query mismatch: %+v err=%v", auditQ, err)
	}
}

func testOperationsParity(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	past := now.Add(-5 * time.Minute)
	future := now.Add(time.Hour)

	acks := []domain.Acknowledgement{
		{ID: "ack-1-active", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", Comment: "valid", Active: true, ExpiresAt: &future, CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "ack-2-noexp", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", Comment: "perm", Active: true, ExpiresAt: nil, CreatedAt: now.Add(-1 * time.Minute)},
		{ID: "ack-3-expired", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", Comment: "expired", Active: true, ExpiresAt: &past, CreatedAt: now},
		{ID: "ack-4-inactive", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", Comment: "cleared", Active: false, ExpiresAt: &future, CreatedAt: now},
	}
	for _, a := range acks {
		if err := st.UpsertAcknowledgement(ctx, a); err != nil {
			t.Fatalf("UpsertAcknowledgement %s: %v", a.ID, err)
		}
	}
	activeAcks, err := st.ListAcknowledgements(ctx, "op-h1", "", true)
	if err != nil {
		t.Fatalf("ListAcknowledgements(activeOnly=true): %v", err)
	}
	if len(activeAcks) != 2 || activeAcks[0].ID != "ack-2-noexp" || activeAcks[1].ID != "ack-1-active" {
		t.Fatalf("ListAcknowledgements(activeOnly=true) expired/order mismatch: %+v", activeAcks)
	}

	// Deterministic ordering: active/upcoming downtimes soonest start_time ASC,
	// historical/cancelled downtimes start_time DESC after pending; comments DESC.
	for _, d := range []domain.Downtime{
		{ID: "dt-old", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", StartTime: now.Add(-2 * time.Minute), EndTime: future, Active: true, CreatedAt: now},
		{ID: "dt-new", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", StartTime: now.Add(-1 * time.Minute), EndTime: future, Active: true, CreatedAt: now},
	} {
		if err := st.UpsertDowntime(ctx, d); err != nil {
			t.Fatalf("UpsertDowntime %s: %v", d.ID, err)
		}
	}
	dts, err := st.ListDowntimes(ctx, "op-h1", "", true)
	if err != nil || len(dts) != 2 || dts[0].ID != "dt-old" || dts[1].ID != "dt-new" {
		t.Fatalf("ListDowntimes soonest-first order mismatch: %+v err=%v", dts, err)
	}

	// Verify pending-first (soonest start_time ASC) before historical/cancelled (start_time DESC),
	// plus targeted GetDowntimesByIDs and ListDowntimesByIDPrefix without row caps.
	for _, d := range []domain.Downtime{
		{ID: "rec:s1:100", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", StartTime: now.Add(30 * time.Minute), EndTime: now.Add(2 * time.Hour), Fixed: true, CreatedAt: now},
		{ID: "rec:s1:200", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", StartTime: now.Add(48 * time.Hour), EndTime: now.Add(50 * time.Hour), Fixed: true, Cancelled: true, CreatedAt: now},
		{ID: "rec:s1_other:300", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", StartTime: now.Add(-4 * time.Hour), EndTime: now.Add(-2 * time.Hour), Fixed: true, CreatedAt: now},
		{ID: "rec:s10:400", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", StartTime: now.Add(72 * time.Hour), EndTime: now.Add(74 * time.Hour), Fixed: true, CreatedAt: now},
	} {
		if err := st.UpsertDowntime(ctx, d); err != nil {
			t.Fatalf("UpsertDowntime %s: %v", d.ID, err)
		}
	}
	allDts, err := st.ListDowntimesFiltered(ctx, store.DowntimeFilter{HostName: "op-h1", ActiveOnly: false, Limit: 10})
	if err != nil {
		t.Fatalf("ListDowntimesFiltered(all): %v", err)
	}
	wantAllOrder := []string{"dt-old", "dt-new", "rec:s1:100", "rec:s10:400", "rec:s1:200", "rec:s1_other:300"}
	gotAllOrder := make([]string, len(allDts))
	for i := range allDts {
		gotAllOrder[i] = allDts[i].ID
	}
	if !reflect.DeepEqual(gotAllOrder, wantAllOrder) {
		t.Fatalf("ListDowntimesFiltered(all) order = %v, want %v", gotAllOrder, wantAllOrder)
	}
	// Under tight Limit=3, today's nearest windows MUST appear ahead of far-future (+72h) and cancelled/ended rows!
	top3, err := st.ListDowntimesFiltered(ctx, store.DowntimeFilter{HostName: "op-h1", ActiveOnly: false, Limit: 3})
	if err != nil || len(top3) != 3 || top3[0].ID != "dt-old" || top3[1].ID != "dt-new" || top3[2].ID != "rec:s1:100" {
		t.Fatalf("ListDowntimesFiltered(limit=3) nearest windows dropped: %+v err=%v", top3, err)
	}

	byIDs, err := st.GetDowntimesByIDs(ctx, []string{"rec:s1:200", "rec:s1:100", "nonexistent"})
	if err != nil {
		t.Fatalf("GetDowntimesByIDs: %v", err)
	}
	if len(byIDs) != 2 || !byIDs["rec:s1:200"].Cancelled || byIDs["rec:s1:100"].Cancelled {
		t.Fatalf("GetDowntimesByIDs mismatch: %+v", byIDs)
	}

	// Prefix lookup must escape LIKE wildcards ('_', '%', '\') and exclude rec:s10:* / rec:s1_other:*.
	byPref, err := st.ListDowntimesByIDPrefix(ctx, "rec:s1:")
	if err != nil {
		t.Fatalf("ListDowntimesByIDPrefix(rec:s1:): %v", err)
	}
	if len(byPref) != 2 || byPref[0].ID != "rec:s1:100" || byPref[1].ID != "rec:s1:200" {
		t.Fatalf("ListDowntimesByIDPrefix(rec:s1:) = %+v, want [rec:s1:100, rec:s1:200]", byPref)
	}
	byUnderscore, err := st.ListDowntimesByIDPrefix(ctx, "rec:s1_other:")
	if err != nil || len(byUnderscore) != 1 || byUnderscore[0].ID != "rec:s1_other:300" {
		t.Fatalf("ListDowntimesByIDPrefix(rec:s1_other:) = %+v err=%v", byUnderscore, err)
	}
	if emptyPref, err := st.ListDowntimesByIDPrefix(ctx, ""); err != nil || len(emptyPref) != 0 {
		t.Fatalf("ListDowntimesByIDPrefix(empty) = %+v err=%v, want empty", emptyPref, err)
	}

	for _, c := range []domain.Comment{
		{ID: "c-old", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", Content: "first", CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "c-new", ObjectType: domain.ObjectHost, HostName: "op-h1", Author: "ops", Content: "second", CreatedAt: now.Add(-1 * time.Minute)},
	} {
		if err := st.UpsertComment(ctx, c); err != nil {
			t.Fatalf("UpsertComment %s: %v", c.ID, err)
		}
	}
	cmts, err := st.ListComments(ctx, "op-h1", "")
	if err != nil || len(cmts) != 2 || cmts[0].ID != "c-new" || cmts[1].ID != "c-old" {
		t.Fatalf("ListComments order mismatch: %+v err=%v", cmts, err)
	}
}

func testLeases(t *testing.T, st FullStore) {
	ctx := context.Background()
	key := "arbiter:leader"

	if _, err := st.GetLease(ctx, key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetLease missing expected ErrNotFound, got %v", err)
	}

	// Acquire -> epoch 1.
	l1, ok, err := st.AcquireOrRenewLease(ctx, key, "arbiter-1", 5*time.Second)
	if err != nil || !ok || l1.Holder != "arbiter-1" || l1.Epoch != 1 {
		t.Fatalf("initial AcquireOrRenewLease mismatch: %+v ok=%v err=%v", l1, ok, err)
	}

	// Renew by same holder -> stays epoch 1.
	lRenew, ok, err := st.AcquireOrRenewLease(ctx, key, "arbiter-1", 5*time.Second)
	if err != nil || !ok || lRenew.Epoch != 1 {
		t.Fatalf("renew AcquireOrRenewLease mismatch: %+v ok=%v err=%v", lRenew, ok, err)
	}

	// Contend by another holder -> rejected, returns current holder & epoch 1.
	lOther, ok, err := st.AcquireOrRenewLease(ctx, key, "arbiter-2", 5*time.Second)
	if err != nil || ok || lOther.Holder != "arbiter-1" || lOther.Epoch != 1 {
		t.Fatalf("contend AcquireOrRenewLease mismatch: %+v ok=%v err=%v", lOther, ok, err)
	}

	// Release by non-holder -> ErrLeaseNotHeld.
	if err := st.ReleaseLease(ctx, key, "arbiter-2"); !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Fatalf("ReleaseLease by non-holder expected ErrLeaseNotHeld, got %v", err)
	}

	// Release by holder -> GetLease returns ErrNotFound, next acquire gets epoch 2!
	if err := st.ReleaseLease(ctx, key, "arbiter-1"); err != nil {
		t.Fatalf("ReleaseLease by holder: %v", err)
	}
	if _, err := st.GetLease(ctx, key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetLease after release expected ErrNotFound, got %v", err)
	}

	// Takeover after release -> strictly monotonic epoch 2, with short TTL for expiry test.
	// Use 400ms (instead of 80ms) so slower CI runners under -race (e.g. Windows SQLite) do
	// not expire the lease between AcquireOrRenewLease and the immediate GetLease assertion.
	l2, ok, err := st.AcquireOrRenewLease(ctx, key, "arbiter-2", 400*time.Millisecond)
	if err != nil || !ok || l2.Holder != "arbiter-2" || l2.Epoch != 2 {
		t.Fatalf("takeover after release mismatch: %+v ok=%v err=%v", l2, ok, err)
	}

	got, err := st.GetLease(ctx, key)
	if err != nil || got.Holder != "arbiter-2" || got.Epoch != 2 {
		t.Fatalf("GetLease active mismatch: %+v err=%v", got, err)
	}

	// Wait for TTL expiry -> arbiter-1 reclaims with strictly monotonic epoch 3.
	time.Sleep(500 * time.Millisecond)
	l3, ok, err := st.AcquireOrRenewLease(ctx, key, "arbiter-1", 5*time.Second)
	if err != nil || !ok || l3.Holder != "arbiter-1" || l3.Epoch != 3 {
		t.Fatalf("takeover after TTL expiry mismatch: %+v ok=%v err=%v", l3, ok, err)
	}
}

func testCursorsFencingAndBatch(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// BrokCursor CRUD & monotonic epoch guard.
	if _, err := st.GetBrokCursor(ctx, "sched-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetBrokCursor missing expected ErrNotFound, got %v", err)
	}
	if err := st.SaveBrokCursor(ctx, store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 2, LastSeq: 50}); err != nil {
		t.Fatalf("SaveBrokCursor e2/s50: %v", err)
	}
	// Lower seq in same epoch must not regress cursor.
	if err := st.SaveBrokCursor(ctx, store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 2, LastSeq: 20}); err != nil {
		t.Fatalf("SaveBrokCursor e2/s20: %v", err)
	}
	cur, err := st.GetBrokCursor(ctx, "sched-1")
	if err != nil || cur.SchedulerEpoch != 2 || cur.LastSeq != 50 {
		t.Fatalf("GetBrokCursor regressed: %+v err=%v", cur, err)
	}
	// Stale epoch must fail with store.ErrStaleEpoch.
	if err := st.SaveBrokCursor(ctx, store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 1, LastSeq: 999}); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("SaveBrokCursor stale epoch expected ErrStaleEpoch, got %v", err)
	}

	// SyncSchedulerStateFenced: epoch 5 writes h1 + h2, stale epoch 4 is rejected without touching h1/h2.
	if err := st.SyncSchedulerStateFenced(ctx, "sched-fenced", 5,
		[]domain.HostStatus{
			{Name: "fh-1", Realm: "All", State: domain.HostUp, Output: "epoch-5", UpdatedAt: now},
			{Name: "fh-2", Realm: "All", State: domain.HostUp, Output: "epoch-5", UpdatedAt: now},
		},
		[]domain.ServiceStatus{
			{HostName: "fh-1", Description: "HTTP", Realm: "All", State: domain.ServiceOK, Output: "epoch-5", UpdatedAt: now},
		},
	); err != nil {
		t.Fatalf("SyncSchedulerStateFenced epoch 5: %v", err)
	}
	if err := st.SyncSchedulerStateFenced(ctx, "sched-fenced", 4,
		[]domain.HostStatus{{Name: "fh-1", Realm: "All", State: domain.HostDown, Output: "stale-epoch-4", UpdatedAt: now}},
		nil,
	); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("stale SyncSchedulerStateFenced expected ErrStaleEpoch, got %v", err)
	}
	h1, err := st.GetHost(ctx, "fh-1")
	if err != nil || h1.Output != "epoch-5" {
		t.Fatalf("stale sync regressed fh-1: %+v err=%v", h1, err)
	}
	if _, err := st.GetHost(ctx, "fh-2"); err != nil {
		t.Fatalf("stale sync deleted fh-2: %v", err)
	}

	// ApplyBroksBatchWithCursor: transactional, causal, idempotent on replay, and seq-fenced!
	hUpRaw, _ := json.Marshal(domain.HostStatus{Name: "bh-1", Realm: "All", State: domain.HostDown, Output: "seq-10", SchedulerName: "sched-b", UpdatedAt: now})
	hSeq12Raw, _ := json.Marshal(domain.HostStatus{Name: "bh-1", Realm: "All", State: domain.HostUp, Output: "seq-12", SchedulerName: "sched-b", UpdatedAt: now})
	histRaw, _ := json.Marshal(domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: "bh-1", State: "UP", StateType: domain.StateHard, Attempt: 1, Output: "recovered", OccurredAt: now})
	notifRaw, _ := json.Marshal(store.NotificationLogEntry{ObjectType: domain.ObjectHost, HostName: "bh-1", NotificationType: "RECOVERY", State: "UP", ContactName: "oncall", Output: "recovered", Success: true, OccurredAt: now})
	perfRaw, _ := json.Marshal(domain.PerfdataBatchPayload{Points: []domain.PerfdataPoint{
		{Time: now, HostName: "bh-1", Metric: "rtt", Value: 4.2, UOM: "ms"},
		{Time: now, HostName: "bh-1", Metric: "loss", Value: 0.0, UOM: "%"},
	}})
	cmtRaw, _ := json.Marshal(domain.Comment{ID: "cmt-causal", ObjectType: domain.ObjectHost, HostName: "bh-1", Author: "ops", Content: "temp", CreatedAt: now})
	cmtDelRaw, _ := json.Marshal(map[string]string{"id": "cmt-causal"})

	batch := []domain.Brok{
		{Seq: 10, Type: domain.BrokHostStatus, Source: "sched-b", Timestamp: now, Payload: hUpRaw},
		{Seq: 11, Type: domain.BrokStateHistory, Source: "sched-b", Timestamp: now, Payload: histRaw},
		{Seq: 12, Type: domain.BrokHostStatus, Source: "sched-b", Timestamp: now, Payload: hSeq12Raw},
		{Seq: 13, Type: domain.BrokNotification, Source: "sched-b", Timestamp: now, Payload: notifRaw},
		{Seq: 14, Type: domain.BrokPerfdata, Source: "sched-b", Timestamp: now, Payload: perfRaw},
		{Seq: 15, Type: domain.BrokComment, Source: "sched-b", Timestamp: now, Payload: cmtRaw},
		{Seq: 16, Type: domain.BrokCommentDelete, Source: "sched-b", Timestamp: now, Payload: cmtDelRaw},
	}

	if err := st.ApplyBroksBatchWithCursor(ctx, "sched-b", 3, batch, 16); err != nil {
		t.Fatalf("ApplyBroksBatchWithCursor first pass: %v", err)
	}
	// Replay EXACT same batch -> must be 100% idempotent with ZERO duplicate rows!
	if err := st.ApplyBroksBatchWithCursor(ctx, "sched-b", 3, batch, 16); err != nil {
		t.Fatalf("ApplyBroksBatchWithCursor replay: %v", err)
	}

	gotBH, err := st.GetHost(ctx, "bh-1")
	if err != nil || gotBH.Output != "seq-12" || gotBH.State != domain.HostUp {
		t.Fatalf("batch host state mismatch: %+v err=%v", gotBH, err)
	}
	histRows, err := st.ListStateHistory(ctx, store.HistoryFilter{HostName: "bh-1"})
	if err != nil || len(histRows) != 1 {
		t.Fatalf("idempotent state_history expected 1 row, got %d err=%v", len(histRows), err)
	}
	notifRows, err := st.ListNotifications(ctx, store.HistoryFilter{HostName: "bh-1"})
	if err != nil || len(notifRows) != 1 {
		t.Fatalf("idempotent notifications expected 1 row, got %d err=%v", len(notifRows), err)
	}
	perfPts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{HostName: "bh-1", Metric: "rtt", From: now.Add(-time.Minute), To: now.Add(time.Minute)})
	if err != nil || len(perfPts) != 1 {
		t.Fatalf("idempotent perfdata expected 1 row, got %d err=%v", len(perfPts), err)
	}
	cmts, err := st.ListComments(ctx, "bh-1", "")
	if err != nil || len(cmts) != 0 {
		t.Fatalf("causal comment+delete expected 0 comments, got %+v err=%v", cmts, err)
	}
	bCur, err := st.GetBrokCursor(ctx, "sched-b")
	if err != nil || bCur.SchedulerEpoch != 3 || bCur.LastSeq != 16 {
		t.Fatalf("cursor mismatch after batch: %+v err=%v", bCur, err)
	}

	// Out-of-order lower brok_seq (seq=10 < 12) in same epoch MUST NOT regress bh-1!
	if err := st.ApplyBroksBatchWithCursor(ctx, "sched-b", 3, []domain.Brok{
		{Seq: 10, Type: domain.BrokHostStatus, Source: "sched-b", Timestamp: now, Payload: hUpRaw},
	}, 16); err != nil {
		t.Fatalf("out-of-order seq batch: %v", err)
	}
	gotBH2, _ := st.GetHost(ctx, "bh-1")
	if gotBH2.Output != "seq-12" {
		t.Fatalf("out-of-order seq regressed bh-1 to %q", gotBH2.Output)
	}

	// Stale epoch batch must fail with ErrStaleEpoch and NOT mutate state.
	hStaleRaw, _ := json.Marshal(domain.HostStatus{Name: "bh-1", Realm: "All", State: domain.HostDown, Output: "stale-e2", SchedulerName: "sched-b", UpdatedAt: now})
	if err := st.ApplyBroksBatchWithCursor(ctx, "sched-b", 2, []domain.Brok{
		{Seq: 99, Type: domain.BrokHostStatus, Source: "sched-b", Timestamp: now, Payload: hStaleRaw},
	}, 99); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("stale epoch batch expected ErrStaleEpoch, got %v", err)
	}
	gotBH3, _ := st.GetHost(ctx, "bh-1")
	if gotBH3.Output != "seq-12" {
		t.Fatalf("stale epoch batch regressed bh-1 to %q", gotBH3.Output)
	}

	// Transaction atomicity: bad JSON in brok #2 must roll back brok #1 and cursor!
	hAtomRaw, _ := json.Marshal(domain.HostStatus{Name: "bh-atomic-rollback", Realm: "All", State: domain.HostUp, Output: "should-rollback", UpdatedAt: now})
	err = st.ApplyBroksBatchWithCursor(ctx, "sched-b", 3, []domain.Brok{
		{Seq: 20, Type: domain.BrokHostStatus, Source: "sched-b", Timestamp: now, Payload: hAtomRaw},
		{Seq: 21, Type: domain.BrokHostStatus, Source: "sched-b", Timestamp: now, Payload: json.RawMessage(`{invalid-json`)},
	}, 21)
	if err == nil {
		t.Fatal("expected error for malformed brok payload in batch")
	}
	if _, err := st.GetHost(ctx, "bh-atomic-rollback"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed batch was NOT rolled back atomically: err=%v", err)
	}
	bCurAfter, _ := st.GetBrokCursor(ctx, "sched-b")
	if bCurAfter.LastSeq != 16 {
		t.Fatalf("failed batch advanced cursor to %d (want 16)", bCurAfter.LastSeq)
	}
}

func testCanonicalConfig(t *testing.T, st FullStore) {
	ctx := context.Background()

	// Creating with non-empty expectedSHA256 when missing -> ErrConflict.
	if _, err := st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path: "hosts/web.cfg", Content: "v1", UpdatedBy: "alice",
	}, "nonexistent-sha"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("PutCanonicalConfigFile with expectedSHA on missing path expected ErrConflict, got %v", err)
	}

	// Unconditional create -> version 1 + computed SHA256.
	v1, err := st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path: "hosts/web.cfg", Content: "define host { host_name web-1 }\n", UpdatedBy: "alice",
	}, "")
	if err != nil {
		t.Fatalf("PutCanonicalConfigFile create: %v", err)
	}
	if v1.Version != 1 || v1.SHA256 == "" {
		t.Fatalf("unexpected v1 metadata: %+v", v1)
	}

	// Optimistic lock mismatch -> ErrConflict.
	if _, err := st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path: "hosts/web.cfg", Content: "define host { host_name web-stale }\n", UpdatedBy: "bob",
	}, "wrong-sha"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("PutCanonicalConfigFile wrong SHA expected ErrConflict, got %v", err)
	}

	// Matching expectedSHA256 -> version 2.
	v2, err := st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path: "hosts/web.cfg", Content: "define host { host_name web-2 }\n", UpdatedBy: "bob",
	}, v1.SHA256)
	if err != nil {
		t.Fatalf("PutCanonicalConfigFile optimistic update: %v", err)
	}
	if v2.Version != 2 || v2.SHA256 == v1.SHA256 || v2.UpdatedBy != "bob" {
		t.Fatalf("unexpected v2 metadata: %+v", v2)
	}

	if _, err := st.PutCanonicalConfigFile(ctx, store.CanonicalConfigFile{
		Path: "commands/base.cfg", Content: "define command {}\n", UpdatedBy: "alice",
	}, ""); err != nil {
		t.Fatalf("PutCanonicalConfigFile commands: %v", err)
	}

	list, err := st.ListCanonicalConfigFiles(ctx)
	if err != nil || len(list) != 2 || list[0].Path != "commands/base.cfg" || list[1].Path != "hosts/web.cfg" {
		t.Fatalf("ListCanonicalConfigFiles mismatch: %+v err=%v", list, err)
	}

	got, err := st.GetCanonicalConfigFile(ctx, "hosts/web.cfg")
	if err != nil || got.Version != 2 || got.Content != v2.Content {
		t.Fatalf("GetCanonicalConfigFile mismatch: %+v err=%v", got, err)
	}

	if err := st.DeleteCanonicalConfigFile(ctx, "hosts/web.cfg"); err != nil {
		t.Fatalf("DeleteCanonicalConfigFile: %v", err)
	}
	if err := st.DeleteCanonicalConfigFile(ctx, "hosts/web.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteCanonicalConfigFile second call expected ErrNotFound, got %v", err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "hosts/web.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetCanonicalConfigFile after delete expected ErrNotFound, got %v", err)
	}
}

func testPerfdataAndRetention(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Metric catalog + 24h raw downsampling (500 points across 24h queried with MaxPoints=50
	//    MUST span the full 24h range including the newest hour, never silently truncating!).
	from := now.Add(-24 * time.Hour)
	pts := make([]domain.PerfdataPoint, 500)
	for i := range pts {
		ts := from.Add(time.Duration(i) * (24 * time.Hour / 500))
		pts[i] = domain.PerfdataPoint{
			Time:        ts,
			HostName:    "perf-ds-host",
			ServiceDesc: "CPU",
			Metric:      "load",
			Value:       float64(i),
			UOM:         "%",
		}
	}
	pts = append(pts, domain.PerfdataPoint{
		Time: now.Add(-time.Minute), HostName: "perf-ds-host", ServiceDesc: "CPU", Metric: "idle", Value: 88.0, UOM: "%",
	})
	if err := st.InsertPerfdata(ctx, pts); err != nil {
		t.Fatalf("InsertPerfdata 501 points: %v", err)
	}
	// Non-finite values in Value/Warn/Crit/Min/Max must all fail with store.ErrValidation.
	for _, badVal := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		v := badVal
		for _, tc := range []struct {
			name string
			pt   domain.PerfdataPoint
		}{
			{"value", domain.PerfdataPoint{Time: now, HostName: "perf-ds-host", ServiceDesc: "CPU", Metric: "bad", Value: badVal, UOM: "%"}},
			{"warn", domain.PerfdataPoint{Time: now, HostName: "perf-ds-host", ServiceDesc: "CPU", Metric: "bad", Value: 1, Warn: &v, UOM: "%"}},
			{"crit", domain.PerfdataPoint{Time: now, HostName: "perf-ds-host", ServiceDesc: "CPU", Metric: "bad", Value: 1, Crit: &v, UOM: "%"}},
			{"min", domain.PerfdataPoint{Time: now, HostName: "perf-ds-host", ServiceDesc: "CPU", Metric: "bad", Value: 1, Min: &v, UOM: "%"}},
			{"max", domain.PerfdataPoint{Time: now, HostName: "perf-ds-host", ServiceDesc: "CPU", Metric: "bad", Value: 1, Max: &v, UOM: "%"}},
		} {
			if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{tc.pt}); !errors.Is(err, store.ErrValidation) {
				t.Fatalf("InsertPerfdata(%s=%v) expected ErrValidation, got %v", tc.name, badVal, err)
			}
		}
	}

	metrics, err := st.ListPerfdataMetrics(ctx, "perf-ds-host", "CPU")
	if err != nil || !reflect.DeepEqual(metrics, []string{"idle", "load"}) {
		t.Fatalf("ListPerfdataMetrics catalog mismatch: %+v err=%v", metrics, err)
	}

	ds, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName:    "perf-ds-host",
		ServiceDesc: "CPU",
		Metric:      "load",
		From:        from,
		To:          now,
		MaxPoints:   50,
	})
	if err != nil {
		t.Fatalf("QueryPerfdata downsampled: %v", err)
	}
	if len(ds) == 0 || len(ds) > 50 {
		t.Fatalf("expected 1..50 downsampled points, got %d", len(ds))
	}
	// Last downsampled point MUST be near `now` (within 1 hour of `now`), proving newest 20h were NOT truncated!
	last := ds[len(ds)-1]
	if now.Sub(last.Time) > time.Hour {
		t.Fatalf("QueryPerfdata truncated newest range! last.Time=%v now=%v", last.Time, now)
	}
	if last.Min == nil || last.Max == nil || *last.Min > last.Value || last.Value > *last.Max {
		t.Fatalf("downsampled point min/avg/max invariant violated: val=%v min=%v max=%v", last.Value, last.Min, last.Max)
	}

	// 2. Closed-hour retention rollup & pruning of expired downtimes/contact_downtimes/acks.
	closedHour := now.Truncate(time.Hour).Add(-48 * time.Hour)
	openHourSample := now.Truncate(time.Hour).Add(time.Second)
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: closedHour.Add(5 * time.Minute), HostName: "ret-host", ServiceDesc: "PING", Metric: "rta", Value: 10, UOM: "ms"},
		{Time: closedHour.Add(25 * time.Minute), HostName: "ret-host", ServiceDesc: "PING", Metric: "rta", Value: 30, UOM: "ms"},
		{Time: openHourSample, HostName: "ret-host", ServiceDesc: "PING", Metric: "rta_open", Value: 99, UOM: "ms"},
	}); err != nil {
		t.Fatalf("InsertPerfdata retention samples: %v", err)
	}

	// Insert expired operational rows older than 30d historyCutoff.
	oldStart := now.Add(-60 * 24 * time.Hour)
	oldEnd := now.Add(-59 * 24 * time.Hour)
	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-prune-old", ObjectType: domain.ObjectHost, HostName: "ret-host", Author: "ops",
		StartTime: oldStart, EndTime: oldEnd, Active: false, Cancelled: false, CreatedAt: oldStart,
	}); err != nil {
		t.Fatalf("UpsertDowntime old: %v", err)
	}
	if err := st.UpsertContactDowntime(ctx, domain.ContactDowntime{
		ID: "cd-prune-old", ContactName: "alice", Author: "ops",
		StartTime: oldStart, EndTime: oldEnd, Active: false, Cancelled: false, CreatedAt: oldStart,
	}); err != nil {
		t.Fatalf("UpsertContactDowntime old: %v", err)
	}
	if err := st.UpsertAcknowledgement(ctx, domain.Acknowledgement{
		ID: "ack-prune-old", ObjectType: domain.ObjectHost, HostName: "ret-host", Author: "ops",
		Active: false, CreatedAt: oldStart,
	}); err != nil {
		t.Fatalf("UpsertAcknowledgement old: %v", err)
	}

	if err := st.SaveDiscoveryRun(ctx, domain.DiscoveryRun{
		ID: "disc-prune-old", Targets: "10.0.0.1", TriggeredBy: "ops",
		StartedAt: oldStart, CompletedAt: oldStart,
	}); err != nil {
		t.Fatalf("SaveDiscoveryRun old: %v", err)
	}
	if err := st.SaveDiscoveryRun(ctx, domain.DiscoveryRun{
		ID: "disc-prune-new", Targets: "10.0.0.2", TriggeredBy: "ops",
		StartedAt: now, CompletedAt: now,
	}); err != nil {
		t.Fatalf("SaveDiscoveryRun new: %v", err)
	}
	if err := st.SaveConfigSnapshot(ctx, domain.ConfigSnapshot{
		Hash: "snap-old-1", Source: "test", LoadedAt: oldStart.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("SaveConfigSnapshot old1: %v", err)
	}
	if err := st.SaveConfigSnapshot(ctx, domain.ConfigSnapshot{
		Hash: "snap-old-latest", Source: "test", LoadedAt: oldStart,
	}); err != nil {
		t.Fatalf("SaveConfigSnapshot old-latest: %v", err)
	}
	for i := range 7 {
		if _, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
			Path: "hosts/rev-prune.cfg", Content: fmt.Sprintf("v%d", i), Author: "ops",
			SHA256: fmt.Sprintf("sha-%d", i), CreatedAt: oldStart.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("SaveConfigRevision %d: %v", i, err)
		}
	}

	stats, err := st.RunRetentionMaintenance(ctx, store.RetentionPolicy{
		PerfdataDays:     1,
		HourlyRollupDays: 30,
		HistoryDays:      30,
		NotificationDays: 30,
		AuditDays:        365,
	})
	if err != nil {
		t.Fatalf("RunRetentionMaintenance: %v", err)
	}
	// Partition drop uses O(1) metadata estimates (which may lag in PG), so assert the exact
	// batch-deleted rows (3 ops + 1 discovery + 1 snapshot + 2 revisions = 7) and verify raw perfdata is gone.
	if stats.LastRunAt == nil || stats.PrunedLastRun < 7 {
		t.Fatalf("expected LastRunAt set and PrunedLastRun >= 7 (3 ops + 1 disc + 1 snap + 2 revs), got %+v", stats)
	}
	rawExpired, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "ret-host", ServiceDesc: "PING", Metric: "rta",
		From: closedHour, To: closedHour.Add(time.Hour),
	})
	if err != nil || len(rawExpired) != 0 {
		t.Fatalf("expected expired raw perfdata pruned, got %+v err=%v", rawExpired, err)
	}
	if runs, err := st.ListDiscoveryRuns(ctx, 10); err != nil || len(runs) != 1 || runs[0].ID != "disc-prune-new" {
		t.Fatalf("expected old discovery run pruned, got %+v err=%v", runs, err)
	}
	if snap, err := st.LatestConfigSnapshot(ctx); err != nil || snap.Hash != "snap-old-latest" {
		t.Fatalf("expected latest config snapshot preserved, got %+v err=%v", snap, err)
	}
	if revs, err := st.ListConfigRevisions(ctx, "hosts/rev-prune.cfg", 20); err != nil || len(revs) != 5 {
		t.Fatalf("expected latest 5 config revisions preserved per path, got len=%d err=%v", len(revs), err)
	}

	// Verify closed hour rolled up to avg=20, min=10, max=30 even after raw rows were pruned!
	hourly, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "ret-host", ServiceDesc: "PING", Metric: "rta",
		From: closedHour.Add(-time.Hour), To: now,
	})
	if err != nil || len(hourly) != 1 || math.Abs(hourly[0].Value-20.0) > 1e-6 {
		t.Fatalf("expected rolled-up closed hour avg=20, got %+v err=%v", hourly, err)
	}

	// Verify expired operational rows were pruned.
	if dts, err := st.ListDowntimes(ctx, "ret-host", "", false); err != nil || len(dts) != 0 {
		t.Fatalf("expected old downtime pruned, got %+v err=%v", dts, err)
	}
	if cds, err := st.ListContactDowntimes(ctx, "alice", false); err != nil || len(cds) != 0 {
		t.Fatalf("expected old contact downtime pruned, got %+v err=%v", cds, err)
	}
	if acks, err := st.ListAcknowledgements(ctx, "ret-host", "", false); err != nil || len(acks) != 0 {
		t.Fatalf("expected old inactive ack pruned, got %+v err=%v", acks, err)
	}

	// Verify >24h QueryPerfdata unions closed hourly rollup with live current open-hour sample.
	liveUnion, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "ret-host", ServiceDesc: "PING", Metric: "rta",
		From: closedHour.Add(-time.Hour), To: now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("QueryPerfdata >24h live union baseline: %v", err)
	}
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: openHourSample.Add(time.Second), HostName: "ret-host", ServiceDesc: "PING", Metric: "rta", Value: 50, UOM: "ms"},
		{Time: openHourSample.Add(2 * time.Second), HostName: "ret-host", ServiceDesc: "PING", Metric: "rta", Value: 70, UOM: "ms"},
	}); err != nil {
		t.Fatalf("InsertPerfdata open-hour rta: %v", err)
	}
	liveUnion2, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "ret-host", ServiceDesc: "PING", Metric: "rta",
		From: closedHour.Add(-time.Hour), To: now.Add(time.Minute),
	})
	if err != nil || len(liveUnion2) != len(liveUnion)+1 || math.Abs(liveUnion2[len(liveUnion2)-1].Value-60.0) > 1e-6 {
		t.Fatalf("expected live open-hour bucket avg=60 appended, before=%d after=%+v err=%v", len(liveUnion), liveUnion2, err)
	}

	// Verify BackfillRollups ignores last_rollup_hour watermark and rolls up older closed hours.
	olderClosedHour := now.Truncate(time.Hour).Add(-72 * time.Hour)
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: olderClosedHour.Add(10 * time.Minute), HostName: "ret-host", ServiceDesc: "PING", Metric: "rta_bf", Value: 15, UOM: "ms"},
		{Time: olderClosedHour.Add(20 * time.Minute), HostName: "ret-host", ServiceDesc: "PING", Metric: "rta_bf", Value: 25, UOM: "ms"},
	}); err != nil {
		t.Fatalf("InsertPerfdata backfill samples: %v", err)
	}
	bfStats, err := st.RunRetentionMaintenance(ctx, store.RetentionPolicy{
		PerfdataDays:     1,
		HourlyRollupDays: 30,
		HistoryDays:      30,
		NotificationDays: 30,
		AuditDays:        365,
		BackfillRollups:  true,
	})
	if err != nil || bfStats.RolledUpLastRun < 1 {
		t.Fatalf("BackfillRollups expected RolledUpLastRun >= 1, got %+v err=%v", bfStats, err)
	}
	bfPts, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "ret-host", ServiceDesc: "PING", Metric: "rta_bf",
		From: olderClosedHour.Add(-time.Hour), To: now,
	})
	if err != nil || len(bfPts) != 1 || math.Abs(bfPts[0].Value-20.0) > 1e-6 {
		t.Fatalf("BackfillRollups hourly point mismatch: %+v err=%v", bfPts, err)
	}
}

func testKeysetAndSubgraph(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// OverviewStats.TopImpacts must be non-nil even on an empty store.
	ovEmpty, err := st.GetOverview(ctx)
	if err != nil || ovEmpty.TopImpacts == nil {
		t.Fatalf("expected non-nil TopImpacts on empty store, got %+v err=%v", ovEmpty, err)
	}

	hosts := []domain.HostStatus{
		{Name: "ks-root", Alias: "core router", Address: "10.1.0.1", Realm: "All", State: domain.HostDown, IsProblem: true, Impacts: []string{"ks-child", "ks-child/HTTP"}, BusinessImpact: domain.ImpactCritical, EffectiveBusinessImpact: domain.ImpactCritical, Output: "down", UpdatedAt: now},
		{Name: "ks-child", Alias: "edge web", Address: "10.1.0.2", Realm: "All", Parents: []string{"ks-root"}, State: domain.HostUnreachable, IsImpact: true, SourceProblems: []string{"ks-root"}, BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactCritical, Output: "unreachable", UpdatedAt: now},
		{Name: "ks-ok-1", Alias: "app 1", Address: "10.1.0.3", Realm: "All", State: domain.HostUp, BusinessImpact: domain.ImpactMedium, EffectiveBusinessImpact: domain.ImpactMedium, Output: "ok", UpdatedAt: now},
		{Name: "ks-ok-2", Alias: "app 2", Address: "10.1.0.4", Realm: "All", State: domain.HostUp, BusinessImpact: domain.ImpactLow, EffectiveBusinessImpact: domain.ImpactLow, Output: "ok", UpdatedAt: now},
	}
	for _, h := range hosts {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatalf("UpsertHostStatus %s: %v", h.Name, err)
		}
	}
	svcs := []domain.ServiceStatus{
		{HostName: "ks-child", Description: "HTTP", Realm: "All", State: domain.ServiceCritical, IsImpact: true, SourceProblems: []string{"ks-root"}, BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{HostName: "ks-ok-1", Description: "BP_APP", Realm: "All", State: domain.ServiceOK, BPRule: "ks-child,HTTP", BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{HostName: "ks-ok-1", Description: "CPU", Realm: "All", State: domain.ServiceWarning, IsProblem: true, BusinessImpact: domain.ImpactMedium, EffectiveBusinessImpact: domain.ImpactMedium, UpdatedAt: now},
	}
	for _, svc := range svcs {
		if err := st.UpsertServiceStatus(ctx, svc); err != nil {
			t.Fatalf("UpsertServiceStatus %s/%s: %v", svc.HostName, svc.Description, err)
		}
	}

	// Host keyset pagination across Sort="impact".
	hp1, hCur1, hTot, err := st.ListHostsKeyset(ctx, store.HostFilter{Sort: "impact", Limit: 2})
	if err != nil || hTot != 4 || len(hp1) != 2 || hCur1 == "" {
		t.Fatalf("ListHostsKeyset p1 mismatch: len=%d total=%d cur=%q err=%v", len(hp1), hTot, hCur1, err)
	}
	if hp1[0].Name != "ks-child" || hp1[1].Name != "ks-root" {
		t.Fatalf("ListHostsKeyset impact order mismatch (state DESC: UNREACHABLE=2 > DOWN=1): %+v", hp1)
	}
	hp2, hCur2, hTot2, err := st.ListHostsKeyset(ctx, store.HostFilter{Sort: "impact", Cursor: hCur1, Limit: 2})
	if err != nil || hTot2 != 4 || len(hp2) != 2 || hCur2 != "" {
		t.Fatalf("ListHostsKeyset p2 mismatch: len=%d total=%d cur=%q err=%v", len(hp2), hTot2, hCur2, err)
	}
	if hp2[0].Name != "ks-ok-1" || hp2[1].Name != "ks-ok-2" {
		t.Fatalf("ListHostsKeyset p2 order mismatch: %+v", hp2)
	}
	if _, _, _, err := st.ListHostsKeyset(ctx, store.HostFilter{Sort: "name", Cursor: hCur1, Limit: 2}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("ListHostsKeyset mismatched sort cursor expected ErrValidation, got %v", err)
	}

	// Service keyset pagination across Sort="state".
	sp1, sCur1, sTot, err := st.ListServicesKeyset(ctx, store.ServiceFilter{Sort: "state", Limit: 2})
	if err != nil || sTot != 3 || len(sp1) != 2 || sCur1 == "" {
		t.Fatalf("ListServicesKeyset p1 mismatch: len=%d total=%d cur=%q err=%v", len(sp1), sTot, sCur1, err)
	}
	sp2, sCur2, _, err := st.ListServicesKeyset(ctx, store.ServiceFilter{Sort: "state", Cursor: sCur1, Limit: 2})
	if err != nil || len(sp2) != 1 || sCur2 != "" {
		t.Fatalf("ListServicesKeyset p2 mismatch: len=%d cur=%q err=%v", len(sp2), sCur2, err)
	}
	if sp1[0].Description != "HTTP" || sp1[1].Description != "CPU" || sp2[0].Description != "BP_APP" {
		t.Fatalf("ListServicesKeyset state order mismatch: p1=%+v p2=%+v", sp1, sp2)
	}

	// History, Notification, Audit keyset pagination with tied timestamps.
	for i := range 3 {
		if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: "ks-root", State: "DOWN", StateType: domain.StateHard, Output: fmt.Sprintf("h-%d", i), OccurredAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendNotification(ctx, store.NotificationLogEntry{ObjectType: domain.ObjectHost, HostName: "ks-root", NotificationType: "PROBLEM", State: "DOWN", ContactName: "ops", Output: fmt.Sprintf("n-%d", i), OccurredAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendAudit(ctx, "ops", "ACT", fmt.Sprintf("a-%d", i), json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	hi1, hiCur, err := st.ListStateHistoryKeyset(ctx, store.HistoryFilter{HostName: "ks-root", Limit: 2})
	if err != nil || len(hi1) != 2 || hiCur == "" {
		t.Fatalf("ListStateHistoryKeyset p1 mismatch: len=%d cur=%q err=%v", len(hi1), hiCur, err)
	}
	hi2, hiCur2, err := st.ListStateHistoryKeyset(ctx, store.HistoryFilter{HostName: "ks-root", Cursor: hiCur, Limit: 2})
	if err != nil || len(hi2) != 1 || hiCur2 != "" || hi2[0].Output != "h-0" {
		t.Fatalf("ListStateHistoryKeyset p2 mismatch: %+v cur=%q err=%v", hi2, hiCur2, err)
	}
	ni1, niCur, err := st.ListNotificationsKeyset(ctx, store.HistoryFilter{HostName: "ks-root", Limit: 2})
	if err != nil || len(ni1) != 2 || niCur == "" {
		t.Fatalf("ListNotificationsKeyset p1 mismatch: len=%d cur=%q err=%v", len(ni1), niCur, err)
	}
	ni2, niCur2, err := st.ListNotificationsKeyset(ctx, store.HistoryFilter{HostName: "ks-root", Cursor: niCur, Limit: 2})
	if err != nil || len(ni2) != 1 || niCur2 != "" || ni2[0].Output != "n-0" {
		t.Fatalf("ListNotificationsKeyset p2 mismatch: %+v cur=%q err=%v", ni2, niCur2, err)
	}
	ai1, aiCur, err := st.ListAuditKeyset(ctx, store.HistoryFilter{Limit: 2})
	if err != nil || len(ai1) != 2 || aiCur == "" {
		t.Fatalf("ListAuditKeyset p1 mismatch: len=%d cur=%q err=%v", len(ai1), aiCur, err)
	}
	ai2, aiCur2, err := st.ListAuditKeyset(ctx, store.HistoryFilter{Cursor: aiCur, Limit: 2})
	if err != nil || len(ai2) != 1 || aiCur2 != "" {
		t.Fatalf("ListAuditKeyset p2 mismatch: %+v cur=%q err=%v", ai2, aiCur2, err)
	}
	if _, _, err := st.ListAuditKeyset(ctx, store.HistoryFilter{Cursor: "not-valid-base64!!!"}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("ListAuditKeyset invalid cursor expected ErrValidation, got %v", err)
	}

	// ListImpactSubgraph rooted & bounded.
	subH, subS, err := st.ListImpactSubgraph(ctx, "host:ks-root", 10)
	if err != nil || len(subH) != 2 || len(subS) != 1 || subS[0].Description != "HTTP" {
		t.Fatalf("ListImpactSubgraph(host:ks-root) mismatch: hosts=%d svcs=%d err=%v", len(subH), len(subS), err)
	}
	capH, capS, err := st.ListImpactSubgraph(ctx, "", 2)
	if err != nil || len(capH)+len(capS) != 2 {
		t.Fatalf("ListImpactSubgraph(maxNodes=2) mismatch: hosts=%d svcs=%d err=%v", len(capH), len(capS), err)
	}

	// Visited-child exclusion: parent lists "vc-a-child" in Impacts and also has static children
	// "vc-a-child" and "vc-z-child". With maxNodes=3, "vc-z-child" must not be displaced by already-visited "vc-a-child".
	for _, h := range []domain.HostStatus{
		{Name: "vc-parent", Realm: "All", State: domain.HostDown, IsProblem: true, Impacts: []string{"vc-a-child"}, UpdatedAt: now},
		{Name: "vc-a-child", Realm: "All", State: domain.HostUnreachable, Parents: []string{"vc-parent"}, UpdatedAt: now},
		{Name: "vc-z-child", Realm: "All", State: domain.HostUnreachable, Parents: []string{"vc-parent"}, UpdatedAt: now},
	} {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatalf("UpsertHostStatus %s: %v", h.Name, err)
		}
	}
	vcH, _, err := st.ListImpactSubgraph(ctx, "host:vc-parent", 3)
	if err != nil {
		t.Fatalf("ListImpactSubgraph visited-child: %v", err)
	}
	seenVC := map[string]bool{}
	for _, h := range vcH {
		seenVC[h.Name] = true
	}
	if !seenVC["vc-parent"] || !seenVC["vc-a-child"] || !seenVC["vc-z-child"] {
		t.Fatalf("ListImpactSubgraph dropped unvisited child: got %+v", seenVC)
	}
}

func testFencedBatchLeaseAndStrictSeq(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	lease, ok, err := st.AcquireOrRenewLease(ctx, "broker:ingest", "b-1", 5*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireOrRenewLease: ok=%v err=%v", ok, err)
	}

	hRaw, _ := json.Marshal(domain.HostStatus{Name: "lf-1", Realm: "All", State: domain.HostUp, Output: "ok", SchedulerName: "sched-lf", UpdatedAt: now})
	// Wrong lease epoch -> ErrLeaseNotHeld.
	if err := st.ApplyBroksBatchFenced(ctx, "sched-lf", 1, "broker:ingest", lease.Epoch+1, []domain.Brok{
		{Seq: 5, Type: domain.BrokHostStatus, Source: "sched-lf", Timestamp: now, Payload: hRaw},
	}, 5); !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Fatalf("wrong lease epoch expected ErrLeaseNotHeld, got %v", err)
	}
	// Valid lease -> succeeds.
	if err := st.ApplyBroksBatchFenced(ctx, "sched-lf", 1, "broker:ingest", lease.Epoch, []domain.Brok{
		{Seq: 10, Type: domain.BrokHostStatus, Source: "sched-lf", Timestamp: now, Payload: hRaw},
	}, 10); err != nil {
		t.Fatalf("valid leased ApplyBroksBatchFenced: %v", err)
	}
	// Empty batch with equal lastSeq=10 -> allowed.
	if err := st.ApplyBroksBatchFenced(ctx, "sched-lf", 1, "broker:ingest", lease.Epoch, nil, 10); err != nil {
		t.Fatalf("equal lastSeq empty batch failed: %v", err)
	}
	// Strictly lower lastSeq=9 at equal epoch=1 -> ErrStaleEpoch!
	if err := st.ApplyBroksBatchFenced(ctx, "sched-lf", 1, "broker:ingest", lease.Epoch, []domain.Brok{
		{Seq: 9, Type: domain.BrokHostStatus, Source: "sched-lf", Timestamp: now, Payload: hRaw},
	}, 9); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("regressed lastSeq expected ErrStaleEpoch, got %v", err)
	}
	// Released/expired lease -> ErrLeaseNotHeld.
	if err := st.ReleaseLease(ctx, "broker:ingest", "b-1"); err != nil {
		t.Fatalf("ReleaseLease: %v", err)
	}
	if err := st.ApplyBroksBatchFenced(ctx, "sched-lf", 1, "broker:ingest", lease.Epoch, nil, 10); !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Fatalf("released lease expected ErrLeaseNotHeld, got %v", err)
	}
}

func testTicketsCanonicalSeedAndOutboxHosts(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC()

	// SSE Tickets single-use, AuthSource/ContactName/SessionExp round-trip & expiry.
	sessExp := now.Truncate(time.Microsecond).Add(2 * time.Hour)
	if err := st.SaveSSETicket(ctx, "hash-valid", store.SSETicket{
		UserID: 7, Username: "alice", Role: "admin", AuthSource: "oidc", ContactName: "alice-contact", TokenVersion: 2,
		ExpiresAt: now.Add(time.Minute), SessionExp: sessExp,
	}); err != nil {
		t.Fatalf("SaveSSETicket: %v", err)
	}
	tk, ok, err := st.ConsumeSSETicket(ctx, "hash-valid")
	if err != nil || !ok || tk.UserID != 7 || tk.Username != "alice" || tk.AuthSource != "oidc" || tk.ContactName != "alice-contact" || tk.TokenVersion != 2 || !tk.SessionExp.Equal(sessExp) {
		t.Fatalf("ConsumeSSETicket mismatch: %+v ok=%v err=%v (want AuthSource=oidc ContactName=alice-contact SessionExp=%v)", tk, ok, err, sessExp)
	}
	if _, ok2, err := st.ConsumeSSETicket(ctx, "hash-valid"); err != nil || ok2 {
		t.Fatalf("ConsumeSSETicket replay expected ok=false, got ok=%v err=%v", ok2, err)
	}
	if err := st.SaveSSETicket(ctx, "hash-exp", store.SSETicket{
		UserID: 8, Username: "bob", Role: "viewer", TokenVersion: 1, ExpiresAt: now.Add(-time.Second),
	}); err != nil {
		t.Fatalf("SaveSSETicket expired: %v", err)
	}
	if _, okExp, err := st.ConsumeSSETicket(ctx, "hash-exp"); err != nil || okExp {
		t.Fatalf("ConsumeSSETicket expired expected ok=false, got ok=%v err=%v", okExp, err)
	}

	// Atomic SeedCanonicalConfigFiles (including duplicate path first-wins) + fenced Put/Delete + TrimSpace parity.
	seeded, err := st.SeedCanonicalConfigFiles(ctx, []store.CanonicalConfigFile{
		{Path: " hosts/a.cfg ", Content: "a-first", UpdatedBy: "arb-1"},
		{Path: "hosts/a.cfg", Content: "a-second", UpdatedBy: "arb-1"},
	})
	if err != nil || !seeded {
		t.Fatalf("first SeedCanonicalConfigFiles expected seeded=true, got %v err=%v", seeded, err)
	}
	seeded2, err := st.SeedCanonicalConfigFiles(ctx, []store.CanonicalConfigFile{
		{Path: "hosts/b.cfg", Content: "b", UpdatedBy: "arb-2"},
	})
	if err != nil || seeded2 {
		t.Fatalf("second SeedCanonicalConfigFiles expected seeded=false, got %v err=%v", seeded2, err)
	}
	existing, err := st.GetCanonicalConfigFile(ctx, " hosts/a.cfg ")
	if err != nil || existing.Content != "a-first" {
		t.Fatalf("GetCanonicalConfigFile hosts/a.cfg mismatch (want first-wins 'a-first'): %+v err=%v", existing, err)
	}

	lease, _, err := st.AcquireOrRenewLease(ctx, "arbiter:leader", "arb-1", 5*time.Second)
	if err != nil {
		t.Fatalf("AcquireOrRenewLease arbiter: %v", err)
	}
	if _, err := st.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
		Path: "hosts/a.cfg", Content: "stale", UpdatedBy: "arb-stale",
	}, existing.SHA256, "arbiter:leader", lease.Epoch+1); !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Fatalf("PutCanonicalConfigFileFenced wrong epoch expected ErrLeaseNotHeld, got %v", err)
	}
	updated, err := st.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
		Path: "hosts/a.cfg", Content: "v2", UpdatedBy: "arb-1",
	}, existing.SHA256, "arbiter:leader", lease.Epoch)
	if err != nil || updated.Version != 2 {
		t.Fatalf("PutCanonicalConfigFileFenced valid mismatch: %+v err=%v", updated, err)
	}
	// Dual stale-SHA + stale-epoch: ErrStaleEpoch must take precedence over ErrConflict.
	if _, err := st.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
		Path: "hosts/a.cfg", Content: "stale-both", UpdatedBy: "arb-stale",
	}, "wrong-stale-sha", "", lease.Epoch-1); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("PutCanonicalConfigFileFenced dual stale-SHA+stale-epoch expected ErrStaleEpoch, got %v", err)
	}
	if err := st.DeleteCanonicalConfigFileFenced(ctx, "hosts/a.cfg", "wrong-stale-sha", "", lease.Epoch-1); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("DeleteCanonicalConfigFileFenced dual stale-SHA+stale-epoch expected ErrStaleEpoch, got %v", err)
	}
	if err := st.DeleteCanonicalConfigFileFenced(ctx, "hosts/a.cfg", "wrong-sha", "arbiter:leader", lease.Epoch); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("DeleteCanonicalConfigFileFenced wrong sha expected ErrConflict, got %v", err)
	}
	if err := st.DeleteCanonicalConfigFileFenced(ctx, " hosts/a.cfg ", updated.SHA256, "arbiter:leader", lease.Epoch); err != nil {
		t.Fatalf("DeleteCanonicalConfigFileFenced valid: %v", err)
	}

	// LoadPendingOutboxForHosts filters strictly by target host_name.
	for _, tc := range []struct {
		id   string
		host string
	}{
		{"obh-1", "alpha"},
		{"obh-2", "beta"},
		{"obh-3", "gamma"},
	} {
		if err := st.EnqueueOutbox(ctx, "", store.OutboxEntry{
			ID: tc.id, IdempotencyKey: "k-" + tc.id, SchedulerName: "dead-sched",
			Request:       domain.NotificationRequest{ID: tc.id, HostName: tc.host, ObjectType: domain.ObjectHost},
			NextAttemptAt: now.Add(-time.Second),
		}); err != nil {
			t.Fatalf("EnqueueOutbox %s: %v", tc.id, err)
		}
	}
	if empty, err := st.LoadPendingOutboxForHosts(ctx, nil, 10); err != nil || len(empty) != 0 {
		t.Fatalf("LoadPendingOutboxForHosts(nil) expected 0, got %+v err=%v", empty, err)
	}
	forHosts, err := st.LoadPendingOutboxForHosts(ctx, []string{"alpha", "gamma"}, 10)
	if err != nil || len(forHosts) != 2 {
		t.Fatalf("LoadPendingOutboxForHosts mismatch: %+v err=%v", forHosts, err)
	}
}

func testJSONNullAndUnsanitizedFilters(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// Literal \u0000 (marshaled as \\u0000), escaped backslash + literal \u0000,
	// and double-backslash + \u0000 must round-trip cleanly through JSONB without corrupting syntax.
	litNull := `prefix \u0000 mid \\u0000 end`
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:       "json-null-host",
		Realm:      "All",
		State:      domain.HostUp,
		Output:     "ok",
		CustomVars: map[string]string{"ESC": litNull},
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("UpsertHostStatus literal \\u0000: %v", err)
	}
	gotH, err := st.GetHost(ctx, "json-null-host")
	if err != nil || gotH.CustomVars["ESC"] != litNull {
		t.Fatalf("HostStatus CustomVars literal \\u0000 round-trip mismatch: got=%q err=%v", gotH.CustomVars["ESC"], err)
	}

	// Audit JSONB with literal \\u0000 (preserved) and raw \u0000 (stripped) and \\\u0000 (stripped to \\).
	rawAudit := json.RawMessage(`{"lit":"\\u0000","raw":"a\u0000b","odd":"x\\\u0000y","even":"z\\\\u0000w"}`)
	if err := st.AppendAudit(ctx, "tester", "JSON_NULL", "json-null-host", rawAudit); err != nil {
		t.Fatalf("AppendAudit literal \\\\u0000: %v", err)
	}
	auditRows, err := st.ListAudit(ctx, store.HistoryFilter{Query: "JSON_NULL", Limit: 5})
	if err != nil || len(auditRows) != 1 {
		t.Fatalf("ListAudit JSON_NULL failed: len=%d err=%v", len(auditRows), err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(auditRows[0].Details, &decoded); err != nil {
		t.Fatalf("unmarshal audit details: %v (raw=%s)", err, string(auditRows[0].Details))
	}
	if decoded["lit"] != `\u0000` || decoded["even"] != `z\\u0000w` {
		t.Fatalf("audit JSON literal \\\\u0000 semantics mismatch: %+v", decoded)
	}
	if decoded["raw"] != "ab" && decoded["raw"] != "a\x00b" {
		t.Fatalf("audit JSON raw \\u0000 mismatch: %q", decoded["raw"])
	}
	if decoded["odd"] != `x\y` && decoded["odd"] != "x\\\x00y" {
		t.Fatalf("audit JSON odd \\\\\\u0000 mismatch: %q", decoded["odd"])
	}

	// Outbox JSONB with literal \u0000 inside CommandArgs/Output.
	if err := st.EnqueueOutbox(ctx, "", store.OutboxEntry{
		ID:             "ob-json-null",
		IdempotencyKey: "k-json-null",
		SchedulerName:  "sched-json",
		Request: domain.NotificationRequest{
			ID:         "req-json-null",
			ObjectType: domain.ObjectHost,
			HostName:   "json-null-host",
			Output:     litNull,
		},
		NextAttemptAt: now.Add(-time.Second),
	}); err != nil {
		t.Fatalf("EnqueueOutbox literal \\u0000: %v", err)
	}
	claimed, err := st.LoadPendingOutboxForHosts(ctx, []string{"json-null-host"}, 10)
	if err != nil || len(claimed) != 1 || claimed[0].Request.Output != litNull {
		t.Fatalf("LoadPendingOutboxForHosts literal \\u0000 mismatch: %+v err=%v", claimed, err)
	}

	// Unsanitized filter parameters containing NUL and invalid UTF-8 must never error (no PG 22021).
	bad := string([]byte{'a', 0x00, 0xff, 'b'})
	if _, err := st.ListHosts(ctx, store.HostFilter{Realm: bad, HostGroup: bad, Query: bad}); err != nil {
		t.Fatalf("ListHosts unsanitized filter error: %v", err)
	}
	if _, err := st.ListServices(ctx, store.ServiceFilter{HostName: bad, Realm: bad, ServiceGroup: bad, Query: bad}); err != nil {
		t.Fatalf("ListServices unsanitized filter error: %v", err)
	}
	if _, err := st.ListStateHistory(ctx, store.HistoryFilter{HostName: bad, ServiceDesc: bad, Query: bad}); err != nil {
		t.Fatalf("ListStateHistory unsanitized filter error: %v", err)
	}
	if _, err := st.ListNotifications(ctx, store.HistoryFilter{HostName: bad, ServiceDesc: bad, Query: bad}); err != nil {
		t.Fatalf("ListNotifications unsanitized filter error: %v", err)
	}
	if _, err := st.ListAudit(ctx, store.HistoryFilter{Query: bad}); err != nil {
		t.Fatalf("ListAudit unsanitized filter error: %v", err)
	}
	if _, err := st.ListDowntimes(ctx, bad, bad, false); err != nil {
		t.Fatalf("ListDowntimes unsanitized filter error: %v", err)
	}
	if _, err := st.ListAcknowledgements(ctx, bad, bad, false); err != nil {
		t.Fatalf("ListAcknowledgements unsanitized filter error: %v", err)
	}
	if _, err := st.ListComments(ctx, bad, bad); err != nil {
		t.Fatalf("ListComments unsanitized filter error: %v", err)
	}
	if _, err := st.ListContactDowntimes(ctx, bad, false); err != nil {
		t.Fatalf("ListContactDowntimes unsanitized filter error: %v", err)
	}
	if _, err := st.ListConfigRevisions(ctx, bad, 10); err != nil {
		t.Fatalf("ListConfigRevisions unsanitized filter error: %v", err)
	}
	if _, _, err := st.ListImpactSubgraph(ctx, bad, 10); err != nil {
		t.Fatalf("ListImpactSubgraph unsanitized root error: %v", err)
	}
}

func testBatchedSubgraphFetch(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	if hs, err := st.GetHostsByNames(ctx, nil, false); err != nil || len(hs) != 0 {
		t.Fatalf("GetHostsByNames(nil) expected empty, got len=%d err=%v", len(hs), err)
	}
	if ss, err := st.GetServicesByKeys(ctx, nil, false); err != nil || len(ss) != 0 {
		t.Fatalf("GetServicesByKeys(nil) expected empty, got len=%d err=%v", len(ss), err)
	}

	for _, name := range []string{"batch-c", "batch-a", "batch-b"} {
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{
			Name: name, Realm: "All", State: domain.HostUp, Output: "out-" + name,
			LongOutput: "long-" + name, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertHostStatus %s: %v", name, err)
		}
	}
	for _, k := range []store.ServiceKey{
		{HostName: "batch-b", Description: "SSH"},
		{HostName: "batch-a", Description: "HTTP"},
		{HostName: "batch-a", Description: "CPU"},
	} {
		if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: k.HostName, Description: k.Description, Realm: "All", State: domain.ServiceOK,
			Output: "out-" + k.Description, LongOutput: "long-" + k.Description, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertServiceStatus %v: %v", k, err)
		}
	}

	gotH, err := st.GetHostsByNames(ctx, []string{"batch-c", "missing", "batch-a", "batch-c"}, false)
	if err != nil || len(gotH) != 2 || gotH[0].Name != "batch-a" || gotH[1].Name != "batch-c" {
		t.Fatalf("GetHostsByNames(omit=false) mismatch: %+v err=%v", gotH, err)
	}
	if gotH[0].LongOutput != "long-batch-a" || gotH[1].LongOutput != "long-batch-c" {
		t.Fatalf("GetHostsByNames(omit=false) missing long_output: %+v", gotH)
	}
	gotHOmit, err := st.GetHostsByNames(ctx, []string{"batch-c", "batch-a"}, true)
	if err != nil || len(gotHOmit) != 2 || gotHOmit[0].LongOutput != "" || gotHOmit[1].LongOutput != "" {
		t.Fatalf("GetHostsByNames(omit=true) expected empty long_output: %+v err=%v", gotHOmit, err)
	}

	gotS, err := st.GetServicesByKeys(ctx, []store.ServiceKey{
		{HostName: "batch-b", Description: "SSH"},
		{HostName: "batch-a", Description: "HTTP"},
		{HostName: "batch-a", Description: "CPU"},
		{HostName: "batch-a", Description: "CPU"},
		{HostName: "missing", Description: "NONE"},
	}, false)
	if err != nil || len(gotS) != 3 {
		t.Fatalf("GetServicesByKeys(omit=false) len=%d err=%v", len(gotS), err)
	}
	wantKeys := []store.ServiceKey{
		{HostName: "batch-a", Description: "CPU"},
		{HostName: "batch-a", Description: "HTTP"},
		{HostName: "batch-b", Description: "SSH"},
	}
	for i, wk := range wantKeys {
		if gotS[i].Key() != wk || gotS[i].LongOutput != "long-"+wk.Description {
			t.Fatalf("GetServicesByKeys[%d] = %v/%q, want %v", i, gotS[i].Key(), gotS[i].LongOutput, wk)
		}
	}
	gotSOmit, err := st.GetServicesByKeys(ctx, wantKeys, true)
	if err != nil || len(gotSOmit) != 3 || gotSOmit[0].LongOutput != "" || gotSOmit[2].LongOutput != "" {
		t.Fatalf("GetServicesByKeys(omit=true) expected empty long_output: %+v err=%v", gotSOmit, err)
	}
}

func testKeysetSkipCountAndTies(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// Build a multi-tie matrix covering every combination of impact & state so all 3 UNION ALL
	// branches (equal leading cols, equal first col / lower second, strictly lower first) trigger.
	hostMatrix := []domain.HostStatus{
		{Name: "t-h01", Realm: "All", State: domain.HostDown, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{Name: "t-h02", Realm: "All", State: domain.HostDown, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{Name: "t-h03", Realm: "All", State: domain.HostUnreachable, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{Name: "t-h04", Realm: "All", State: domain.HostUp, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{Name: "t-h05", Realm: "All", State: domain.HostDown, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{Name: "t-h06", Realm: "All", State: domain.HostUnreachable, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{Name: "t-h07", Realm: "All", State: domain.HostPending, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{Name: "t-h08", Realm: "All", State: domain.HostDown, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
		{Name: "t-h09", Realm: "All", State: domain.HostUp, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
	}
	for _, h := range hostMatrix {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatalf("UpsertHostStatus %s: %v", h.Name, err)
		}
	}

	svcMatrix := []domain.ServiceStatus{
		{HostName: "t-h01", Description: "s01", Realm: "All", State: domain.ServiceCritical, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{HostName: "t-h01", Description: "s02", Realm: "All", State: domain.ServiceCritical, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{HostName: "t-h01", Description: "s03", Realm: "All", State: domain.ServiceWarning, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{HostName: "t-h01", Description: "s04", Realm: "All", State: domain.ServiceUnknown, EffectiveBusinessImpact: domain.ImpactCritical, UpdatedAt: now},
		{HostName: "t-h02", Description: "s01", Realm: "All", State: domain.ServiceCritical, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{HostName: "t-h02", Description: "s02", Realm: "All", State: domain.ServiceOK, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{HostName: "t-h02", Description: "s03", Realm: "All", State: domain.ServicePending, EffectiveBusinessImpact: domain.ImpactHigh, UpdatedAt: now},
		{HostName: "t-h03", Description: "s01", Realm: "All", State: domain.ServiceWarning, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
		{HostName: "t-h03", Description: "s02", Realm: "All", State: domain.ServiceOK, EffectiveBusinessImpact: domain.ImpactLow, UpdatedAt: now},
	}
	for _, svc := range svcMatrix {
		if err := st.UpsertServiceStatus(ctx, svc); err != nil {
			t.Fatalf("UpsertServiceStatus %v: %v", svc.Key(), err)
		}
	}

	for _, sortBy := range []string{"name", "impact", "state"} {
		wantHosts, err := st.ListHosts(ctx, store.HostFilter{Sort: sortBy})
		if err != nil {
			t.Fatalf("ListHosts(%s): %v", sortBy, err)
		}
		var gotNames []string
		cursor := ""
		for page := 0; ; page++ {
			skip := page > 0
			items, nextCur, total, err := st.ListHostsKeyset(ctx, store.HostFilter{
				Sort: sortBy, Limit: 2, Cursor: cursor, SkipCount: skip, OmitLongOutput: true,
			})
			if err != nil {
				t.Fatalf("ListHostsKeyset(%s, page=%d): %v", sortBy, page, err)
			}
			if skip && total != -1 {
				t.Fatalf("ListHostsKeyset(SkipCount=true) expected total=-1, got %d", total)
			}
			if !skip && total != len(wantHosts) {
				t.Fatalf("ListHostsKeyset(SkipCount=false) total=%d, want %d", total, len(wantHosts))
			}
			for _, h := range items {
				gotNames = append(gotNames, h.Name)
			}
			if nextCur == "" {
				break
			}
			cursor = nextCur
			if page > 20 {
				t.Fatalf("ListHostsKeyset(%s) infinite pagination loop", sortBy)
			}
		}
		wantNames := make([]string, len(wantHosts))
		for i, h := range wantHosts {
			wantNames[i] = h.Name
		}
		if !reflect.DeepEqual(gotNames, wantNames) {
			t.Fatalf("ListHostsKeyset(%s) walk = %v, want %v", sortBy, gotNames, wantNames)
		}

		wantSvcs, err := st.ListServices(ctx, store.ServiceFilter{Sort: sortBy})
		if err != nil {
			t.Fatalf("ListServices(%s): %v", sortBy, err)
		}
		var gotKeys []store.ServiceKey
		cursor = ""
		for page := 0; ; page++ {
			skip := page > 0
			items, nextCur, total, err := st.ListServicesKeyset(ctx, store.ServiceFilter{
				Sort: sortBy, Limit: 2, Cursor: cursor, SkipCount: skip, OmitLongOutput: true,
			})
			if err != nil {
				t.Fatalf("ListServicesKeyset(%s, page=%d): %v", sortBy, page, err)
			}
			if skip && total != -1 {
				t.Fatalf("ListServicesKeyset(SkipCount=true) expected total=-1, got %d", total)
			}
			if !skip && total != len(wantSvcs) {
				t.Fatalf("ListServicesKeyset(SkipCount=false) total=%d, want %d", total, len(wantSvcs))
			}
			for _, svc := range items {
				gotKeys = append(gotKeys, svc.Key())
			}
			if nextCur == "" {
				break
			}
			cursor = nextCur
			if page > 20 {
				t.Fatalf("ListServicesKeyset(%s) infinite pagination loop", sortBy)
			}
		}
		wantKeys := make([]store.ServiceKey, len(wantSvcs))
		for i, svc := range wantSvcs {
			wantKeys[i] = svc.Key()
		}
		if !reflect.DeepEqual(gotKeys, wantKeys) {
			t.Fatalf("ListServicesKeyset(%s) walk = %v, want %v", sortBy, gotKeys, wantKeys)
		}
	}
}

func testCommentsRetentionAndDefaults(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// M12d: DefaultRetentionPolicy and NormalizeRetentionPolicy(zero) must match identically.
	def := store.DefaultRetentionPolicy()
	norm := store.NormalizeRetentionPolicy(store.RetentionPolicy{})
	if def != norm || def.CommentsDays != 90 {
		t.Fatalf("DefaultRetentionPolicy=%+v vs NormalizeRetentionPolicy(zero)=%+v (want equal with CommentsDays=90)", def, norm)
	}

	// H13: CommentsDays prunes aged non-persistent comments while preserving persistent & recent ones.
	for _, c := range []domain.Comment{
		{ID: "cmt-old-ephem", ObjectType: domain.ObjectHost, HostName: "cmt-h", Author: "ops", Content: "old ephem", Persistent: false, CreatedAt: now.Add(-40 * 24 * time.Hour)},
		{ID: "cmt-old-persist", ObjectType: domain.ObjectHost, HostName: "cmt-h", Author: "ops", Content: "old persist", Persistent: true, CreatedAt: now.Add(-40 * 24 * time.Hour)},
		{ID: "cmt-new-ephem", ObjectType: domain.ObjectHost, HostName: "cmt-h", Author: "ops", Content: "new ephem", Persistent: false, CreatedAt: now.Add(-5 * 24 * time.Hour)},
	} {
		if err := st.UpsertComment(ctx, c); err != nil {
			t.Fatalf("UpsertComment %s: %v", c.ID, err)
		}
	}
	pol := store.DefaultRetentionPolicy()
	pol.CommentsDays = 30
	if _, err := st.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatalf("RunRetentionMaintenance comments: %v", err)
	}
	got, err := st.ListComments(ctx, "cmt-h", "")
	if err != nil {
		t.Fatalf("ListComments: %v", err)
	}
	gotIDs := make(map[string]bool, len(got))
	for _, c := range got {
		gotIDs[c.ID] = true
	}
	if gotIDs["cmt-old-ephem"] || !gotIDs["cmt-old-persist"] || !gotIDs["cmt-new-ephem"] {
		t.Fatalf("unexpected remaining comments after CommentsDays=30 prune: %+v", got)
	}
}

func testLastAdminGuardAndConcurrency(t *testing.T, st FullStore) {
	ctx := context.Background()

	a1, err := st.CreateUser(ctx, store.User{Username: "adm-1", PasswordHash: "h1", Role: "admin"})
	if err != nil {
		t.Fatalf("CreateUser adm-1: %v", err)
	}
	// Sole admin cannot be deleted or demoted.
	if err := st.DeleteUser(ctx, a1.ID); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("DeleteUser sole admin expected ErrLastAdmin, got %v", err)
	}
	if _, err := st.UpdateUser(ctx, a1.ID, "operator", "Demoted", ""); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("UpdateUser demote sole admin expected ErrLastAdmin, got %v", err)
	}
	// Same-role update on sole admin succeeds.
	if _, err := st.UpdateUser(ctx, a1.ID, "admin", "Admin One", ""); err != nil {
		t.Fatalf("UpdateUser keep-admin on sole admin failed: %v", err)
	}

	// Concurrent race: 2 admins both attempt delete/demote simultaneously -> at least 1 admin MUST survive!
	a2, err := st.CreateUser(ctx, store.User{Username: "adm-2", PasswordHash: "h2", Role: "admin"})
	if err != nil {
		t.Fatalf("CreateUser adm-2: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		errs[0] = st.DeleteUser(ctx, a1.ID)
	}()
	go func() {
		defer wg.Done()
		<-start
		_, errs[1] = st.UpdateUser(ctx, a2.ID, "viewer", "Demoted Two", "")
	}()
	close(start)
	wg.Wait()

	users, err := st.ListUsers(ctx)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	adminCount := 0
	for _, u := range users {
		if u.Role == "admin" {
			adminCount++
		}
	}
	if adminCount < 1 {
		t.Fatalf("concurrent last-admin race left 0 admins! errs=%v users=%+v", errs, users)
	}
	if !errors.Is(errs[0], store.ErrLastAdmin) && !errors.Is(errs[1], store.ErrLastAdmin) {
		t.Fatalf("expected at least one concurrent racer to receive ErrLastAdmin, got errs=%v", errs)
	}
}

func testPerfdataHistoricalAndNoLive(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Reject zero and out-of-bounds timestamps cleanly (no default partition).
	for _, badTS := range []time.Time{
		{},
		time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC),
		time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
			{Time: badTS, HostName: "pf-val", Metric: "m", Value: 1},
		}); !errors.Is(err, store.ErrValidation) {
			t.Fatalf("InsertPerfdata(ts=%v) expected ErrValidation, got %v", badTS, err)
		}
	}

	// Historical and far-future valid timestamps trigger on-demand partition creation.
	histTS := now.Truncate(time.Hour).Add(-400 * 24 * time.Hour)
	futureTS := time.Date(2099, 1, 1, 12, 0, 0, 0, time.UTC)
	epochTS := time.Unix(0, 0).UTC()
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: histTS.Add(5 * time.Minute), HostName: "pf-hist", ServiceDesc: "DISK", Metric: "used", Value: 42.0, UOM: "%"},
		{Time: futureTS, HostName: "pf-hist", ServiceDesc: "DISK", Metric: "used", Value: 99.0, UOM: "%"},
		{Time: epochTS, HostName: "pf-hist", ServiceDesc: "DISK", Metric: "used", Value: 1.0, UOM: "%"},
	}); err != nil {
		t.Fatalf("InsertPerfdata historical/future/epoch: %v", err)
	}
	for _, tc := range []struct {
		name string
		ts   time.Time
		want float64
	}{
		{"hist", histTS.Add(5 * time.Minute), 42.0},
		{"future", futureTS, 99.0},
		{"epoch", epochTS, 1.0},
	} {
		got, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
			HostName: "pf-hist", ServiceDesc: "DISK", Metric: "used",
			From: tc.ts.Add(-time.Minute), To: tc.ts.Add(time.Minute),
		})
		if err != nil || len(got) != 1 || math.Abs(got[0].Value-tc.want) > 1e-6 {
			t.Fatalf("QueryPerfdata(%s) mismatch: got=%+v err=%v", tc.name, got, err)
		}
	}

	// M10: >24h historical query whose To is in the past (includeLive=false) must NOT include
	// live current-hour raw points.
	h1 := now.Truncate(time.Hour).Add(-72 * time.Hour)
	h2 := now.Truncate(time.Hour).Add(-48 * time.Hour)
	curOpen := now.Truncate(time.Hour).Add(time.Second)
	if err := st.InsertPerfdata(ctx, []domain.PerfdataPoint{
		{Time: h1.Add(10 * time.Minute), HostName: "pf-nolive", ServiceDesc: "CPU", Metric: "load", Value: 10, UOM: "%"},
		{Time: h2.Add(10 * time.Minute), HostName: "pf-nolive", ServiceDesc: "CPU", Metric: "load", Value: 20, UOM: "%"},
		{Time: curOpen, HostName: "pf-nolive", ServiceDesc: "CPU", Metric: "load", Value: 999, UOM: "%"},
	}); err != nil {
		t.Fatalf("InsertPerfdata pf-nolive: %v", err)
	}
	pol := store.DefaultRetentionPolicy()
	pol.PerfdataDays = 30
	pol.HourlyRollupDays = 90
	pol.BackfillRollups = true
	if _, err := st.RunRetentionMaintenance(ctx, pol); err != nil {
		t.Fatalf("RunRetentionMaintenance pf-nolive: %v", err)
	}
	pastOnly, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName: "pf-nolive", ServiceDesc: "CPU", Metric: "load",
		From: h1.Add(-time.Hour), To: h2.Add(2 * time.Hour),
	})
	if err != nil || len(pastOnly) != 2 {
		t.Fatalf("QueryPerfdata historical(includeLive=false) expected 2 hourly pts, got %+v err=%v", pastOnly, err)
	}
	for _, pt := range pastOnly {
		if pt.Value > 50 {
			t.Fatalf("QueryPerfdata historical leaked current open-hour live point: %+v", pt)
		}
	}
}

func testParityValidationAndConcurrentRetention(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// Cross-field search parity: tokens spanning two separate columns must NOT match.
	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "alpha-host", ServiceDesc: "beta-svc",
		State: "CRITICAL", StateType: domain.StateHard, Output: "gamma-out", OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ListStateHistory(ctx, store.HistoryFilter{Query: "alpha-host beta-svc"}); err != nil || len(rows) != 0 {
		t.Fatalf("ListStateHistory cross-field query should return 0 rows, got %d err=%v", len(rows), err)
	}
	if err := st.AppendNotification(ctx, store.NotificationLogEntry{
		ObjectType: domain.ObjectHost, HostName: "alpha-host", ContactName: "beta-contact",
		NotificationType: "PROBLEM", State: "DOWN", Output: "gamma-out", OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ListNotifications(ctx, store.HistoryFilter{Query: "alpha-host beta-contact"}); err != nil || len(rows) != 0 {
		t.Fatalf("ListNotifications cross-field query should return 0 rows, got %d err=%v", len(rows), err)
	}
	if err := st.AppendAudit(ctx, "alpha-actor", "BETA_ACT", "gamma-target", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ListAudit(ctx, store.HistoryFilter{Query: "alpha-actor BETA_ACT"}); err != nil || len(rows) != 0 {
		t.Fatalf("ListAudit cross-field query should return 0 rows, got %d err=%v", len(rows), err)
	}

	// Downtime time-order validation parity (EndTime <= StartTime -> ErrValidation).
	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID: "bad-dt", ObjectType: domain.ObjectHost, HostName: "alpha-host",
		StartTime: now, EndTime: now, Active: true, CreatedAt: now,
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("UpsertDowntime(end==start) expected ErrValidation, got %v", err)
	}
	if err := st.UpsertContactDowntime(ctx, domain.ContactDowntime{
		ID: "bad-cd", ContactName: "ops",
		StartTime: now, EndTime: now.Add(-time.Minute), Active: true, CreatedAt: now,
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("UpsertContactDowntime(end<start) expected ErrValidation, got %v", err)
	}

	// Hot-tick BrokHostStatus/BrokServiceStatus metadata preservation parity.
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "meta-keep-h", Alias: "Original Alias", Address: "10.9.9.9", Notes: "Original Notes",
		Realm: "All", State: domain.HostUp, Output: "init", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "meta-keep-h", Description: "HTTP", DisplayName: "Orig Display", BPRule: "a,b",
		Notes: "Svc Notes", Realm: "All", State: domain.ServiceOK, Output: "init", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	hTick, _ := json.Marshal(domain.HostStatus{
		Name: "meta-keep-h", Alias: "OverwriteAttempt", Address: "1.2.3.4", Notes: "Bad",
		Realm: "All", State: domain.HostDown, Output: "hot-tick", UpdatedAt: now.Add(time.Second),
	})
	sTick, _ := json.Marshal(domain.ServiceStatus{
		HostName: "meta-keep-h", Description: "HTTP", DisplayName: "BadDisplay", BPRule: "bad",
		Notes: "Bad", Realm: "All", State: domain.ServiceCritical, Output: "svc-hot-tick", UpdatedAt: now.Add(time.Second),
	})
	if err := st.ApplyBroksBatchWithCursor(ctx, "sched-hot-parity", 1, []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Source: "sched-hot-parity", Timestamp: now.Add(time.Second), Payload: hTick},
		{Seq: 2, Type: domain.BrokServiceStatus, Source: "sched-hot-parity", Timestamp: now.Add(time.Second), Payload: sTick},
	}, 2); err != nil {
		t.Fatalf("ApplyBroksBatchWithCursor hot tick: %v", err)
	}
	gotH, err := st.GetHost(ctx, "meta-keep-h")
	if err != nil || gotH.State != domain.HostDown || gotH.Output != "hot-tick" ||
		gotH.Alias != "Original Alias" || gotH.Address != "10.9.9.9" || gotH.Notes != "Original Notes" {
		t.Fatalf("hot tick overwrote host cold metadata: %+v err=%v", gotH, err)
	}
	gotS, err := st.GetService(ctx, "meta-keep-h", "HTTP")
	if err != nil || gotS.State != domain.ServiceCritical || gotS.Output != "svc-hot-tick" ||
		gotS.DisplayName != "Orig Display" || gotS.BPRule != "a,b" || gotS.Notes != "Svc Notes" {
		t.Fatalf("hot tick overwrote service cold metadata: %+v err=%v", gotS, err)
	}

	// Concurrent RunRetentionMaintenance vs live state reads/writes (lock sharding stress under -race).
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 4 {
			if _, err := st.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy()); err != nil {
				errCh <- fmt.Errorf("RunRetentionMaintenance: %w", err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 20 {
			name := fmt.Sprintf("conc-h-%02d", i)
			if err := st.UpsertHostStatus(ctx, domain.HostStatus{
				Name: name, Realm: "All", State: domain.HostUp, Output: "live", UpdatedAt: now,
			}); err != nil {
				errCh <- fmt.Errorf("UpsertHostStatus %s: %w", name, err)
				continue
			}
			if _, err := st.GetHost(ctx, name); err != nil {
				errCh <- fmt.Errorf("GetHost %s: %w", name, err)
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

func testCanonicalConfigBatchFenced(t *testing.T, st FullStore) {
	batchStore, ok := any(st).(store.CanonicalConfigBatchStore)
	if !ok {
		t.Fatalf("store %T does not implement store.CanonicalConfigBatchStore", st)
	}
	ctx := context.Background()

	l1, held, err := st.AcquireOrRenewLease(ctx, "arbiter:leader", "arb-1", 10*time.Second)
	if err != nil || !held {
		t.Fatalf("AcquireOrRenewLease l1: held=%v err=%v", held, err)
	}

	// 1. Atomic initial multi-file batch put.
	if err := batchStore.ApplyCanonicalConfigBatchFenced(ctx, "arbiter:leader", l1.Epoch, []domain.ConfigFileEntry{
		{Path: "hosts/a.cfg", Content: "host a v1"},
		{Path: "hosts/b.cfg", Content: "host b v1"},
	}, nil); err != nil {
		t.Fatalf("initial ApplyCanonicalConfigBatchFenced: %v", err)
	}

	// 2. Wrong lease epoch -> ErrLeaseNotHeld with zero mutations.
	if err := batchStore.ApplyCanonicalConfigBatchFenced(ctx, "arbiter:leader", l1.Epoch+1, []domain.ConfigFileEntry{
		{Path: "hosts/a.cfg", Content: "host a bad"},
	}, []string{"hosts/b.cfg"}); !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Fatalf("wrong lease epoch expected ErrLeaseNotHeld, got %v", err)
	}
	if a, err := st.GetCanonicalConfigFile(ctx, "hosts/a.cfg"); err != nil || a.Content != "host a v1" {
		t.Fatalf("wrong lease epoch mutated hosts/a.cfg: %+v err=%v", a, err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "hosts/b.cfg"); err != nil {
		t.Fatalf("wrong lease epoch deleted hosts/b.cfg: %v", err)
	}

	// 3. Validation error mid-batch rolls back earlier valid puts atomically.
	if err := batchStore.ApplyCanonicalConfigBatchFenced(ctx, "arbiter:leader", l1.Epoch, []domain.ConfigFileEntry{
		{Path: "hosts/should-rollback.cfg", Content: "temp"},
		{Path: "   ", Content: "invalid empty path"},
	}, []string{"hosts/b.cfg"}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("invalid path in batch expected ErrValidation, got %v", err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "hosts/should-rollback.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed batch leaked hosts/should-rollback.cfg: err=%v", err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "hosts/b.cfg"); err != nil {
		t.Fatalf("failed batch deleted hosts/b.cfg: %v", err)
	}

	// 4. Atomic upsert + create + delete + idempotent delete of nonexistent path.
	if err := batchStore.ApplyCanonicalConfigBatchFenced(ctx, "arbiter:leader", l1.Epoch, []domain.ConfigFileEntry{
		{Path: "hosts/a.cfg", Content: "host a v2"},
		{Path: "hosts/c.cfg", Content: "host c v1"},
	}, []string{"hosts/b.cfg", "hosts/does-not-exist.cfg"}); err != nil {
		t.Fatalf("atomic mixed batch: %v", err)
	}
	a, err := st.GetCanonicalConfigFile(ctx, "hosts/a.cfg")
	if err != nil || a.Content != "host a v2" || a.Version != 2 {
		t.Fatalf("hosts/a.cfg after batch mismatch: %+v err=%v", a, err)
	}
	c, err := st.GetCanonicalConfigFile(ctx, "hosts/c.cfg")
	if err != nil || c.Content != "host c v1" || c.Version != 1 {
		t.Fatalf("hosts/c.cfg after batch mismatch: %+v err=%v", c, err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "hosts/b.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("hosts/b.cfg should have been deleted, got err=%v", err)
	}

	// 5. Stale epoch on one file rolls back the entire batch (including a new file).
	if err := st.ReleaseLease(ctx, "arbiter:leader", "arb-1"); err != nil {
		t.Fatalf("ReleaseLease arb-1: %v", err)
	}
	l2, held, err := st.AcquireOrRenewLease(ctx, "arbiter:leader", "arb-2", 10*time.Second)
	if err != nil || !held || l2.Epoch <= l1.Epoch {
		t.Fatalf("AcquireOrRenewLease l2: %+v held=%v err=%v", l2, held, err)
	}
	if _, err := st.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
		Path: "hosts/a.cfg", Content: "host a epoch2", UpdatedBy: "arb-2",
	}, "", "arbiter:leader", l2.Epoch); err != nil {
		t.Fatalf("PutCanonicalConfigFileFenced l2: %v", err)
	}
	if err := batchStore.ApplyCanonicalConfigBatchFenced(ctx, "", l1.Epoch, []domain.ConfigFileEntry{
		{Path: "hosts/new-stale.cfg", Content: "should not commit"},
		{Path: "hosts/a.cfg", Content: "stale overwrite"},
	}, nil); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("stale epoch batch expected ErrStaleEpoch, got %v", err)
	}
	if _, err := st.GetCanonicalConfigFile(ctx, "hosts/new-stale.cfg"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stale epoch batch leaked hosts/new-stale.cfg: err=%v", err)
	}
	if a2, err := st.GetCanonicalConfigFile(ctx, "hosts/a.cfg"); err != nil || a2.Content != "host a epoch2" {
		t.Fatalf("stale epoch batch overwrote hosts/a.cfg: %+v err=%v", a2, err)
	}

	// 6. Released lease -> ErrLeaseNotHeld.
	if err := st.ReleaseLease(ctx, "arbiter:leader", "arb-2"); err != nil {
		t.Fatalf("ReleaseLease arb-2: %v", err)
	}
	if err := batchStore.ApplyCanonicalConfigBatchFenced(ctx, "arbiter:leader", l2.Epoch, []domain.ConfigFileEntry{
		{Path: "hosts/after-release.cfg", Content: "nope"},
	}, nil); !errors.Is(err, store.ErrLeaseNotHeld) {
		t.Fatalf("released lease expected ErrLeaseNotHeld, got %v", err)
	}
}

func testConcurrentLeaseTakeoverVsFencedBatch(t *testing.T, st FullStore) {
	ctx := context.Background()
	const leaseKey = "broker:ingest:race-sched"

	// Run multiple rounds racing a fenced batch write under epoch N against an explicit
	// lease handover to epoch N+1 + immediate state read by the new lease holder.
	// Linearizability invariant: if the old holder's write commits (err == nil), the new
	// holder's post-takeover read MUST observe it; if the new holder did NOT observe it at
	// takeover, the old holder MUST NOT succeed afterward.
	for round := range 12 {
		holderA := fmt.Sprintf("broker-a-%d", round)
		holderB := fmt.Sprintf("broker-b-%d", round)
		hostName := fmt.Sprintf("race-host-%d", round)
		outA := fmt.Sprintf("written-by-a-round-%d", round)

		l1, held, err := st.AcquireOrRenewLease(ctx, leaseKey, holderA, 10*time.Second)
		if err != nil || !held {
			t.Fatalf("round %d acquire holderA: held=%v err=%v", round, held, err)
		}
		hRaw, _ := json.Marshal(domain.HostStatus{
			Name: hostName, Realm: "All", State: domain.HostUp, Output: outA,
			SchedulerName: "race-sched", UpdatedAt: time.Now().UTC(),
		})
		seq := int64(round + 1)

		start := make(chan struct{})
		var (
			wg           sync.WaitGroup
			writeErr     error
			takeoverHost *domain.HostStatus
			takeoverErr  error
			l2           store.Lease
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			writeErr = st.ApplyBroksBatchFenced(ctx, "race-sched", 1, leaseKey, l1.Epoch, []domain.Brok{
				{Seq: uint64(seq), Type: domain.BrokHostStatus, Source: "race-sched", Timestamp: time.Now().UTC(), Payload: hRaw},
			}, seq)
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := st.ReleaseLease(ctx, leaseKey, holderA); err != nil {
				takeoverErr = fmt.Errorf("release: %w", err)
				return
			}
			var ok bool
			l2, ok, takeoverErr = st.AcquireOrRenewLease(ctx, leaseKey, holderB, 10*time.Second)
			if takeoverErr != nil {
				return
			}
			if !ok || l2.Epoch <= l1.Epoch {
				takeoverErr = fmt.Errorf("expected takeover epoch > %d, got %+v ok=%v", l1.Epoch, l2, ok)
				return
			}
			h, gerr := st.GetHost(ctx, hostName)
			if gerr != nil && !errors.Is(gerr, store.ErrNotFound) {
				takeoverErr = fmt.Errorf("GetHost: %w", gerr)
				return
			}
			takeoverHost = h
		}()
		close(start)
		wg.Wait()

		if takeoverErr != nil {
			t.Fatalf("round %d takeover failed: %v", round, takeoverErr)
		}
		if err := st.ReleaseLease(ctx, leaseKey, holderB); err != nil {
			t.Fatalf("round %d cleanup release holderB: %v", round, err)
		}

		if writeErr == nil {
			// Old holder committed -> MUST have linearized BEFORE holderB took over!
			if takeoverHost == nil || takeoverHost.Output != outA {
				t.Fatalf("round %d FENCING VIOLATION: stale ApplyBroksBatchFenced (epoch %d) committed AFTER takeover (epoch %d) observed %+v!",
					round, l1.Epoch, l2.Epoch, takeoverHost)
			}
		} else {
			if !errors.Is(writeErr, store.ErrLeaseNotHeld) && !store.IsRetryable(writeErr) {
				t.Fatalf("round %d unexpected fenced write error: %v", round, writeErr)
			}
			// If holderA failed cleanly, no partial write may have appeared afterward.
			afterHost, gerr := st.GetHost(ctx, hostName)
			if gerr == nil && takeoverHost == nil {
				t.Fatalf("round %d failed ApplyBroksBatchFenced (err=%v) leaked host %+v!", round, writeErr, afterHost)
			}
		}
	}
}

func testEventBusPublishSubscribeParity(t *testing.T, st FullStore) {
	ctx := context.Background()
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	recv := make(chan []byte, 32)
	done := make(chan error, 1)
	go func() {
		done <- st.SubscribeEvents(subCtx, func(payload []byte) {
			cp := append([]byte(nil), payload...)
			select {
			case recv <- cp:
			default:
			}
		})
	}()

	// Wait for subscriber readiness by publishing a small probe until received.
	probe := []byte(`{"type":"probe","id":"eb-ready"}`)
	ready := false
	deadline := time.Now().Add(4 * time.Second)
	for !ready && time.Now().Before(deadline) {
		if err := st.PublishEvent(ctx, probe); err != nil {
			t.Fatalf("PublishEvent probe: %v", err)
		}
		select {
		case msg := <-recv:
			if string(msg) == string(probe) {
				ready = true
			}
		case <-time.After(30 * time.Millisecond):
		}
	}
	if !ready {
		t.Fatal("EventBus subscriber never became ready within 4s")
	}
	// Drain any extra queued probes.
	for {
		select {
		case <-recv:
		default:
			goto drained
		}
	}
drained:

	// 1. Empty payload is a no-op (never errors, never delivers empty message).
	if err := st.PublishEvent(ctx, nil); err != nil {
		t.Fatalf("PublishEvent(nil): %v", err)
	}
	if err := st.PublishEvent(ctx, []byte{}); err != nil {
		t.Fatalf("PublishEvent(empty): %v", err)
	}

	// 2. Normal JSON event delivery.
	normal := []byte(`{"type":"host_status","data":{"name":"eb-parity"}}`)
	if err := st.PublishEvent(ctx, normal); err != nil {
		t.Fatalf("PublishEvent normal: %v", err)
	}
	waitForEvent := func(match func(msg []byte) bool, desc string) []byte {
		t.Helper()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case msg := <-recv:
				if len(msg) == 0 {
					t.Fatal("EventBus delivered empty payload")
				}
				if match(msg) {
					return msg
				}
			case <-timer.C:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}
	waitForEvent(func(msg []byte) bool {
		return string(msg) == string(normal)
	}, "normal host_status event")

	// 3. Oversized (>7500 B) payload is compacted to valid JSON <= 7500 bytes preserving type.
	bigBlob := make([]byte, 9000)
	for i := range bigBlob {
		bigBlob[i] = 'x'
	}
	oversized, _ := json.Marshal(map[string]any{
		"type": "service_status",
		"data": map[string]any{"blob": string(bigBlob)},
	})
	if err := st.PublishEvent(ctx, oversized); err != nil {
		t.Fatalf("PublishEvent oversized: %v", err)
	}
	compacted := waitForEvent(func(msg []byte) bool {
		var env struct {
			Events []struct {
				Type string `json:"type"`
				Data struct {
					OriginalType string `json:"original_type"`
					Truncated    bool   `json:"truncated"`
				} `json:"data"`
			} `json:"events"`
		}
		return json.Unmarshal(msg, &env) == nil &&
			len(env.Events) == 1 &&
			env.Events[0].Type == "resync_object" &&
			env.Events[0].Data.OriginalType == "service_status" &&
			env.Events[0].Data.Truncated
	}, "compacted oversized service_status event")
	if len(compacted) > 7500 || !json.Valid(compacted) {
		t.Fatalf("oversized event was not compacted cleanly: len=%d valid=%v", len(compacted), json.Valid(compacted))
	}

	// 4. Context cancellation exits SubscribeEvents cleanly with nil error.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SubscribeEvents after cancel returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SubscribeEvents did not exit after context cancellation")
	}
}
