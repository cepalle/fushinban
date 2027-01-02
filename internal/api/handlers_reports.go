// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	defaultReportWindow = 24 * time.Hour
	maxReportWindow     = 366 * 24 * time.Hour
	defaultSummaryLimit = 50
	maxSummaryLimit     = 200
)

// AvailabilityReport is returned by GET /api/v1/reports/availability.
type AvailabilityReport struct {
	From        time.Time          `json:"from"`
	To          time.Time          `json:"to"`
	IncludeSoft bool               `json:"include_soft"`
	Items       []sla.Availability `json:"items"`
}

// AlertSummaryReport is returned by GET /api/v1/reports/summary.
type AlertSummaryReport struct {
	From  time.Time        `json:"from"`
	To    time.Time        `json:"to"`
	Total int              `json:"total"`
	Items []sla.AlertCount `json:"items"`
}

// HistogramReport is returned by GET /api/v1/reports/histogram.
type HistogramReport struct {
	From    time.Time    `json:"from"`
	To      time.Time    `json:"to"`
	Bucket  string       `json:"bucket"`
	Total   int          `json:"total"`
	Buckets []sla.Bucket `json:"buckets"`
}

// parseFlexibleTime accepts RFC3339 timestamps, Unix epoch seconds, or relative durations (e.g. "24h", "7d").
func parseFlexibleTime(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts.UTC(), nil
	}
	if sec, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(sec, 0).UTC(), nil
	}
	if d, err := parseRelativeDuration(s); err == nil {
		return now.Add(-d).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q; expected RFC3339, Unix seconds, or relative duration", s)
}

func (s *Server) parseReportRange(r *http.Request) (sla.Period, error) {
	q := r.URL.Query()
	now := s.nowTime().UTC()
	to, err := parseReportTime(q.Get("to"), now, now)
	if err != nil {
		return sla.Period{}, fmt.Errorf("invalid 'to': %w", err)
	}
	from, err := parseReportTime(q.Get("from"), to, to.Add(-defaultReportWindow))
	if err != nil {
		return sla.Period{}, fmt.Errorf("invalid 'from': %w", err)
	}
	return reportPeriod(from, to, now)
}

func parseReportTime(raw string, relativeTo, byDefault time.Time) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return byDefault, nil
	}
	return parseFlexibleTime(raw, relativeTo)
}

// reportPeriod returns the period between two times, up to now: nothing is known of the future.
func reportPeriod(from, to, now time.Time) (sla.Period, error) {
	if to.After(now) {
		to = now
	}
	if !to.After(from) {
		return sla.Period{}, errors.New("the period must end after it starts")
	}
	if to.Sub(from) > maxReportWindow {
		return sla.Period{}, fmt.Errorf("the period must not exceed %d days", int(maxReportWindow/(24*time.Hour)))
	}
	return sla.Period{From: from, To: to}, nil
}

// reportTarget limits a report to a host, with its services, or to a service.
type reportTarget struct {
	host, service string
}

func (t reportTarget) history(scope *catalog.Scope, p sla.Period) store.HistoryFilter {
	return store.HistoryFilter{
		HostName: t.host, ServiceDesc: t.service,
		AllowedHosts: scope.Hosts(), AllowedServices: scope.Services(),
		From: &p.From, To: &p.To,
	}
}

// measuring tells how to compute an availability.
type measuring struct {
	includeSoft bool
	// ofHosts has the downtimes of a host count for its services too, as Nagios does.
	ofHosts bool
	// hostOnly skips loading services when measuring a host-only SLA target.
	hostOnly bool
	prepare  func(*sla.Meter)     // sets the meter up, unless it is nil
	burn     *sla.BurnWindowMeter // optional live multi-window burn-rate meter
}

// measureAvailability computes the availability of the objects within reach that are monitored at
// present.
func (s *Server) measureAvailability(ctx context.Context, scope *catalog.Scope, target reportTarget, p sla.Period, how measuring) ([]sla.Availability, error) {
	includeSoft := how.includeSoft
	histPeriod := p
	if how.burn != nil {
		histPeriod = sla.BurnRateHistoryPeriod(p, how.burn.RefEnd())
	}
	filter := target.history(scope, histPeriod)
	if !includeSoft {
		filter.StateType = "hard"
	}
	earlier := filter
	earlier.From, earlier.To = nil, nil
	var (
		hosts     []domain.HostStatus
		services  []domain.ServiceStatus
		downtimes []domain.Downtime
		initial   []domain.StateHistoryEntry
	)
	g, gCtx := errgroup.WithContext(ctx)
	if !how.hostOnly {
		svcFilter := store.ServiceFilter{
			HostName:        target.host,
			AllowedHosts:    scope.Hosts(),
			AllowedServices: scope.Services(),
			StatesOnly:      true,
		}
		loadServices := true
		if target.host != "" && target.service != "" {
			if !scope.AllowsService(target.host, target.service) {
				loadServices = false
			} else {
				svcFilter.AllowedHosts = []string{}
				svcFilter.AllowedServices = []domain.ServiceKey{{HostName: target.host, Description: target.service}}
			}
		}
		if loadServices {
			g.Go(func() (err error) {
				services, err = s.stateStore.ListServices(gCtx, svcFilter)
				return err
			})
		}
	}
	if target.service == "" && (target.host == "" || scope.AllowsHost(target.host)) {
		allowed := scope.Hosts()
		if target.host != "" {
			allowed = []string{target.host}
		}
		g.Go(func() (err error) {
			hosts, err = s.stateStore.ListHosts(gCtx, store.HostFilter{AllowedHosts: allowed, StatesOnly: true})
			return err
		})
	}
	g.Go(func() (err error) {
		service := target.service
		if how.ofHosts {
			service = ""
		}
		downtimes, err = s.opStore.ListDowntimesFiltered(gCtx, store.DowntimeFilter{
			HostName:        target.host,
			ServiceDesc:     service,
			ActiveOnly:      false,
			AllowedHosts:    scope.Hosts(),
			AllowedServices: scope.Services(),
		})
		return err
	})
	g.Go(func() (err error) {
		initial, err = s.historyStore.LastStateChanges(gCtx, earlier, histPeriod.From)
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, err
	}

	planned := make(map[sla.Object][]domain.Downtime)
	for _, d := range downtimes {
		o := sla.Object{Type: d.ObjectType, HostName: d.HostName, ServiceDesc: d.ServiceDesc}
		planned[o] = append(planned[o], d)
	}
	meter := sla.NewMeter(p, includeSoft)
	if how.prepare != nil {
		how.prepare(meter)
	}
	for i := range hosts {
		h := &hosts[i]
		o := sla.Object{Type: domain.ObjectHost, HostName: h.Name}
		if includeSoft {
			meter.Track(o, h.State.String(), h.LastStateChange, planned[o])
			how.burn.Track(o, h.State.String(), h.LastStateChange, planned[o])
		} else {
			meter.Track(o, h.LastHardState.String(), h.LastHardStateChange, planned[o])
			how.burn.Track(o, h.LastHardState.String(), h.LastHardStateChange, planned[o])
		}
	}
	for i := range services {
		svc := &services[i]
		if target.service != "" && svc.Description != target.service {
			continue
		}
		o := sla.Object{Type: domain.ObjectService, HostName: svc.HostName, ServiceDesc: svc.Description}
		inDowntime := planned[o]
		if how.ofHosts {
			inDowntime = slices.Concat(inDowntime, planned[sla.Object{Type: domain.ObjectHost, HostName: svc.HostName}])
		}
		if includeSoft {
			meter.Track(o, svc.State.String(), svc.LastStateChange, inDowntime)
			how.burn.Track(o, svc.State.String(), svc.LastStateChange, inDowntime)
		} else {
			meter.Track(o, svc.LastHardState.String(), svc.LastHardStateChange, inDowntime)
			how.burn.Track(o, svc.LastHardState.String(), svc.LastHardStateChange, inDowntime)
		}
	}
	for i := range initial {
		meter.Observe(&initial[i])
		how.burn.Observe(&initial[i])
	}
	if err := s.historyStore.EachStateChange(ctx, filter, func(e *domain.StateHistoryEntry) error {
		meter.Observe(e)
		how.burn.Observe(e)
		return nil
	}); err != nil {
		return nil, err
	}
	return meter.Report(), nil
}

func queryFlag(r *http.Request, name string) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(name)))
	return v == "true" || v == "1"
}

func (s *Server) handleReportAvailability(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil || s.stateStore == nil || s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	period, err := s.parseReportRange(r)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	scope := scopeOf(r)
	target := reportTarget{
		host:    strings.TrimSpace(r.URL.Query().Get("host")),
		service: strings.TrimSpace(r.URL.Query().Get("service")),
	}
	if target.host != "" && target.service != "" && !scope.AllowsService(target.host, target.service) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", errOutOfScope.Error())
		return
	}
	includeSoft := queryFlag(r, "include_soft")
	items, err := s.measureAvailability(r.Context(), scope, target, period, measuring{includeSoft: includeSoft})
	if err != nil {
		s.writeInternalError(w, r, "availability report failed", err)
		return
	}
	writeJSON(w, http.StatusOK, AvailabilityReport{From: period.From, To: period.To, IncludeSoft: includeSoft, Items: items})
}

func (s *Server) handleReportSummary(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	period, err := s.parseReportRange(r)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	limit := defaultSummaryLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, pErr := strconv.Atoi(raw)
		if pErr != nil || parsed < 1 || parsed > maxSummaryLimit {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", fmt.Sprintf("limit must be between 1 and %d", maxSummaryLimit))
			return
		}
		limit = parsed
	}
	alerts := sla.NewAlerts()
	if err := s.historyStore.EachStateChange(r.Context(), reportTarget{}.history(scopeOf(r), period), func(e *domain.StateHistoryEntry) error {
		alerts.Observe(e)
		return nil
	}); err != nil {
		s.writeInternalError(w, r, "alert summary report failed", err)
		return
	}
	writeJSON(w, http.StatusOK, AlertSummaryReport{From: period.From, To: period.To, Total: alerts.Total(), Items: alerts.Top(limit)})
}

func (s *Server) handleReportHistogram(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	period, err := s.parseReportRange(r)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	bucket := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("bucket")))
	var histogram *sla.Histogram
	switch bucket {
	case "", "hour":
		bucket = "hour"
		histogram, err = sla.NewHistogram(period, time.Hour, "2006-01-02 15:00")
	case "day":
		histogram, err = sla.NewHistogram(period, 24*time.Hour, "2006-01-02")
	default:
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "bucket must be 'hour' or 'day'")
		return
	}
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	if err := s.historyStore.EachStateChange(r.Context(), reportTarget{}.history(scopeOf(r), period), func(e *domain.StateHistoryEntry) error {
		histogram.Observe(e)
		return nil
	}); err != nil {
		s.writeInternalError(w, r, "histogram report failed", err)
		return
	}
	writeJSON(w, http.StatusOK, HistogramReport{
		From: period.From, To: period.To, Bucket: bucket, Total: histogram.Total(), Buckets: histogram.Buckets(),
	})
}
