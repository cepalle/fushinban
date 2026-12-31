// SPDX-License-Identifier: AGPL-3.0-or-later

package nagiostats

import (
	"strings"
	"testing"
	"time"
)

const statusFile = `# a comment
info {
	created=1000
	version=4.6.0
	}

programstatus {
	nagios_pid=42
	program_start=900
	active_scheduled_host_check_stats=1,2,3
	active_ondemand_host_check_stats=10,20,30
	external_command_stats=4,5,6
	}

hoststatus {
	host_name=h {
	current_state=1
	has_been_checked=1
	should_be_scheduled=1
	check_execution_time=0.250
	check_latency=0.125
	percent_state_change=12.50
	last_check=960
	}

servicestatus {
	check_type=1
	current_state=3
	is_flapping=1
	scheduled_downtime_depth=2
	check_latency=1.5
	last_check=500
	plugin_output=a=b
	}

servicestatus {
	has_been_checked=1
	check_execution_time=2
	check_latency=4
	percent_state_change=50
	last_check=0
	}
`

func TestStats(t *testing.T) {
	stats, err := Read(strings.NewReader(statusFile), time.Unix(1020, 0))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := stats.Print(&out, "status.dat"); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"Status File Age:                        0d 0h 0m 20s",
		"Program Running Time:                   0d 0h 2m 0s",
		"Total Service State Change:             0.000 / 50.000 / 25.000 %",
		"Passive Services Last 1/5/15/60 min:    0 / 0 / 1 / 1",
		"Services Ok/Warn/Unk/Crit:              1 / 0 / 1 / 0",
		"Active Hosts Last 1/5/15/60 min:        1 / 1 / 1 / 1",
		"Hosts Up/Down/Unreach:                  0 / 1 / 0",
		"Active Host Checks Last 1/5/15 min:     11 / 22 / 33",
		"External Commands Last 1/5/15 min:      4 / 5 / 6",
	} {
		if !strings.Contains(out.String(), line+"\n") {
			t.Errorf("no line %q in\n%s", line, out.String())
		}
	}

	out.Reset()
	names := []string{"NAGIOSVERPID", "NUMSVCPROB", "NUMSVCDOWNTIME", "AVGACTHSTEXT", "MAXACTSVCLAT", "NUMHSTACTCHK60M", "NUMACTHSTCHECKS5M", "WHAT"}
	if err := stats.MRTG(&out, names, ";"); err != nil {
		t.Fatal(err)
	}
	if want := "Nagios 4.6.0 (pid=42);1;1;250;4000;1;22;WHAT;\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}
