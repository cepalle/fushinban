// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func decodePayload[T any](t *testing.T, b domain.Brok) *T {
	t.Helper()
	v := new(T)
	if err := json.Unmarshal(b.Payload, v); err != nil {
		t.Fatalf("payload of %s: %v", b.Type, err)
	}
	return v
}

func change(key checkKey, attr domain.Attribute, value string) domain.ExternalCommand {
	return domain.ExternalCommand{
		Kind: domain.CmdChangeAttribute, ObjectType: key.objectType, HostName: key.hostName, ServiceDesc: key.svcDesc,
		Attribute: attr, Value: value, Author: "ops",
	}
}

func onProgram(kind domain.ExternalCommandKind) domain.ExternalCommand {
	return domain.ExternalCommand{Kind: kind, Scope: domain.ScopeProgram, Author: "ops"}
}

// What operators change outlives a reload, and the configuration takes over again once they take
// it back.
func TestOverridesOutliveAReload(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	mustExecute(t, d,
		change(hostH, domain.AttrMaxCheckAttempts, "7"),
		change(svcS, domain.CustomVarAttribute("tier"), "gold"),
		domain.ExternalCommand{Kind: domain.CmdDisableNotifications, Scope: domain.ScopeContact, ContactName: "alice"},
		onProgram(domain.CmdDisableNotifications),
	)
	if got := d.hosts["h"]; got.MaxAttempts != 7 || got.ModifiedAttributes != domain.ModMaxCheckAttempts {
		t.Fatalf("status: max attempts %d, modified attributes %d", got.MaxAttempts, got.ModifiedAttributes)
	}

	slice := oneOfEach(domain.GlobalSettings{})
	slice.Hosts[0].MaxCheckAttempts, slice.Hosts[0].CheckInterval = 3, 5*time.Minute
	mustReload(t, d, "v2", slice)
	host, svc, contact := d.hostCfg["h"], d.svcCfg[svcS.service()], d.contacts["alice"]
	if host.MaxCheckAttempts != 7 || host.CheckInterval != 5*time.Minute || d.hosts["h"].MaxAttempts != 7 {
		t.Fatalf("host after the reload: %d attempts, every %v", host.MaxCheckAttempts, host.CheckInterval)
	}
	if svc.CustomVars["_TIER"] != "gold" || contact.HostNotificationsEnabled || contact.ServiceNotificationsEnabled || d.program.Notifications {
		t.Fatalf("lost: %v, %+v, %+v", svc.CustomVars, contact, d.program)
	}

	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdChangeModifiedAttributes, ObjectType: domain.ObjectHost, HostName: "h", Author: "ops"},
		onProgram(domain.CmdEnableNotifications))
	if got := d.hostCfg["h"].MaxCheckAttempts; got != 3 || d.hosts["h"].ModifiedAttributes != 0 || !d.program.Notifications {
		t.Fatalf("back to the configuration: %d attempts, attributes %d, %+v", got, d.hosts["h"].ModifiedAttributes, d.program)
	}
	mustReload(t, d, "v3", slice)
	if got := d.hostCfg["h"].MaxCheckAttempts; got != 3 || !d.program.Notifications {
		t.Fatal("an override taken back came back")
	}
}

// The configuration that the Arbiter sent, and the one other goroutines may read, stay as they are.
func TestOverridesLeaveTheConfigurationAlone(t *testing.T) {
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Hosts[0].CustomVars = map[string]string{"_TIER": "silver"}
	d, _ := newLoadedScheduler(t, testNow, slice, nil)
	before := d.hostCfg["h"].CustomVars
	mustExecute(t, d, change(hostH, domain.CustomVarAttribute("tier"), "gold"))
	if before["_TIER"] != "silver" || slice.Hosts[0].CustomVars["_TIER"] != "silver" || d.hostCfg["h"].CustomVars["_TIER"] != "gold" {
		t.Fatalf("shared map %v, slice %v, now %v", before, slice.Hosts[0].CustomVars, d.hostCfg["h"].CustomVars)
	}
}

func TestOverridesReachTheNextScheduler(t *testing.T) {
	first, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	cursor := first.LastBrokSeq()
	mustExecute(t, first, onProgram(domain.CmdDisableNotifications), change(hostH, domain.AttrCheckInterval, "300"),
		change(svcS, domain.AttrCheckPeriod, ""), change(svcS, domain.AttrRetryInterval, "9"))
	saved := make(map[domain.Attribute]domain.RuntimeOverride)
	for _, b := range first.FetchBroks(cursor, 100).Broks {
		if b.Type == domain.BrokRuntimeOverride {
			o := decodePayload[domain.RuntimeOverride](t, b)
			saved[o.Attribute] = *o
		}
	}
	if len(saved) != 3 {
		t.Fatalf("expected three overrides for the Brokers (check_period is as configured), got %+v", saved)
	}

	snap := domain.RetentionSnapshot{}
	for _, o := range saved {
		snap.Overrides = append(snap.Overrides, o)
	}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { rpc.WriteJSON(w, http.StatusOK, snap) }))
	defer broker.Close()
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Services[0].RetainNonStatusInformation = new(false)
	next, _ := newLoadedScheduler(t, testNow, nil, nil)
	if err := next.ApplyConfig(rpc.PushConfigRequest{
		Active: true, ConfigHash: "h", LeaderEpoch: 1, SchedulerEpoch: 1, Slice: slice, Peers: rpc.PeerDirectory{BrokerURL: broker.URL},
	}); err != nil {
		t.Fatal(err)
	}
	if next.program.Notifications || next.hostCfg["h"].CheckInterval != 5*time.Minute {
		t.Fatalf("not taken over: %+v, every %v", next.program, next.hostCfg["h"].CheckInterval)
	}
	if got := next.svcCfg[svcS.service()].RetryInterval; got != 0 {
		t.Fatalf("retain_nonstatus_information=0, but retry_interval=%v was kept", got)
	}
}

func TestReloadAppliesGlobalDirectives(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{ServiceCheckTimeout: 10 * time.Second}), nil)
	mustReload(t, d, "v2", oneOfEach(domain.GlobalSettings{
		EnableNotifications: new(false), ExecuteHostChecks: new(false), ServiceCheckTimeout: 99 * time.Second, GlobalHostEventHandler: "c",
	}))
	if d.program.Notifications || d.program.ExecuteHostChecks || d.program.GlobalHostEventHandler != "c" {
		t.Fatalf("program settings after the reload: %+v", d.program)
	}
	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdForceCheck, HostName: "h", ServiceDesc: "s"})
	if got := d.LeaseChecks("p", 10); len(got) != 1 || got[0].Timeout != 99*time.Second {
		t.Fatalf("expected the service only, with the new timeout, got %+v", got)
	}
}

// A flag changed by an operator stays as it is, unless the configuration of that flag changes.
func TestReloadKeepsTheFlagsOfOperators(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	mustExecute(t, d,
		domain.ExternalCommand{Kind: domain.CmdDisableNotifications, HostName: "h"},
		domain.ExternalCommand{Kind: domain.CmdDisableChecks, HostName: "h", ServiceDesc: "s"},
	)
	slice := oneOfEach(domain.GlobalSettings{})
	slice.Hosts[0].PassiveChecksEnabled = false
	mustReload(t, d, "v2", slice)
	h, s := d.hosts["h"], d.svcs[svcS.service()]
	if h.NotificationsEnabled || s.ActiveChecksEnabled {
		t.Fatal("changes of operators lost")
	}
	if h.PassiveChecksEnabled {
		t.Fatal("passive_checks_enabled=0 ignored on a reload")
	}
	if h.ModifiedAttributes != domain.ModNotifications || s.ModifiedAttributes != domain.ModActiveChecks {
		t.Fatalf("modified attributes: host %d, service %d", h.ModifiedAttributes, s.ModifiedAttributes)
	}
	if _, queued := d.queuedKeys[svcS]; queued {
		t.Fatal("a check is planned for a service whose checks are off")
	}
}

func TestChangeAttributeRefusesNonsense(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	for _, tc := range []struct {
		cmd  domain.ExternalCommand
		want error
	}{
		{change(hostH, domain.AttrCheckCommand, "nope!1"), ErrNotFound},
		{change(hostH, domain.AttrCheckCommand, ""), domain.ErrValidation},
		{change(hostH, domain.AttrCheckPeriod, "nope"), ErrNotFound},
		{change(hostH, domain.AttrCheckInterval, "-5"), domain.ErrValidation},
		{change(hostH, domain.AttrMaxCheckAttempts, "0"), domain.ErrValidation},
		{change(hostH, domain.AttrHostNotifications, "1"), domain.ErrValidation}, // for contacts
		{change(hostCheckKey("elsewhere"), domain.AttrCheckCommand, "c"), ErrHostNotOwned},
	} {
		if err := d.ExecuteCommand(tc.cmd); !errors.Is(err, tc.want) {
			t.Errorf("%s=%q on %s: %v, want %v", tc.cmd.Attribute, tc.cmd.Value, tc.cmd.HostName, err, tc.want)
		}
	}
	if len(d.overrides) != 0 {
		t.Fatalf("something was recorded: %+v", d.overrides)
	}
}

// Notifications held by an operator leave once the delay is over, or are dropped if the problem ends.
func TestDelayedNotifications(t *testing.T) {
	d, fc := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
	until := testNow.Add(10 * time.Minute)
	mustExecute(t, d, result(hostH, 0, "UP"),
		domain.ExternalCommand{Kind: domain.CmdDelayNotification, HostName: "h", DelayUntil: &until}, result(hostH, 1, "DOWN"))
	// The delay ends with the state it was given for.
	if got := alertTypes(leaseAlerts(d)); len(got) != 1 {
		t.Fatalf("expected the PROBLEM at once, got %v", got)
	}

	mustExecute(t, d, result(svcS, 0, "OK"), result(hostH, 0, "UP"))
	leaseAlerts(d)
	mustExecute(t, d, domain.ExternalCommand{Kind: domain.CmdSetNotificationNumber, HostName: "h", ServiceDesc: "s"},
		domain.ExternalCommand{Kind: domain.CmdDisableNotifications, HostName: "h", ServiceDesc: "s"}, result(svcS, 2, "CRIT"),
		domain.ExternalCommand{Kind: domain.CmdDelayNotification, HostName: "h", ServiceDesc: "s", DelayUntil: &until},
		domain.ExternalCommand{Kind: domain.CmdEnableNotifications, HostName: "h", ServiceDesc: "s"}, result(svcS, 2, "CRIT"))
	d.tick()
	if got := leaseAlerts(d); len(got) != 0 {
		t.Fatalf("held until %v, got %v", until, alertTypes(got))
	}
	fc.Advance(11 * time.Minute)
	d.touchArbiterContact()
	d.tick()
	if got := alertTypes(leaseAlerts(d)); len(got) != 1 || got[0] != domain.NotificationProblem {
		t.Fatalf("expected the PROBLEM after the delay, got %v", got)
	}
}

func TestRetentionMasksOfProgramAndContacts(t *testing.T) {
	d, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{
		RetainedProcessMasks: domain.AttributeMasks{Host: int(domain.ModActiveChecks), Service: int(domain.ModPassiveChecks)},
		RetainedContactMasks: domain.AttributeMasks{Service: int(domain.ModNotifications)},
	}), nil)
	alice := overrideOwner{scope: domain.ScopeContact, contact: "alice"}
	for _, c := range []struct {
		owner overrideOwner
		attr  domain.Attribute
		kept  bool
	}{
		{programOwner, domain.AttrExecuteHostChecks, false},
		{programOwner, domain.AttrExecuteServiceChecks, true},
		{programOwner, domain.AttrAcceptPassiveService, false},
		{programOwner, domain.AttrNotifications, true},
		{alice, domain.AttrHostNotifications, true},
		{alice, domain.AttrServiceNotifications, false},
	} {
		if got := d.retainsOverrideLocked(c.owner, c.attr); got != c.kept {
			t.Errorf("%v %s: kept %v, want %v", c.owner.scope, c.attr, got, c.kept)
		}
	}
}
