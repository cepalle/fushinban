// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestFacetMatcher(t *testing.T) {
	tVal := true
	fVal := false

	t.Run("empty_matches_all", func(t *testing.T) {
		m := (HostFilter{}).FacetMatcher()
		if !m.Valid() {
			t.Fatal("expected empty FacetMatcher to be valid")
		}
		if !m.Matches(domain.StateSoft, true, true, true, false, false) {
			t.Fatal("empty matcher must accept any flags")
		}
		if !m.Matches(domain.StateHard, false, false, false, true, true) {
			t.Fatal("empty matcher must accept any flags")
		}
	})

	t.Run("invalid_state_type_matches_nothing", func(t *testing.T) {
		m := (ServiceFilter{StateType: "invalid"}).FacetMatcher()
		if m.Valid() {
			t.Fatal("expected invalid state_type matcher to report Valid()==false")
		}
		if m.Matches(domain.StateHard, false, false, false, true, true) {
			t.Fatal("invalid matcher must never match")
		}
	})

	t.Run("checks_and_notifications_disabled_semantics", func(t *testing.T) {
		// ChecksDisabled=true means activeChecksEnabled == false.
		mDisabled := (HostFilter{ChecksDisabled: &tVal, NotificationsDisabled: &tVal}).FacetMatcher()
		if !mDisabled.Matches(domain.StateHard, false, false, false, false, false) {
			t.Fatal("expected match when activeChecksEnabled=false and notificationsEnabled=false")
		}
		if mDisabled.Matches(domain.StateHard, false, false, false, true, false) {
			t.Fatal("must not match when activeChecksEnabled=true")
		}
		if mDisabled.Matches(domain.StateHard, false, false, false, false, true) {
			t.Fatal("must not match when notificationsEnabled=true")
		}

		// ChecksDisabled=false means activeChecksEnabled == true.
		mEnabled := (HostFilter{ChecksDisabled: &fVal, NotificationsDisabled: &fVal}).FacetMatcher()
		if !mEnabled.Matches(domain.StateHard, false, false, false, true, true) {
			t.Fatal("expected match when activeChecksEnabled=true and notificationsEnabled=true")
		}
		if mEnabled.Matches(domain.StateHard, false, false, false, false, true) {
			t.Fatal("must not match when activeChecksEnabled=false")
		}
	})

	t.Run("combined_tri_state_and_case_insensitive_state_type", func(t *testing.T) {
		m := (ServiceFilter{
			StateType:    "  SoFt ",
			Flapping:     &tVal,
			InDowntime:   &fVal,
			Acknowledged: &tVal,
		}).FacetMatcher()
		if !m.Valid() {
			t.Fatal("expected valid matcher")
		}
		if !m.Matches(domain.StateSoft, true, false, true, true, true) {
			t.Fatal("expected exact match")
		}
		if m.Matches(domain.StateHard, true, false, true, true, true) {
			t.Fatal("hard must not match soft")
		}
		if m.Matches(domain.StateSoft, false, false, true, true, true) {
			t.Fatal("flapping=false must not match flapping=true")
		}
		if m.Matches(domain.StateSoft, true, true, true, true, true) {
			t.Fatal("in_downtime=true must not match in_downtime=false")
		}
		if m.Matches(domain.StateSoft, true, false, false, true, true) {
			t.Fatal("acknowledged=false must not match acknowledged=true")
		}
	})
}
