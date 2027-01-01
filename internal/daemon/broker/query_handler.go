// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/queryhandler"
	"github.com/cepalle/fushinban/internal/store"
)

const coreHelp = "Query handler for manipulating nagios core.\n" +
	"Available commands:\n" +
	"  loadctl           Print information about current load control settings\n" +
	"  squeuestats       scheduling queue statistics\n" +
	"  programstatus     what the Broker is, and how much it did\n" +
	"  sinfo             name, version and age of the Broker\n" +
	"  stats             hosts, services and events\n"

// NewQueryHandler returns the Query Handler of Nagios for this Broker. workers are the programs
// that may register to run checks, nil when there is no Poller here to give them any.
func NewQueryHandler(d *Daemon, workers *queryhandler.Workers) *queryhandler.Server {
	wproc := workers.Handler(d.describePollers)
	if workers == nil {
		serve := wproc.Serve
		wproc.Serve = func(ctx context.Context, c *queryhandler.Conn, query string) int {
			if strings.HasPrefix(query, "register") {
				d.logger.Warn("a worker must register with a poller, on its own query socket")
				return http.StatusNotFound
			}
			return serve(ctx, c, query)
		}
	}
	return queryhandler.New(
		queryhandler.Handler{Name: "core", Description: "Nagios Core control and info", Serve: d.queryCore},
		queryhandler.Handler{Name: "nerd", Description: "Nagios Event Radio Dispatcher - Subscriber Service", Serve: d.queryNerd},
		wproc,
	)
}

func (d *Daemon) queryCore(ctx context.Context, c *queryhandler.Conn, query string) int {
	verb, options, _ := strings.Cut(query, " ")
	if options != "" {
		if verb == "loadctl" { // a Poller limits its own load
			return http.StatusForbidden
		}
		return http.StatusNotFound
	}
	switch verb {
	case "", "help":
		return c.Reply(coreHelp)
	case "loadctl":
		running := int64(0)
		for _, p := range d.pollers(ctx) {
			running += p.Stats.ChecksInFlight
		}
		return c.Reply(fmt.Sprintf("jobs_max=0;jobs_min=0;jobs_running=%d;jobs_limit=0;load=0.00;"+
			"backoff_limit=0.00;backoff_change=0;rampup_limit=0.00;rampup_change=0;nproc_limit=0;nofile_limit=0;options=0;changes=0;", running))
	case "squeuestats":
		return d.queryQueue(ctx, c)
	case "programstatus":
		info := d.Info()
		return c.Reply(fmt.Sprintf(
			"active=%s;healthy=%s;name=%s;realm=%s;version=%s;config_hash=%s;started_at=%d;broks_processed=%d;errors=%d",
			domain.BoolValue(info.Active), domain.BoolValue(info.Healthy), info.Name, info.Realm, info.Version,
			info.ConfigHash, info.StartedAt.UTC().Unix(), info.Stats.BroksProcessed, info.Stats.Errors))
	case "sinfo":
		info := d.Info()
		return c.Reply(fmt.Sprintf("name=%s;role=broker;version=%s;active=%s;uptime_sec=%d",
			info.Name, info.Version, domain.BoolValue(info.Active), int64(time.Since(info.StartedAt).Seconds())))
	case "stats":
		var hosts, services int
		if d.store != nil {
			if ov, err := d.store.GetOverview(ctx); err == nil {
				hosts, services = ov.TotalHosts, ov.TotalServices
			}
		}
		return c.Reply(fmt.Sprintf("hosts=%d;services=%d;broks_processed=%d;dead_lettered=%d;unknown_broks=%d;ingest_lag_ms=%.1f",
			hosts, services, d.processed.Load(), d.deadLettered.Load(), d.unknownBroks.Load(), d.IngestLag().Seconds()*1000))
	}
	return http.StatusNotFound
}

// queryQueue counts what is to come. Nagios also plans its own chores there: they are none here.
func (d *Daemon) queryQueue(ctx context.Context, c *queryhandler.Conn) int {
	if d.store == nil {
		return http.StatusServiceUnavailable
	}
	counts := map[string]int{}
	if qs, ok := d.store.(store.ScheduleQueueStatsStore); ok {
		stats, err := qs.GetScheduleQueueStats(ctx)
		if err != nil {
			return http.StatusInternalServerError
		}
		counts["HOST_CHECK"] = stats.HostChecks
		counts["SERVICE_CHECK"] = stats.ServiceChecks
		counts["SCHEDULED_DOWNTIME_START"] = stats.ScheduledDowntimeStart
		counts["SCHEDULED_DOWNTIME_END"] = stats.ScheduledDowntimeEnd
	} else {
		hosts, err := d.store.ListHosts(ctx, store.HostFilter{OmitLongOutput: true})
		if err != nil {
			return http.StatusInternalServerError
		}
		for i := range hosts {
			if hosts[i].ActiveChecksEnabled && hosts[i].NextCheck != nil {
				counts["HOST_CHECK"]++
			}
		}
		services, err := d.store.ListServices(ctx, store.ServiceFilter{OmitLongOutput: true})
		if err != nil {
			return http.StatusInternalServerError
		}
		for i := range services {
			if services[i].ActiveChecksEnabled && services[i].NextCheck != nil {
				counts["SERVICE_CHECK"]++
			}
		}
		downtimes, err := d.store.ListDowntimes(ctx, "", "", true)
		if err != nil {
			return http.StatusInternalServerError
		}
		now := time.Now()
		for i := range downtimes {
			switch dt := &downtimes[i]; {
			case dt.StartTime.After(now):
				counts["SCHEDULED_DOWNTIME_START"]++
			case dt.EndTime.After(now):
				counts["SCHEDULED_DOWNTIME_END"]++
			}
		}
	}
	var out strings.Builder
	total := 0
	for _, event := range []string{
		"SERVICE_CHECK", "COMMAND_CHECK", "LOG_ROTATION", "PROGRAM_SHUTDOWN", "PROGRAM_RESTART", "CHECK_REAPER",
		"ORPHAN_CHECK", "RETENTION_SAVE", "STATUS_SAVE", "SCHEDULED_DOWNTIME", "SFRESHNESS_CHECK", "EXPIRE_DOWNTIME",
		"HOST_CHECK", "HFRESHNESS_CHECK", "RESCHEDULE_CHECKS", "EXPIRE_COMMENT", "CHECK_PROGRAM_UPDATE",
		"SCHEDULED_DOWNTIME_START", "SCHEDULED_DOWNTIME_END", "SLEEP", "USER_FUNCTION",
	} {
		fmt.Fprintf(&out, "%s=%d;", event, counts[event])
		total += counts[event]
	}
	fmt.Fprintf(&out, "SQUEUE_ENTRIES=%d", total)
	return c.Reply(out.String())
}

func (d *Daemon) pollers(ctx context.Context) []domain.DaemonInfo {
	topo, err := d.GetTopology(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			d.logger.Warn("the query handler does not know the pollers", "err", err)
		}
		return nil
	}
	var out []domain.DaemonInfo
	for _, info := range topo.Daemons {
		if info.Role == domain.RolePoller {
			out = append(out, info)
		}
	}
	return out
}

// describePollers presents each Poller as a worker of Nagios.
func (d *Daemon) describePollers(ctx context.Context) string {
	var out strings.Builder
	for _, p := range d.pollers(ctx) {
		fmt.Fprintf(&out, "name=%s;pid=0;jobs_running=%d;jobs_started=%d\n", p.Name, p.Stats.ChecksInFlight, p.Stats.ChecksExecuted)
	}
	return out.String()
}
