// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "testing"

func TestCommandLogLine(t *testing.T) {
	for _, tc := range []struct {
		cmd  ExternalCommand
		want string
	}{
		{ExternalCommand{Raw: "ADD_HOST_COMMENT;web;1;alice;a;b", Kind: CmdAddComment}, "ADD_HOST_COMMENT;web;1;alice;a;b"},
		{ExternalCommand{Kind: CmdAcknowledge, HostName: "web", ServiceDesc: "HTTP", Author: "alice", Comment: "on it"}, "ACKNOWLEDGE;web;HTTP;alice;on it"},
		{ExternalCommand{Kind: CmdDisableNotifications, Scope: ScopeProgram, Author: "alice"}, "DISABLE_NOTIFICATIONS"},
		{ExternalCommand{Kind: CmdChangeAttribute, HostName: "web", Attribute: AttrCheckInterval, Value: "60"}, "CHANGE_ATTRIBUTE;web;check_interval;60"},
		// The value of a custom variable may be a secret.
		{ExternalCommand{Raw: "CHANGE_CUSTOM_HOST_VAR;web;SNMP;s3cret", Kind: CmdChangeAttribute, HostName: "web", Attribute: "_SNMP", Value: "s3cret"}, "CHANGE_CUSTOM_HOST_VAR;web;SNMP;***"},
	} {
		if got := tc.cmd.LogLine(); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestNumericRef(t *testing.T) {
	const maxJSSafeInt = int64(1)<<53 - 1
	if n := NumericRef("42"); n != 42 {
		t.Errorf("a number became %d", n)
	}
	a, b := NumericRef("c0ffee"), NumericRef("c0ffef")
	if a <= 0 || b <= 0 || a == b || a != NumericRef("c0ffee") {
		t.Errorf("references: %d, %d", a, b)
	}
	for _, sample := range []string{"c0ffee", "c0ffef", "cmt-0001", "dt-uuid-12345678-9abc-def0"} {
		if n := NumericRef(sample); n <= 0 || n > maxJSSafeInt {
			t.Errorf("NumericRef(%q) = %d, want in [1, %d] (JS safe integer)", sample, n, maxJSSafeInt)
		}
	}
	if n := (&Downtime{ID: "x", TriggerID: 7}).Number(); n != 7 {
		t.Errorf("a downtime with a number has %d", n)
	}
}
