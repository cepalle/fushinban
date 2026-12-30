// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	defaultReportWindow = 24 * time.Hour
	maxReportWindow     = 366 * 24 * time.Hour
	maxReportRows       = 50_000
	defaultSummaryLimit = 50
	maxSummaryLimit     = 200
)

// AvailabilityEntry summarizes SLA/uptime percentages for a single host or service.
type AvailabilityEntry struct {
	ObjectType            domain.ObjectType  `json:"object_type"`
	HostName              string             `json:"host_name"`
	ServiceDesc           string             `json:"service_desc,omitempty"`
	TotalSeconds          float64            `json:"total_seconds"`
	StateSeconds          map[string]float64 `json:"state_seconds"`
	StatePercent          map[string]float64 `json:"state_percent"`
	ScheduledDowntimeSecs float64            `json:"scheduled_downtime_seconds"`
	ScheduledDowntimePct  float64            `json:"scheduled_downtime_percent"`
	IndeterminateSecs     float64            `json:"indeterminate_seconds"`
	IndeterminatePct      float64            `json:"indeterminate_percent"`
	AvailabilityPct       float64            `json:"availability_percent"`
	Transitions           int                `json:"transitions"`
}

// AvailabilityReport is returned by GET /api/v1/reports/availability.
type AvailabilityReport struct {
	From        time.Time           `json:"from"`
	To          time.Time           `json:"to"`
	IncludeSoft bool                `json:"include_soft"`
	Items       []AvailabilityEntry `json:"items"`
}

// AlertSummaryEntry aggregates alert counts for a single host or service.
type AlertSummaryEntry struct {
	ObjectType  domain.ObjectType `json:"object_type"`
	HostName    string            `json:"host_name"`
	ServiceDesc string            `json:"service_desc,omitempty"`
	TotalAlerts int               `json:"total_alerts"`
	HardAlerts  int               `json:"hard_alerts"`
	SoftAlerts  int               `json:"soft_alerts"`
	Counts      map[string]int    `json:"counts"`
	LastAlertAt *time.Time        `json:"last_alert_at,omitempty"`
}

// AlertSummaryReport is returned by GET /api/v1/reports/summary.
type AlertSummaryReport struct {
	From  time.Time           `json:"from"`
	To    time.Time           `json:"to"`
	Total int                 `json:"total"`
	Items []AlertSummaryEntry `json:"items"`
}

// HistogramBucket counts state transitions per bucket window.
type HistogramBucket struct {
	Timestamp time.Time      `json:"timestamp"`
	Label     string         `json:"label"`
	Total     int            `json:"total"`
	Counts    map[string]int `json:"counts"`
}

// HistogramReport is returned by GET /api/v1/reports/histogram.
type HistogramReport struct {
	From    time.Time         `json:"from"`
	To      time.Time         `json:"to"`
	Bucket  string            `json:"bucket"`
	Total   int               `json:"total"`
	Buckets []HistogramBucket `json:"buckets"`
}

type timeInterval struct {
	start time.Time
	end   time.Time
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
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

func parseReportRange(r *http.Request) (from, to time.Time, err error) {
	q := r.URL.Query()
	now := time.Now().UTC()
	to = now
	if rawTo := strings.TrimSpace(q.Get("to")); rawTo != "" {
		to, err = parseFlexibleTime(rawTo, now)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid 'to': %w", err)
		}
	} else if rawEnd := strings.TrimSpace(q.Get("endtime")); rawEnd != "" {
		to, err = parseFlexibleTime(rawEnd, now)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid 'endtime': %w", err)
		}
	}

	from = to.Add(-defaultReportWindow)
	if rawFrom := strings.TrimSpace(q.Get("from")); rawFrom != "" {
		from, err = parseFlexibleTime(rawFrom, to)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid 'from': %w", err)
		}
	} else if rawStart := strings.TrimSpace(q.Get("starttime")); rawStart != "" {
		from, err = parseFlexibleTime(rawStart, to)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid 'starttime': %w", err)
		}
	}

	if !to.After(from) {
		return time.Time{}, time.Time{}, errors.New("'to' must be after 'from'")
	}
	if to.Sub(from) > maxReportWindow {
		return time.Time{}, time.Time{}, fmt.Errorf("time range must not exceed %d days", int(maxReportWindow/(24*time.Hour)))
	}
	return from, to, nil
}

func mergeIntervals(in []timeInterval) []timeInterval {
	if len(in) <= 1 {
		return in
	}
	sorted := make([]timeInterval, len(in))
	copy(sorted, in)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].start.Before(sorted[j].start)
	})
	out := []timeInterval{sorted[0]}
	for _, iv := range sorted[1:] {
		last := &out[len(out)-1]
		if !iv.start.After(last.end) {
			if iv.end.After(last.end) {
				last.end = iv.end
			}
		} else {
			out = append(out, iv)
		}
	}
	return out
}

func downtimeOverlapSeconds(segStart, segEnd time.Time, merged []timeInterval) float64 {
	var total float64
	for _, iv := range merged {
		if !iv.end.After(segStart) {
			continue
		}
		if !iv.start.Before(segEnd) {
			break
		}
		s := segStart
		if iv.start.After(s) {
			s = iv.start
		}
		e := segEnd
		if iv.end.Before(e) {
			e = iv.end
		}
		if e.After(s) {
			total += e.Sub(s).Seconds()
		}
	}
	return total
}

func computeObjectAvailability(
	objType domain.ObjectType,
	hostName, serviceDesc string,
	from, to time.Time,
	entries []domain.StateHistoryEntry,
	downtimes []domain.Downtime,
	includeSoft bool,
	fallbackState string,
) AvailabilityEntry {
	stateNames := []string{"OK", "WARNING", "CRITICAL", "UNKNOWN"}
	okState := "OK"
	if objType == domain.ObjectHost {
		stateNames = []string{"UP", "DOWN", "UNREACHABLE"}
		okState = "UP"
	}
	stateSecs := make(map[string]float64, len(stateNames))
	for _, st := range stateNames {
		stateSecs[st] = 0
	}

	var dtIntervals []timeInterval
	for _, dt := range downtimes {
		if dt.Cancelled {
			continue
		}
		s := dt.StartTime.UTC()
		e := dt.EndTime.UTC()
		if !e.After(from) || !s.Before(to) {
			continue
		}
		if s.Before(from) {
			s = from
		}
		if e.After(to) {
			e = to
		}
		if e.After(s) {
			dtIntervals = append(dtIntervals, timeInterval{start: s, end: e})
		}
	}
	mergedDT := mergeIntervals(dtIntervals)

	// Filter & sort history chronologically.
	filtered := make([]domain.StateHistoryEntry, 0, len(entries))
	for _, e := range entries {
		if !includeSoft && e.StateType != domain.StateHard {
			continue
		}
		filtered = append(filtered, e)
	}
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].OccurredAt.Before(filtered[j].OccurredAt)
	})

	totalSecs := to.Sub(from).Seconds()
	var (
		dtSecs            float64
		indeterminateSecs float64
		cursor            = from
		currentState      string
		transitions       int
	)

	// Determine initial state from latest entry <= from if present.
	inWindow := make([]domain.StateHistoryEntry, 0, len(filtered))
	for _, e := range filtered {
		t := e.OccurredAt.UTC()
		if !t.After(from) {
			currentState = strings.ToUpper(strings.TrimSpace(e.State))
			continue
		}
		if !t.Before(to) {
			continue
		}
		inWindow = append(inWindow, e)
	}
	if currentState == "" && len(inWindow) == 0 && fallbackState != "" {
		upper := strings.ToUpper(strings.TrimSpace(fallbackState))
		if upper != "PENDING" {
			currentState = upper
		}
	}

	accumulate := func(segStart, segEnd time.Time, state string) {
		if !segEnd.After(segStart) {
			return
		}
		dur := segEnd.Sub(segStart).Seconds()
		if state == "" || state == "PENDING" {
			indeterminateSecs += dur
			return
		}
		overlap := downtimeOverlapSeconds(segStart, segEnd, mergedDT)
		if overlap > dur {
			overlap = dur
		}
		dtSecs += overlap
		active := dur - overlap
		if active > 0 {
			stateSecs[state] += active
		}
	}

	for _, e := range inWindow {
		t := e.OccurredAt.UTC()
		accumulate(cursor, t, currentState)
		currentState = strings.ToUpper(strings.TrimSpace(e.State))
		cursor = t
		transitions++
	}
	accumulate(cursor, to, currentState)

	statePct := make(map[string]float64, len(stateSecs))
	for st, sec := range stateSecs {
		stateSecs[st] = round2(sec)
		if totalSecs > 0 {
			statePct[st] = round2((sec / totalSecs) * 100)
		}
	}
	dtPct := 0.0
	indPct := 0.0
	availPct := 0.0
	if totalSecs > 0 {
		dtPct = round2((dtSecs / totalSecs) * 100)
		indPct = round2((indeterminateSecs / totalSecs) * 100)
		knownSecs := totalSecs - indeterminateSecs
		if knownSecs > 0 {
			availPct = round2(((stateSecs[okState] + dtSecs) / knownSecs) * 100)
			if availPct > 100 {
				availPct = 100
			}
		}
	}

	return AvailabilityEntry{
		ObjectType:            objType,
		HostName:              hostName,
		ServiceDesc:           serviceDesc,
		TotalSeconds:          round2(totalSecs),
		StateSeconds:          stateSecs,
		StatePercent:          statePct,
		ScheduledDowntimeSecs: round2(dtSecs),
		ScheduledDowntimePct:  dtPct,
		IndeterminateSecs:     round2(indeterminateSecs),
		IndeterminatePct:      indPct,
		AvailabilityPct:       availPct,
		Transitions:           transitions,
	}
}

func (s *Server) computeAvailabilityReport(
	ctx context.Context,
	from, to time.Time,
	hostFilter, serviceFilter string,
	includeSoft bool,
	scope *contactScope,
) (AvailabilityReport, error) {
	report := AvailabilityReport{
		From:        from,
		To:          to,
		IncludeSoft: includeSoft,
		Items:       []AvailabilityEntry{},
	}

	// Load history prior to `to` (using `from` for the window plus fetching baseline state?
	// Fetching with To=&to and filtering client-side keeps initial state accurate on small/medium stores
	// while respecting hard row caps).
	toCopy := to
	histEntries, err := s.historyStore.ListStateHistory(ctx, store.HistoryFilter{
		HostName:    hostFilter,
		ServiceDesc: serviceFilter,
		To:          &toCopy,
		Limit:       maxReportRows,
	})
	if err != nil {
		return report, err
	}

	type objKey struct {
		objType     domain.ObjectType
		hostName    string
		serviceDesc string
	}
	histByObj := make(map[objKey][]domain.StateHistoryEntry)
	for _, e := range histEntries {
		if scope != nil && !scope.allowsTarget(e.ObjectType, e.HostName, e.ServiceDesc) {
			continue
		}
		k := objKey{objType: e.ObjectType, hostName: e.HostName, serviceDesc: e.ServiceDesc}
		histByObj[k] = append(histByObj[k], e)
	}

	fallbackByObj := make(map[objKey]string)
	if hostFilter == "" || serviceFilter == "" {
		hf := store.HostFilter{OmitLongOutput: true}
		if hostFilter != "" {
			hf.AllowedHosts = []string{hostFilter}
			if scope != nil && !scope.allowsHost(hostFilter) {
				hf.AllowedHosts = []string{}
			}
		} else if scope != nil {
			hf.AllowedHosts = scope.AllowedHosts
		}
		if hosts, hErr := s.stateStore.ListHosts(ctx, hf); hErr == nil {
			for _, h := range hosts {
				k := objKey{objType: domain.ObjectHost, hostName: h.Name}
				fallbackByObj[k] = h.State.String()
				if _, ok := histByObj[k]; !ok && serviceFilter == "" {
					histByObj[k] = nil
				}
			}
		}
	}
	sf := store.ServiceFilter{HostName: hostFilter, OmitLongOutput: true}
	if scope != nil {
		sf.AllowedHosts = []string{}
		sf.AllowedServices = scope.AllowedServices
	}
	if svcs, sErr := s.stateStore.ListServices(ctx, sf); sErr == nil {
		for _, svc := range svcs {
			if serviceFilter != "" && svc.Description != serviceFilter {
				continue
			}
			k := objKey{objType: domain.ObjectService, hostName: svc.HostName, serviceDesc: svc.Description}
			fallbackByObj[k] = svc.State.String()
			if _, ok := histByObj[k]; !ok {
				histByObj[k] = nil
			}
		}
	}

	allDT, err := s.opStore.ListDowntimes(ctx, hostFilter, serviceFilter, false)
	if err != nil {
		return report, err
	}
	dtByObj := make(map[objKey][]domain.Downtime)
	for _, dt := range allDT {
		k := objKey{objType: dt.ObjectType, hostName: dt.HostName, serviceDesc: dt.ServiceDesc}
		dtByObj[k] = append(dtByObj[k], dt)
	}

	keys := make([]objKey, 0, len(histByObj))
	for k := range histByObj {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].objType != keys[j].objType {
			return keys[i].objType < keys[j].objType
		}
		if keys[i].hostName != keys[j].hostName {
			return keys[i].hostName < keys[j].hostName
		}
		return keys[i].serviceDesc < keys[j].serviceDesc
	})

	for _, k := range keys {
		entry := computeObjectAvailability(
			k.objType,
			k.hostName,
			k.serviceDesc,
			from,
			to,
			histByObj[k],
			dtByObj[k],
			includeSoft,
			fallbackByObj[k],
		)
		report.Items = append(report.Items, entry)
	}
	return report, nil
}

func (s *Server) handleReportAvailability(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil || s.stateStore == nil || s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	from, to, err := parseReportRange(r)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	hostFilter := strings.TrimSpace(q.Get("host"))
	serviceFilter := strings.TrimSpace(q.Get("service"))
	if scope != nil && hostFilter != "" && !scope.allowsTarget(domain.ObjectHost, hostFilter, serviceFilter) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target is outside your contact scope")
		return
	}
	includeSoft := q.Get("include_soft") == "true" || q.Get("include_soft") == "1"

	report, err := s.computeAvailabilityReport(r.Context(), from, to, hostFilter, serviceFilter, includeSoft, scope)
	if err != nil {
		s.writeInternalError(w, r, "availability report failed", err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleReportSummary(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	from, to, err := parseReportRange(r)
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
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}

	entries, err := s.historyStore.ListStateHistory(r.Context(), store.HistoryFilter{
		From:  &from,
		To:    &to,
		Limit: maxReportRows,
	})
	if err != nil {
		s.writeInternalError(w, r, "alert summary report failed", err)
		return
	}

	type sumKey struct {
		objType     domain.ObjectType
		hostName    string
		serviceDesc string
	}
	agg := make(map[sumKey]*AlertSummaryEntry)
	totalAlerts := 0
	for _, e := range entries {
		if scope != nil && !scope.allowsTarget(e.ObjectType, e.HostName, e.ServiceDesc) {
			continue
		}
		st := strings.ToUpper(strings.TrimSpace(e.State))
		if st == "" || st == "OK" || st == "UP" || st == "PENDING" {
			continue
		}
		k := sumKey{objType: e.ObjectType, hostName: e.HostName, serviceDesc: e.ServiceDesc}
		row, exists := agg[k]
		if !exists {
			row = &AlertSummaryEntry{
				ObjectType:  e.ObjectType,
				HostName:    e.HostName,
				ServiceDesc: e.ServiceDesc,
				Counts:      make(map[string]int),
			}
			agg[k] = row
		}
		row.TotalAlerts++
		totalAlerts++
		if e.StateType == domain.StateHard {
			row.HardAlerts++
		} else {
			row.SoftAlerts++
		}
		row.Counts[st]++
		t := e.OccurredAt.UTC()
		if row.LastAlertAt == nil || t.After(*row.LastAlertAt) {
			row.LastAlertAt = &t
		}
	}

	items := make([]AlertSummaryEntry, 0, len(agg))
	for _, row := range agg {
		items = append(items, *row)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].TotalAlerts != items[j].TotalAlerts {
			return items[i].TotalAlerts > items[j].TotalAlerts
		}
		if items[i].HostName != items[j].HostName {
			return items[i].HostName < items[j].HostName
		}
		return items[i].ServiceDesc < items[j].ServiceDesc
	})
	if len(items) > limit {
		items = items[:limit]
	}

	writeJSON(w, http.StatusOK, AlertSummaryReport{
		From:  from,
		To:    to,
		Total: totalAlerts,
		Items: items,
	})
}

func (s *Server) handleReportHistogram(w http.ResponseWriter, r *http.Request) {
	if s.historyStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	from, to, err := parseReportRange(r)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_time_range", err.Error())
		return
	}
	bucket := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("bucket")))
	if bucket == "" {
		bucket = "hour"
	}
	var step time.Duration
	var truncate func(time.Time) time.Time
	var labelFmt string
	switch bucket {
	case "hour":
		step = time.Hour
		truncate = func(t time.Time) time.Time { return t.UTC().Truncate(time.Hour) }
		labelFmt = "2006-01-02 15:00"
	case "day":
		step = 24 * time.Hour
		truncate = func(t time.Time) time.Time {
			u := t.UTC()
			return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		}
		labelFmt = "2006-01-02"
	default:
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "bucket must be 'hour' or 'day'")
		return
	}

	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}

	entries, err := s.historyStore.ListStateHistory(r.Context(), store.HistoryFilter{
		From:  &from,
		To:    &to,
		Limit: maxReportRows,
	})
	if err != nil {
		s.writeInternalError(w, r, "histogram report failed", err)
		return
	}

	bucketMap := make(map[time.Time]*HistogramBucket)
	for cur := truncate(from); !cur.After(truncate(to)); cur = cur.Add(step) {
		if len(bucketMap) >= 744 { // cap at 31 days * 24 hours
			break
		}
		bucketMap[cur] = &HistogramBucket{
			Timestamp: cur,
			Label:     cur.Format(labelFmt),
			Counts:    make(map[string]int),
		}
	}

	total := 0
	for _, e := range entries {
		if scope != nil && !scope.allowsTarget(e.ObjectType, e.HostName, e.ServiceDesc) {
			continue
		}
		st := strings.ToUpper(strings.TrimSpace(e.State))
		if st == "" || st == "PENDING" {
			continue
		}
		bt := truncate(e.OccurredAt)
		b, exists := bucketMap[bt]
		if !exists {
			b = &HistogramBucket{
				Timestamp: bt,
				Label:     bt.Format(labelFmt),
				Counts:    make(map[string]int),
			}
			bucketMap[bt] = b
		}
		b.Counts[st]++
		b.Total++
		total++
	}

	buckets := make([]HistogramBucket, 0, len(bucketMap))
	for _, b := range bucketMap {
		buckets = append(buckets, *b)
	}
	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].Timestamp.Before(buckets[j].Timestamp)
	})

	writeJSON(w, http.StatusOK, HistogramReport{
		From:    from,
		To:      to,
		Bucket:  bucket,
		Total:   total,
		Buckets: buckets,
	})
}

// --- Global REST Downtimes / Comments / Acknowledgements ---

func (s *Server) handleListDowntimes(w http.ResponseWriter, r *http.Request) {
	if s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))
	svc := strings.TrimSpace(q.Get("service"))
	activeOnly := q.Get("active") == "true" || q.Get("active") == "1"

	items, err := s.opStore.ListDowntimes(r.Context(), host, svc, activeOnly)
	if err != nil {
		s.writeInternalError(w, r, "list downtimes failed", err)
		return
	}
	if scope != nil {
		filtered := make([]domain.Downtime, 0, len(items))
		for _, dt := range items {
			if scope.allowsTarget(dt.ObjectType, dt.HostName, dt.ServiceDesc) {
				filtered = append(filtered, dt)
			}
		}
		items = filtered
	}
	items = redactDowntimesForRole(items, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}

func (s *Server) handleListComments(w http.ResponseWriter, r *http.Request) {
	if s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))
	svc := strings.TrimSpace(q.Get("service"))

	items, err := s.opStore.ListComments(r.Context(), host, svc)
	if err != nil {
		s.writeInternalError(w, r, "list comments failed", err)
		return
	}
	if scope != nil {
		filtered := make([]domain.Comment, 0, len(items))
		for _, c := range items {
			if scope.allowsTarget(c.ObjectType, c.HostName, c.ServiceDesc) {
				filtered = append(filtered, c)
			}
		}
		items = filtered
	}
	items = redactCommentsForRole(items, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}

func (s *Server) handleListAcknowledgements(w http.ResponseWriter, r *http.Request) {
	if s.opStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))
	svc := strings.TrimSpace(q.Get("service"))
	activeOnly := true
	if raw := strings.ToLower(strings.TrimSpace(q.Get("active"))); raw == "false" || raw == "0" {
		activeOnly = false
	}

	items, err := s.opStore.ListAcknowledgements(r.Context(), host, svc, activeOnly)
	if err != nil {
		s.writeInternalError(w, r, "list acknowledgements failed", err)
		return
	}
	if scope != nil {
		filtered := make([]domain.Acknowledgement, 0, len(items))
		for _, a := range items {
			if scope.allowsTarget(a.ObjectType, a.HostName, a.ServiceDesc) {
				filtered = append(filtered, a)
			}
		}
		items = filtered
	}
	items = redactAcknowledgementsForRole(items, currentRole(r))
	writeJSON(w, http.StatusOK, nonNilSlice(items))
}
