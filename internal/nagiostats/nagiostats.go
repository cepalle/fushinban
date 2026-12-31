// SPDX-License-Identifier: AGPL-3.0-or-later

// Package nagiostats works out the figures of the nagiostats program of Nagios from a status file.
package nagiostats

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const maxLine = 4 << 20

// Stats are the figures of a status file.
type Stats struct {
	created      time.Time
	version      string
	programStart time.Time
	pid          int
	hosts        objects
	services     objects
	// recent holds the *_stats of the program status: what happened in the last 1, 5 and 15
	// minutes.
	recent map[string][3]int
	now    time.Time
}

// objects are the figures of the hosts, or of the services.
type objects struct {
	total, checked, scheduled, flapping, inDowntime int
	states                                          [4]int
	stateChange                                     spread
	active, passive                                 kind
}

// kind is about the objects last checked in a way, actively or passively.
type kind struct {
	count                           int
	latency, execution, stateChange spread
	since                           [4]int // checked in the last 1, 5, 15 and 60 minutes
}

type spread struct {
	min, max, avg float64
	n             int
}

func (s *spread) add(v float64) {
	s.n++
	if s.n == 1 || v < s.min {
		s.min = v
	}
	if s.n == 1 || v > s.max {
		s.max = v
	}
	s.avg = (s.avg*float64(s.n-1) + v) / float64(s.n)
}

var periods = [4]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// Read works out the figures of a status file, as of now.
func Read(r io.Reader, now time.Time) (*Stats, error) {
	s := &Stats{recent: make(map[string][3]int), now: now}
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, maxLine)
	block, fields := "", make(map[string]string)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if name, ok := strings.CutSuffix(line, " {"); ok && !strings.Contains(name, "=") {
			block = name
			clear(fields)
			continue
		}
		if line == "}" {
			s.end(block, fields)
			block = ""
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok && block != "" {
			fields[key] = value
		}
	}
	return s, lines.Err()
}

// parse reads a number, 0 for what is not one.
func parse(value string) float64 {
	n, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0
	}
	return n
}

func (s *Stats) end(block string, fields map[string]string) {
	number := func(key string) int { return int(parse(fields[key])) }
	date := func(key string) time.Time { return time.Unix(int64(number(key)), 0) }
	switch block {
	case "info":
		s.created, s.version = date("created"), fields["version"]
	case "programstatus":
		s.programStart, s.pid = date("program_start"), number("nagios_pid")
		for key, value := range fields {
			name, ok := strings.CutSuffix(key, "_stats")
			if !ok {
				continue
			}
			var last [3]int
			for i, part := range strings.SplitN(value, ",", 3) {
				last[i] = int(parse(part))
			}
			s.recent[name] = last
		}
	case "hoststatus":
		s.hosts.add(fields, s.now)
	case "servicestatus":
		s.services.add(fields, s.now)
	}
}

func (o *objects) add(fields map[string]string, now time.Time) {
	number := func(key string) float64 { return parse(fields[key]) }
	count := func(n *int, key string) {
		if number(key) > 0 {
			*n++
		}
	}
	o.total++
	count(&o.checked, "has_been_checked")
	count(&o.scheduled, "should_be_scheduled")
	count(&o.flapping, "is_flapping")
	count(&o.inDowntime, "scheduled_downtime_depth")
	if state := int(number("current_state")); state >= 0 && state < len(o.states) {
		o.states[state]++
	}
	change := number("percent_state_change")
	o.stateChange.add(change)
	k := &o.active
	if number("check_type") != 0 {
		k = &o.passive
	}
	k.count++
	k.latency.add(number("check_latency"))
	k.execution.add(number("check_execution_time"))
	k.stateChange.add(change)
	ago := now.Sub(time.Unix(int64(number("last_check")), 0)).Truncate(time.Second)
	for i, period := range periods {
		if ago >= 0 && ago <= period {
			k.since[i]++
		}
	}
}

// lasted words a duration as nagiostats does.
func lasted(d time.Duration) string {
	s := max(int64(d/time.Second), 0)
	return fmt.Sprintf("%dd %dh %dm %ds", s/86400, s%86400/3600, s%3600/60, s%60)
}

// Print writes the figures for a person to read. path is the status file.
func (s *Stats) Print(w io.Writer, path string) error {
	out := bufio.NewWriter(w)
	line := func(label, format string, args ...any) {
		fmt.Fprintf(out, "%-40s"+format+"\n", append([]any{label}, args...)...)
	}
	blank := func() { fmt.Fprintln(out) }
	last := func(label string, n [4]int) { line(label, "%d / %d / %d / %d", n[0], n[1], n[2], n[3]) }
	percent := func(label string, v spread) { line(label, "%.3f / %.3f / %.3f %%", v.min, v.max, v.avg) }
	seconds := func(label string, v spread) { line(label, "%.3f / %.3f / %.3f sec", v.min, v.max, v.avg) }
	recent := func(label string, n [3]int) { line(label, "%d / %d / %d", n[0], n[1], n[2]) }

	fmt.Fprintln(out, "CURRENT STATUS DATA")
	fmt.Fprintln(out, strings.Repeat("-", 54))
	line("Status File:", "%s", path)
	line("Status File Age:", "%s", lasted(s.now.Sub(s.created)))
	line("Status File Version:", "%s", s.version)
	blank()
	line("Program Running Time:", "%s", lasted(s.now.Sub(s.programStart)))
	line("Nagios PID:", "%d", s.pid)
	blank()
	v := &s.services
	line("Total Services:", "%d", v.total)
	line("Services Checked:", "%d", v.checked)
	line("Services Scheduled:", "%d", v.scheduled)
	line("Services Actively Checked:", "%d", v.active.count)
	line("Services Passively Checked:", "%d", v.passive.count)
	percent("Total Service State Change:", v.stateChange)
	seconds("Active Service Latency:", v.active.latency)
	seconds("Active Service Execution Time:", v.active.execution)
	percent("Active Service State Change:", v.active.stateChange)
	last("Active Services Last 1/5/15/60 min:", v.active.since)
	seconds("Passive Service Latency:", v.passive.latency)
	percent("Passive Service State Change:", v.passive.stateChange)
	last("Passive Services Last 1/5/15/60 min:", v.passive.since)
	last("Services Ok/Warn/Unk/Crit:", [4]int{v.states[0], v.states[1], v.states[3], v.states[2]})
	line("Services Flapping:", "%d", v.flapping)
	line("Services In Downtime:", "%d", v.inDowntime)
	blank()
	h := &s.hosts
	line("Total Hosts:", "%d", h.total)
	line("Hosts Checked:", "%d", h.checked)
	line("Hosts Scheduled:", "%d", h.scheduled)
	line("Hosts Actively Checked:", "%d", h.active.count)
	line("Host Passively Checked:", "%d", h.passive.count)
	percent("Total Host State Change:", h.stateChange)
	seconds("Active Host Latency:", h.active.latency)
	seconds("Active Host Execution Time:", h.active.execution)
	percent("Active Host State Change:", h.active.stateChange)
	last("Active Hosts Last 1/5/15/60 min:", h.active.since)
	seconds("Passive Host Latency:", h.passive.latency)
	percent("Passive Host State Change:", h.passive.stateChange)
	last("Passive Hosts Last 1/5/15/60 min:", h.passive.since)
	recent("Hosts Up/Down/Unreach:", [3]int(h.states[:3]))
	line("Hosts Flapping:", "%d", h.flapping)
	line("Hosts In Downtime:", "%d", h.inDowntime)
	blank()
	recent("Active Host Checks Last 1/5/15 min:", s.active("host"))
	recent("   Scheduled:", s.recent["active_scheduled_host_check"])
	recent("   On-demand:", s.recent["active_ondemand_host_check"])
	recent("   Parallel:", s.recent["parallel_host_check"])
	recent("   Serial:", s.recent["serial_host_check"])
	recent("   Cached:", s.recent["cached_host_check"])
	recent("Passive Host Checks Last 1/5/15 min:", s.recent["passive_host_check"])
	recent("Active Service Checks Last 1/5/15 min:", s.active("service"))
	recent("   Scheduled:", s.recent["active_scheduled_service_check"])
	recent("   On-demand:", s.recent["active_ondemand_service_check"])
	recent("   Cached:", s.recent["cached_service_check"])
	recent("Passive Service Checks Last 1/5/15 min:", s.recent["passive_service_check"])
	blank()
	recent("External Commands Last 1/5/15 min:", s.recent["external_command"])
	blank()
	blank()
	return out.Flush()
}

// active returns how many active checks were run: those answered from a cache do not count.
func (s *Stats) active(object string) [3]int {
	n := s.recent["active_scheduled_"+object+"_check"]
	for i, more := range s.recent["active_ondemand_"+object+"_check"] {
		n[i] += more
	}
	return n
}

// MRTG writes the variables asked for, each followed by delimiter. An unknown one is written as
// it is, which nagiostats does too.
func (s *Stats) MRTG(w io.Writer, variables []string, delimiter string) error {
	values := s.variables()
	out := bufio.NewWriter(w)
	for _, name := range variables {
		value, ok := values[name]
		if !ok {
			value = name
		}
		fmt.Fprint(out, value, delimiter)
	}
	if delimiter != "\n" {
		fmt.Fprintln(out)
	}
	return out.Flush()
}

func (s *Stats) variables() map[string]string {
	out := make(map[string]string, 160)
	set := func(name string, value any) { out[name] = fmt.Sprint(value) }
	running, age := s.now.Sub(s.programStart), s.now.Sub(s.created)
	set("PROGRUNTIME", lasted(running))
	set("PROGRUNTIMETT", int64(running/time.Second))
	set("STATUSFILEAGE", lasted(age))
	set("STATUSFILEAGETT", int64(age/time.Second))
	set("NAGIOSVERSION", s.version)
	set("NAGIOSPID", s.pid)
	set("NAGIOSVERPID", fmt.Sprintf("Nagios %s (pid=%d)", s.version, s.pid))

	spreadOf := func(name string, v spread, scale float64) {
		set("MIN"+name, int(v.min*scale))
		set("MAX"+name, int(v.max*scale))
		set("AVG"+name, int(v.avg*scale))
	}
	recent := func(name string, n [3]int) {
		for i, minutes := range []string{"1M", "5M", "15M"} {
			set(name+minutes, n[i])
		}
	}
	for _, each := range []struct {
		short, object string
		*objects
	}{{"HST", "host", &s.hosts}, {"SVC", "service", &s.services}} {
		o, checks := each.short, each.short+"CHECKS"
		spreadOf(o+"PSC", each.stateChange, 1)
		for name, k := range map[string]*kind{"ACT": &each.active, "PSV": &each.passive} {
			spreadOf(name+o+"LAT", k.latency, 1000)
			spreadOf(name+o+"PSC", k.stateChange, 1)
			for i, minutes := range []string{"1M", "5M", "15M", "60M"} {
				set("NUM"+o+name+"CHK"+minutes, k.since[i])
			}
		}
		spreadOf("ACT"+o+"EXT", each.active.execution, 1000)
		set("NUM"+o+"CHECKED", each.checked)
		set("NUM"+o+"SCHEDULED", each.scheduled)
		set("NUM"+o+"FLAPPING", each.flapping)
		set("NUM"+o+"DOWNTIME", each.inDowntime)
		recent("NUMACT"+checks, s.active(each.object))
		recent("NUMOACT"+checks, s.recent["active_ondemand_"+each.object+"_check"])
		recent("NUMSACT"+checks, s.recent["active_scheduled_"+each.object+"_check"])
		recent("NUMCACHED"+checks, s.recent["cached_"+each.object+"_check"])
		recent("NUMPSV"+checks, s.recent["passive_"+each.object+"_check"])
	}
	recent("NUMPARHSTCHECKS", s.recent["parallel_host_check"])
	recent("NUMSERHSTCHECKS", s.recent["serial_host_check"])
	recent("NUMEXTCMDS", s.recent["external_command"])

	h, v := s.hosts.states, s.services.states
	set("NUMHOSTS", s.hosts.total)
	set("NUMHSTUP", h[0])
	set("NUMHSTDOWN", h[1])
	set("NUMHSTUNR", h[2])
	set("NUMHSTPROB", h[1]+h[2])
	set("NUMSERVICES", s.services.total)
	set("NUMSVCOK", v[0])
	set("NUMSVCWARN", v[1])
	set("NUMSVCCRIT", v[2])
	set("NUMSVCUNKN", v[3])
	set("NUMSVCPROB", v[1]+v[2]+v[3])
	return out
}
