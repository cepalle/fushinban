// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"
)

func TestSettingsOfAHost(t *testing.T) {
	configured := map[string]string{"_env": "prod"}
	h := Host{CheckInterval: time.Minute, CustomVars: configured}
	for _, tc := range []struct {
		attr        Attribute
		value, want string // want is "" when the value must be refused
	}{
		{AttrCheckInterval, "30.5", "30.5"},
		{AttrCheckInterval, "0", ""},
		{AttrRetryInterval, "NaN", ""},
		{AttrMaxCheckAttempts, "5", "5"},
		{AttrMaxCheckAttempts, "0", ""},
		{AttrCheckCommand, " check_ping ", "check_ping"},
		{AttrFlapDetection, "1", "1"},
		{AttrNotificationOptions, "d, u,,r", "d,u,r"},
		{CustomVarAttribute("ENV"), "test", "test"},
		{CustomVarAttribute("_new"), "x", "x"},
	} {
		s, ok := h.Setting(tc.attr)
		if !ok {
			t.Fatalf("%s cannot be changed", tc.attr)
		}
		before := s.Value()
		err := s.Set(tc.value)
		if tc.want == "" {
			if !errors.Is(err, ErrValidation) || s.Value() != before {
				t.Errorf("%s = %q: error %v, value %q (was %q)", tc.attr, tc.value, err, s.Value(), before)
			}
			continue
		}
		if err != nil || s.Value() != tc.want {
			t.Errorf("%s = %q: got %q, %v", tc.attr, tc.value, s.Value(), err)
		}
	}
	if h.CheckInterval != 30500*time.Millisecond || !slices.Equal(h.NotificationOptions, []string{"d", "u", "r"}) {
		t.Errorf("host: %+v", h)
	}
	if want := map[string]string{"_env": "test", "_NEW": "x"}; !maps.Equal(h.CustomVars, want) {
		t.Errorf("custom variables: %v, want %v", h.CustomVars, want)
	}
	if configured["_env"] != "prod" || len(configured) != 1 {
		t.Errorf("the configuration was changed: %v", configured)
	}
	if _, ok := h.Setting(AttrHostNotifications); ok {
		t.Error("a host has an attribute of contacts")
	}
}

func TestSettingsOfServicesAndContacts(t *testing.T) {
	var s Service
	var c Contact
	set := func(setting Setting, ok bool, v string) {
		t.Helper()
		if !ok || setting.Set(v) != nil || setting.Value() != v {
			t.Errorf("%q was not stored", v)
		}
	}
	for attr, v := range map[Attribute]string{
		AttrCheckInterval: "10", AttrRetryInterval: "5", AttrMaxCheckAttempts: "2", AttrCheckCommand: "a", AttrCheckPeriod: "b",
		AttrEventHandler: "c", AttrNotificationPeriod: "d", AttrNotificationOptions: "w,c", AttrFlapDetection: "1", AttrObsess: "1", "_X": "y",
	} {
		setting, ok := s.Setting(attr)
		set(setting, ok, v)
	}
	for attr, v := range map[Attribute]string{
		AttrHostNotifications: "1", AttrServiceNotifications: "1", AttrHostNotificationPeriod: "a", AttrServiceNotificationPeriod: "b", "_X": "y",
	} {
		setting, ok := c.Setting(attr)
		set(setting, ok, v)
	}
	if s.EventHandler != "c" || !s.ObsessOver || !c.HostNotificationsEnabled || c.ServiceNotificationPeriod != "b" {
		t.Errorf("service %+v, contact %+v", s, c)
	}
}

func TestProgramSettings(t *testing.T) {
	off := false
	gs := &GlobalSettings{EnableFlapDetection: &off, GlobalHostEventHandler: "fix"}
	ps := NewProgramSettings(gs, nil)
	if !ps.Notifications || ps.FlapDetection || ps.ObsessOverHosts || ps.GlobalHostEventHandler != "fix" {
		t.Errorf("without overrides: %+v", ps)
	}
	ps = NewProgramSettings(gs, []RuntimeOverride{
		{Scope: ScopeProgram, Attribute: AttrNotifications, Value: "0"},
		{Scope: ScopeProgram, Attribute: AttrFlapDetection, Value: "1"},
		{Scope: ScopeProgram, Attribute: AttrEventHandlers, Value: "0", Removed: true},
		{Scope: ScopeProgram, Attribute: "from_a_later_version", Value: "1"},
		{Scope: ScopeObject, HostName: "web", Attribute: AttrFlapDetection, Value: "0"},
	})
	if ps.Notifications || !ps.FlapDetection || !ps.EventHandlers {
		t.Errorf("with overrides: %+v", ps)
	}
	for _, attr := range []Attribute{
		AttrNotifications, AttrEventHandlers, AttrFlapDetection, AttrExecuteHostChecks, AttrExecuteServiceChecks,
		AttrAcceptPassiveHost, AttrAcceptPassiveService, AttrCheckHostFreshness, AttrCheckServiceFreshness,
		AttrPerformanceData, AttrObsessOverHosts, AttrObsessOverServices, AttrGlobalHostEventHandler, AttrGlobalServiceEventHandler,
	} {
		if s, ok := ps.Setting(attr); !ok || s.Set("1") != nil || s.Value() != "1" {
			t.Errorf("%s cannot be changed", attr)
		}
		if attr.ModifiedBit() == 0 {
			t.Errorf("%s has no bit", attr)
		}
	}
}
