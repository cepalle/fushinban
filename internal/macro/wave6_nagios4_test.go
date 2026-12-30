// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

func TestWave6_Nagios4MacrosDateFormatAndKeepUnknown(t *testing.T) {
	r, _ := timeperiod.ParseRanges("09:00-17:00")
	tpEval := timeperiod.NewEvaluator([]domain.TimePeriod{
		{Name: "work", Weekdays: map[time.Weekday][]domain.TimeRange{time.Monday: r}},
	})
	now := time.Date(2026, time.July, 6, 14, 30, 0, 0, time.UTC) // Monday 10:30 EDT
	nyLoc, err := timeperiod.ResolveTimezone("America/New_York")
	if err != nil {
		t.Fatalf("ResolveTimezone: %v", err)
	}
	keepFalse := false
	ctx := Context{
		GlobalSettings: &domain.GlobalSettings{
			AdminEmail: "admin@example.com",
			AdminPager: "+33100000000",
		},
		Host: &domain.Host{
			Name:         "web-1",
			CheckCommand: "check-host-alive",
			Importance:   5,
		},
		HostStatus: &domain.HostStatus{
			Name:               "web-1",
			State:              domain.HostDown,
			LastState:          domain.HostUnreachable,
			LastHardState:      domain.HostUp,
			EventID:            11,
			LastEventID:        10,
			ProblemID:          3,
			LastProblemID:      2,
			CheckType:          1,
			PercentStateChange: 12.5,
			NotificationNumber: 2,
		},
		Service: &domain.Service{
			HostName:     "web-1",
			Description:  "HTTP",
			CheckCommand: "check_http!-u /",
			IsVolatile:   true,
			Importance:   4,
		},
		ServiceStatus: &domain.ServiceStatus{
			HostName:           "web-1",
			Description:        "HTTP",
			State:              domain.ServiceCritical,
			LastState:          domain.ServiceWarning,
			LastHardState:      domain.ServiceOK,
			EventID:            22,
			LastEventID:        21,
			ProblemID:          6,
			LastProblemID:      5,
			CheckType:          0,
			PercentStateChange: 33.33,
			NotificationNumber: 4,
		},
		Contact: &domain.Contact{
			Name:      "alice",
			Addresses: []string{"addr1", "addr2", "addr3", "addr4", "addr5", "addr6"},
		},
		HostGroup: &domain.HostGroup{
			Name: "web", Notes: "hg note", NotesURL: "https://hg", ActionURL: "https://hga",
		},
		ServiceGroup: &domain.ServiceGroup{
			Name: "http", Notes: "sg note", NotesURL: "https://sg", ActionURL: "https://sga",
		},
		Summary: &SummaryStats{
			TotalHostProblemsUnhandled:     3,
			TotalHostsDownUnhandled:        2,
			TotalHostsUnreachableUnhandled: 1,
			TotalServiceProblemsUnhandled:  9,
			TotalServicesWarningUnhandled:  4,
			TotalServicesCriticalUnhandled: 3,
			TotalServicesUnknownUnhandled:  2,
		},
		TimePeriods:             tpEval,
		Location:                nyLoc,
		DateFormat:              "euro",
		ProgramStartTime:        time.Unix(1700000000, 0).UTC(),
		EventStartTime:          time.Unix(1700000500, 0).UTC(),
		AckAuthorName:           "ackuser",
		AckAuthorAlias:          "Ack User",
		NotificationAuthorName:  "notifuser",
		NotificationAuthorAlias: "Notif User",
		Now:                     now,
	}

	checks := map[string]string{
		"$ADMINEMAIL$":                     "admin@example.com",
		"$ADMINPAGER$":                     "+33100000000",
		"$CONTACTADDRESS1$":                "addr1",
		"$CONTACTADDRESS6$":                "addr6",
		"$HOSTGROUPNOTES$":                 "hg note",
		"$HOSTGROUPNOTESURL$":              "https://hg",
		"$HOSTGROUPACTIONURL$":             "https://hga",
		"$SERVICEGROUPNOTES$":              "sg note",
		"$SERVICEGROUPNOTESURL$":           "https://sg",
		"$SERVICEGROUPACTIONURL$":          "https://sga",
		"$TOTALHOSTPROBLEMSUNHANDLED$":     "3",
		"$TOTALHOSTSDOWNUNHANDLED$":        "2",
		"$TOTALHOSTSUNREACHABLEUNHANDLED$": "1",
		"$TOTALSERVICEPROBLEMSUNHANDLED$":  "9",
		"$TOTALSERVICESWARNINGUNHANDLED$":  "4",
		"$TOTALSERVICESCRITICALUNHANDLED$": "3",
		"$TOTALSERVICESUNKNOWNUNHANDLED$":  "2",
		"$HOSTCHECKCOMMAND$":               "check-host-alive",
		"$SERVICECHECKCOMMAND$":            "check_http!-u /",
		"$HOSTCHECKTYPE$":                  "PASSIVE",
		"$SERVICECHECKTYPE$":               "ACTIVE",
		"$SERVICEISVOLATILE$":              "1",
		"$HOSTPERCENTCHANGE$":              "12.50",
		"$SERVICEPERCENTCHANGE$":           "33.33",
		"$HOSTEVENTID$":                    "11",
		"$LASTHOSTEVENTID$":                "10",
		"$HOSTPROBLEMID$":                  "3",
		"$LASTHOSTPROBLEMID$":              "2",
		"$SERVICEEVENTID$":                 "22",
		"$LASTSERVICEEVENTID$":             "21",
		"$SERVICEPROBLEMID$":               "6",
		"$LASTSERVICEPROBLEMID$":           "5",
		"$LASTHOSTSTATE$":                  "UNREACHABLE",
		"$LASTHOSTHARDSTATE$":              "UP",
		"$LASTSERVICESTATE$":               "WARNING",
		"$LASTSERVICEHARDSTATE$":           "OK",
		"$HOSTVALUE$":                      "5",
		"$SERVICEVALUE$":                   "4",
		"$HOSTACKAUTHORNAME$":              "ackuser",
		"$HOSTACKAUTHORALIAS$":             "Ack User",
		"$SERVICEACKAUTHORNAME$":           "ackuser",
		"$SERVICEACKAUTHORALIAS$":          "Ack User",
		"$NOTIFICATIONAUTHORNAME$":         "notifuser",
		"$NOTIFICATIONAUTHORALIAS$":        "Notif User",
		"$NOTIFICATIONNUMBER$":             "4",
		"$PROCESSSTARTTIME$":               "1700000000",
		"$EVENTSTARTTIME$":                 "1700000500",
		"$ISVALIDTIME:work$":               "1",
		"$NEXTVALIDTIME:work$":             "1783348200",
		"$DATE$":                           "06-07-2026",
		"$SHORTDATETIME$":                  "06-07-2026 10:30:00",
	}
	for tpl, want := range checks {
		if got := Resolve(tpl, ctx); got != want {
			t.Errorf("Resolve(%q) = %q, want %q", tpl, got, want)
		}
	}

	// KeepUnknownMacros=false strips unresolved tokens cleanly.
	ctx.KeepUnknownMacros = &keepFalse
	if got := Resolve("a=$NO_SUCH_MACRO$;b=$HOSTNAME$", ctx); got != "a=;b=web-1" {
		t.Errorf("keep_unknown_macros=0 composite = %q, want a=;b=web-1", got)
	}
	if got := Resolve("$NO_SUCH_MACRO$", ctx); got != "" {
		t.Errorf("keep_unknown_macros=0 single = %q, want empty", got)
	}
}
