// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"math"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

const (
	// BurnRateStatusOK indicates error-budget consumption is below alert thresholds.
	BurnRateStatusOK = "ok"
	// BurnRateStatusSlowBurn indicates sustained warning-level burn (6h & 24h >= 6.0x).
	BurnRateStatusSlowBurn = "slow_burn"
	// BurnRateStatusFastBurn indicates sustained critical-level burn (1h & 6h >= 14.4x).
	BurnRateStatusFastBurn = "fast_burn"
	// BurnRateStatusExhausted indicates the SLA window's error budget is depleted.
	BurnRateStatusExhausted = "exhausted"

	// FastBurnRateThreshold is the Google SRE Workbook Chapter 5 critical
	// multi-window (1h & 6h) burn-rate threshold (2% of a 30d budget in 1h).
	FastBurnRateThreshold = 14.4

	// SlowBurnRateThreshold is the Google SRE Workbook Chapter 5 warning
	// multi-window (6h & 24h) burn-rate threshold (5% of a 30d budget in 6h).
	SlowBurnRateThreshold = 6.0

	// MaxExhaustionForecastHours caps exhaustion ETA forecasts at 365 days;
	// slower burn rates omit hours_to_exhaustion and estimated_exhaustion_at.
	MaxExhaustionForecastHours = 365 * 24.0

	// LiveBurnRateWindowTolerance is the maximum age of a report window's end
	// timestamp relative to now for live burn-rate calculation.
	LiveBurnRateWindowTolerance = 5 * time.Minute
)

// BurnRateSummary captures multi-window SLO burn rates (1h, 6h, 24h) and
// an error-budget exhaustion forecast following Google SRE Workbook Chapter 5.
//
// Exhaustion forecast semantics:
//   - When the error budget is already exhausted (Status == "exhausted"),
//     HoursToExhaustion is 0 and EstimatedExhaustionAt is nil.
//   - When budget remains and the effective burn rate (6h, falling back to
//     24h then 1h) is positive and exhausts within 365 days (8760h), both
//     HoursToExhaustion and EstimatedExhaustionAt are populated. When the SLA
//     target declares a TimePeriod, budget consumption advances strictly across
//     active in-period spans so EstimatedExhaustionAt always lands inside an
//     active span and HoursToExhaustion matches the wall-clock horizon to it.
//   - Otherwise (zero burn or exhaustion beyond 365 days), both pointers are nil.
type BurnRateSummary struct {
	Status                  string     `json:"status"`
	BurnRate1h              float64    `json:"burn_rate_1h"`
	BurnRate6h              float64    `json:"burn_rate_6h"`
	BurnRate24h             float64    `json:"burn_rate_24h"`
	Avail1hPct              float64    `json:"avail_1h_pct"`
	Avail6hPct              float64    `json:"avail_6h_pct"`
	Avail24hPct             float64    `json:"avail_24h_pct"`
	ErrorBudgetTotalSec     float64    `json:"error_budget_total_sec"`
	ErrorBudgetRemainingSec float64    `json:"error_budget_remaining_sec"`
	ErrorBudgetConsumedPct  float64    `json:"error_budget_consumed_pct"`
	HoursToExhaustion       *float64   `json:"hours_to_exhaustion,omitempty"`
	EstimatedExhaustionAt   *time.Time `json:"estimated_exhaustion_at,omitempty"`
}

// WindowMeasurement holds known and unplanned-downtime seconds for a single
// burn-rate sub-window (1h, 6h, or 24h).
type WindowMeasurement struct {
	KnownSeconds             float64
	UnplannedDowntimeSeconds float64
}

// BurnWindowMeasurements holds the 1h, 6h, and 24h sub-window measurements
// for one object ending at a reference timestamp.
type BurnWindowMeasurements struct {
	W1h  WindowMeasurement
	W6h  WindowMeasurement
	W24h WindowMeasurement
}

// IsLiveBurnRateWindow reports whether p includes now or ended within
// LiveBurnRateWindowTolerance of now, so live multi-window burn-rate metrics
// are meaningful rather than stale historical data.
func IsLiveBurnRateWindow(p Period, now time.Time) bool {
	if !p.To.After(p.From) {
		return false
	}
	nowUTC := now.UTC()
	fromUTC := p.From.UTC()
	toUTC := p.To.UTC()
	if !nowUTC.Before(fromUTC) && !nowUTC.After(toUTC) {
		return true
	}
	return nowUTC.After(toUTC) && nowUTC.Sub(toUTC) <= LiveBurnRateWindowTolerance
}

// BurnRateReferenceTime returns the reference end timestamp for 1h/6h/24h
// burn-rate sub-windows when p is live relative to now, or (zero, false) for
// historical or future windows. When p extends past now, the reference end is
// clamped to now so future unelapsed time is never measured.
func BurnRateReferenceTime(p Period, now time.Time) (time.Time, bool) {
	if !IsLiveBurnRateWindow(p, now) {
		return time.Time{}, false
	}
	ref := p.To.UTC()
	if nowUTC := now.UTC(); ref.After(nowUTC) {
		ref = nowUTC
	}
	return ref, true
}

// BurnRateHistoryPeriod returns the single raw-history read period needed to
// measure both seg and the full trailing 24h burn-rate window [refEnd-24h, refEnd)
// in ONE history query without ever prorating persisted daily rollups.
// When refEnd is zero, seg is returned unchanged (normalized to UTC).
func BurnRateHistoryPeriod(seg Period, refEnd time.Time) Period {
	out := Period{From: seg.From.UTC(), To: seg.To.UTC()}
	if refEnd.IsZero() {
		return out
	}
	endUTC := refEnd.UTC()
	lookback := endUTC.Add(-24 * time.Hour)
	if lookback.Before(out.From) {
		out.From = lookback
	}
	if endUTC.After(out.To) {
		out.To = endUTC
	}
	return out
}

// ComputeBurnRate computes a Google SRE Workbook Chapter 5 BurnRateSummary from
// an object's SLA target percentage, overall SLA window known/unplanned seconds,
// and its 1h/6h/24h sub-window measurements ending at now (assuming 24x7).
//
// All floating-point values are sanitized so NaN and Inf can never be returned.
func ComputeBurnRate(
	targetPct float64,
	windowKnownSec float64,
	windowUnplannedSec float64,
	windows BurnWindowMeasurements,
	now time.Time,
) BurnRateSummary {
	return ComputeBurnRateInPeriod(targetPct, windowKnownSec, windowUnplannedSec, windows, nil, "", now)
}

// ComputeBurnRateInPeriod computes a Google SRE Workbook Chapter 5 BurnRateSummary
// and projects error-budget exhaustion strictly across active TimePeriod spans
// when tpEval != nil and tpName != "".
func ComputeBurnRateInPeriod(
	targetPct float64,
	windowKnownSec float64,
	windowUnplannedSec float64,
	windows BurnWindowMeasurements,
	tpEval *timeperiod.Evaluator,
	tpName string,
	now time.Time,
) BurnRateSummary {
	targetPct = sanitizeFloat(targetPct)
	known := max(0, sanitizeFloat(windowKnownSec))
	unplanned := max(0, sanitizeFloat(windowUnplannedSec))
	if known > 0 && unplanned > known {
		unplanned = known
	}

	var allowedErrorRatio float64
	if targetPct > 0 && targetPct < 100 {
		allowedErrorRatio = (100.0 - targetPct) / 100.0
	}

	avail1h, err1h, br1h := windowStats(windows.W1h, allowedErrorRatio)
	avail6h, err6h, br6h := windowStats(windows.W6h, allowedErrorRatio)
	avail24h, err24h, br24h := windowStats(windows.W24h, allowedErrorRatio)

	if targetPct <= 0 {
		return BurnRateSummary{
			Status:      BurnRateStatusOK,
			Avail1hPct:  avail1h,
			Avail6hPct:  avail6h,
			Avail24hPct: avail24h,
		}
	}

	budgetTotal := known * allowedErrorRatio
	rawRemaining := budgetTotal - unplanned
	remainingClamped := max(0, rawRemaining)

	var (
		consumedPct float64
		exhausted   bool
	)
	if targetPct >= 100 {
		exhausted = unplanned > 0
		if exhausted {
			consumedPct = 100
		}
	} else if budgetTotal > 0 {
		consumedPct = percent(unplanned, budgetTotal)
		exhausted = rawRemaining <= 0
	}

	status := BurnRateStatusOK
	switch {
	case exhausted:
		status = BurnRateStatusExhausted
	case br1h >= FastBurnRateThreshold && br6h >= FastBurnRateThreshold:
		status = BurnRateStatusFastBurn
	case br6h >= SlowBurnRateThreshold && br24h >= SlowBurnRateThreshold:
		status = BurnRateStatusSlowBurn
	}

	var (
		hoursToExhaustion     *float64
		estimatedExhaustionAt *time.Time
	)
	if exhausted {
		zero := 0.0
		hoursToExhaustion = &zero
	} else if rawRemaining > 0 && allowedErrorRatio > 0 {
		effectiveErrRate := 0.0
		switch {
		case err6h > 0:
			effectiveErrRate = err6h
		case err24h > 0:
			effectiveErrRate = err24h
		case err1h > 0:
			effectiveErrRate = err1h
		}
		if effectiveErrRate > 0 {
			activeSecs := rawRemaining / effectiveErrRate
			maxHorizonSecs := MaxExhaustionForecastHours * 3600.0
			if !math.IsNaN(activeSecs) && !math.IsInf(activeSecs, 0) && activeSecs > 0 && activeSecs <= maxHorizonSecs {
				activeDur := time.Duration(math.Round(activeSecs)) * time.Second
				if activeDur <= 0 {
					activeDur = time.Second
				}
				nowUTC := now.UTC()
				horizon := nowUTC.Add(time.Duration(MaxExhaustionForecastHours) * time.Hour)
				if eta, ok := advanceInTimePeriod(tpEval, tpName, nowUTC, activeDur, horizon); ok {
					wallHours := eta.Sub(nowUTC).Hours()
					if !math.IsNaN(wallHours) && !math.IsInf(wallHours, 0) && wallHours > 0 && wallHours <= MaxExhaustionForecastHours {
						h := roundClean(wallHours)
						hoursToExhaustion = &h
						estimatedExhaustionAt = &eta
					}
				}
			}
		}
	}

	return BurnRateSummary{
		Status:                  status,
		BurnRate1h:              br1h,
		BurnRate6h:              br6h,
		BurnRate24h:             br24h,
		Avail1hPct:              avail1h,
		Avail6hPct:              avail6h,
		Avail24hPct:             avail24h,
		ErrorBudgetTotalSec:     roundClean(budgetTotal),
		ErrorBudgetRemainingSec: roundClean(remainingClamped),
		ErrorBudgetConsumedPct:  roundClean(consumedPct),
		HoursToExhaustion:       hoursToExhaustion,
		EstimatedExhaustionAt:   estimatedExhaustionAt,
	}
}

// advanceInTimePeriod advances from start by activeDur counting ONLY active
// in-period time of tpName in tpEval, stopping if wall-clock horizon is exceeded.
// Returns (eta, true) when activeDur is fully consumed at or before horizon.
func advanceInTimePeriod(
	tpEval *timeperiod.Evaluator,
	tpName string,
	start time.Time,
	activeDur time.Duration,
	horizon time.Time,
) (time.Time, bool) {
	startUTC := start.UTC()
	horizonUTC := horizon.UTC()
	if activeDur <= 0 {
		return startUTC, true
	}
	if tpEval == nil || tpName == "" {
		eta := startUTC.Add(activeDur)
		if eta.After(horizonUTC) {
			return time.Time{}, false
		}
		return eta, true
	}
	remaining := activeDur
	at := startUTC
	for remaining > 0 && at.Before(horizonUTC) {
		if !tpEval.IsActive(tpName, at) {
			next, found := tpEval.NextValidTime(tpName, at)
			if !found || !next.After(at) || !next.Before(horizonUTC) {
				return time.Time{}, false
			}
			at = next.UTC()
			continue
		}
		maxStep := min(horizonUTC.Sub(at), remaining)
		end := tpEval.ActiveUntil(tpName, at, maxStep).UTC()
		if !end.After(at) {
			return time.Time{}, false
		}
		span := end.Sub(at)
		if span >= remaining {
			return at.Add(remaining), true
		}
		remaining -= span
		at = end
	}
	return time.Time{}, false
}

// ComputeBurnRateFromHistory computes a BurnRateSummary directly from already-loaded
// state transitions, prior state, and downtimes ending at now with zero I/O.
//
// transitions should be ordered oldest first (matching EachStateChange). Optional
// within periods restrict measurement to an SLA time period (nil means 24x7).
func ComputeBurnRateFromHistory(
	obj Object,
	targetPct float64,
	windowKnownSec float64,
	windowUnplannedSec float64,
	includeSoft bool,
	presentState string,
	presentSince *time.Time,
	prior *domain.StateHistoryEntry,
	transitions []domain.StateHistoryEntry,
	downtimes []domain.Downtime,
	within []Period,
	now time.Time,
) BurnRateSummary {
	nowUTC := now.UTC()
	meter := NewBurnWindowMeterWithCap(nowUTC, includeSoft, 1)
	if within != nil {
		meter.WithinPeriods(within)
	}
	meter.Track(obj, presentState, presentSince, downtimes)
	if prior != nil {
		meter.Observe(prior)
	}
	for i := range transitions {
		meter.Observe(&transitions[i])
	}
	windows := meter.Report()[obj]
	return ComputeBurnRate(targetPct, windowKnownSec, windowUnplannedSec, windows, nowUTC)
}

type burnState uint8

const (
	burnStateUnknown burnState = iota
	burnStateOK
	burnStateUnhealthy
)

func classifyBurnState(objType domain.ObjectType, raw string) burnState {
	s := normalizeState(raw)
	if s == "" {
		return burnStateUnknown
	}
	if objType == domain.ObjectHost {
		if s == "UP" {
			return burnStateOK
		}
		return burnStateUnhealthy
	}
	if s == "OK" {
		return burnStateOK
	}
	return burnStateUnhealthy
}

type burnTimeline struct {
	obj         Object
	since       time.Time
	presentFrom time.Time
	downtimes   []interval // sorted and disjoint, clipped to [start24h, refEnd)
	w24         WindowMeasurement
	w6          WindowMeasurement
	w1          WindowMeasurement
	state       burnState
	present     burnState
	observed    bool
}

// BurnWindowMeter measures 1h, 6h, and 24h sub-window availability ending at
// refEnd in a single pass per object alongside a primary Meter, incurring zero
// extra store queries and storing all 3 sub-window accumulators in one compact
// contiguous timeline slice.
type BurnWindowMeter struct {
	start24h    time.Time
	start6h     time.Time
	start1h     time.Time
	refEnd      time.Time
	includeSoft bool
	within      []interval // nil for 24x7, else sorted and disjoint clipped to [start24h, refEnd)
	timelines   []burnTimeline
	index       map[Object]int
}

// NewBurnWindowMeter constructs a compact single-pass multi-window burn-rate
// meter measuring exact 1h, 6h, and 24h sub-windows ending at refEnd.
func NewBurnWindowMeter(refEnd time.Time, includeSoft bool) *BurnWindowMeter {
	return NewBurnWindowMeterWithCap(refEnd, includeSoft, 0)
}

// NewBurnWindowMeterWithCap constructs a BurnWindowMeter pre-sized for capacity
// objects to avoid slice/map growth allocations during large batch scans.
func NewBurnWindowMeterWithCap(refEnd time.Time, includeSoft bool, capacity int) *BurnWindowMeter {
	endUTC := refEnd.UTC()
	var timelines []burnTimeline
	var index map[Object]int
	if capacity > 0 {
		timelines = make([]burnTimeline, 0, capacity)
		index = make(map[Object]int, capacity)
	} else {
		index = make(map[Object]int)
	}
	return &BurnWindowMeter{
		start24h:    endUTC.Add(-24 * time.Hour),
		start6h:     endUTC.Add(-6 * time.Hour),
		start1h:     endUTC.Add(-time.Hour),
		refEnd:      endUTC,
		includeSoft: includeSoft,
		timelines:   timelines,
		index:       index,
	}
}

// RefEnd returns the reference end timestamp of this burn-rate meter, or zero
// when b is nil.
func (b *BurnWindowMeter) RefEnd() time.Time {
	if b == nil {
		return time.Time{}
	}
	return b.refEnd
}

// Within restricts all burn-rate sub-windows to an SLA time period.
func (b *BurnWindowMeter) Within(tpEval *timeperiod.Evaluator, tpName string) {
	if b == nil || tpEval == nil || tpName == "" {
		return
	}
	b.WithinPeriods(Parts(tpEval, tpName, Period{From: b.start24h, To: b.refEnd}))
}

// WithinPeriods restricts all burn-rate sub-windows to precomputed active periods.
func (b *BurnWindowMeter) WithinPeriods(parts []Period) {
	if b == nil {
		return
	}
	win := Period{From: b.start24h, To: b.refEnd}
	clipped := make([]interval, 0, len(parts))
	for _, p := range parts {
		if iv, ok := (interval{p.From.UTC(), p.To.UTC()}).clip(win); ok {
			clipped = append(clipped, iv)
		}
	}
	b.within = append([]interval{}, mergeIntervals(clipped)...) // never nil when WithinPeriods is called
}

// Track registers an object and its current state + downtimes on the single-pass meter.
func (b *BurnWindowMeter) Track(o Object, state string, since *time.Time, downtimes []domain.Downtime) {
	if b == nil {
		return
	}
	tl := burnTimeline{
		obj:   o,
		since: b.start24h,
	}
	if since != nil {
		tl.present = classifyBurnState(o.Type, state)
		tl.presentFrom = since.UTC()
	}
	if len(downtimes) > 0 {
		win24h := Period{From: b.start24h, To: b.refEnd}
		for i := range downtimes {
			ef := inEffect(&downtimes[i])
			if ef.start.IsZero() {
				continue
			}
			ef.start = ef.start.UTC()
			ef.end = ef.end.UTC()
			if iv, ok := ef.clip(win24h); ok {
				tl.downtimes = append(tl.downtimes, iv)
			}
		}
		if len(tl.downtimes) > 1 {
			tl.downtimes = mergeIntervals(tl.downtimes)
		}
	}
	if idx, exists := b.index[o]; exists {
		b.timelines[idx] = tl
		return
	}
	b.index[o] = len(b.timelines)
	b.timelines = append(b.timelines, tl)
}

// Observe feeds a state transition (or prior state at or before start24h) into
// the single-pass meter, updating all 3 burn windows in one pass.
func (b *BurnWindowMeter) Observe(e *domain.StateHistoryEntry) {
	if b == nil || e == nil {
		return
	}
	if e.StateType != domain.StateHard && !b.includeSoft {
		return
	}
	idx, ok := b.index[objectOf(e)]
	if !ok {
		return
	}
	at := e.OccurredAt.UTC()
	if !at.Before(b.refEnd) {
		return
	}
	t := &b.timelines[idx]
	st := classifyBurnState(t.obj.Type, e.State)
	t.observed = true
	if !at.After(b.start24h) {
		t.state = st
		return
	}
	b.advance(t, at)
	t.state = st
}

// Report finalizes all tracked timelines through refEnd and returns exact
// 1h, 6h, and 24h sub-window measurements per object.
func (b *BurnWindowMeter) Report() map[Object]BurnWindowMeasurements {
	if b == nil || len(b.timelines) == 0 {
		return nil
	}
	out := make(map[Object]BurnWindowMeasurements, len(b.timelines))
	for i := range b.timelines {
		t := &b.timelines[i]
		if !t.observed && t.present != burnStateUnknown && t.presentFrom.Before(b.refEnd) {
			b.advance(t, t.presentFrom)
			t.state = t.present
		}
		b.advance(t, b.refEnd)
		out[t.obj] = BurnWindowMeasurements{
			W1h:  t.w1,
			W6h:  t.w6,
			W24h: t.w24,
		}
	}
	return out
}

func (b *BurnWindowMeter) advance(t *burnTimeline, at time.Time) {
	if !at.After(t.since) {
		return
	}
	seg := interval{t.since, at}
	t.since = at
	if t.state == burnStateUnknown {
		return
	}
	if b.within == nil {
		b.accumulate(t, seg)
		return
	}
	first, _ := slices.BinarySearchFunc(b.within, seg.start, func(iv interval, start time.Time) int {
		return iv.end.Compare(start)
	})
	for _, part := range b.within[first:] {
		if !part.start.Before(seg.end) {
			break
		}
		if common, ok := part.clip(Period{From: seg.start, To: seg.end}); ok {
			b.accumulate(t, common)
		}
	}
}

// accumulate splits seg (contained within [start24h, refEnd]) at start6h and
// start1h so all 3 window accumulators are updated in a single pass with at most
// one downtime-overlap scan per disjoint piece.
func (b *BurnWindowMeter) accumulate(t *burnTimeline, seg interval) {
	cur := seg.start
	if cur.Before(b.start6h) {
		end := seg.end
		if end.After(b.start6h) {
			end = b.start6h
		}
		b.addSlice(t, interval{cur, end}, false, false)
		cur = end
	}
	if cur.Before(seg.end) && cur.Before(b.start1h) {
		end := seg.end
		if end.After(b.start1h) {
			end = b.start1h
		}
		b.addSlice(t, interval{cur, end}, true, false)
		cur = end
	}
	if cur.Before(seg.end) {
		b.addSlice(t, interval{cur, seg.end}, true, true)
	}
}

func (b *BurnWindowMeter) addSlice(t *burnTimeline, iv interval, in6h, in1h bool) {
	dur := iv.end.Sub(iv.start).Seconds()
	var unp float64
	if t.state == burnStateUnhealthy {
		unp = dur
		if len(t.downtimes) > 0 {
			unp -= iv.overlap(t.downtimes)
			if unp < 0 {
				unp = 0
			}
		}
	}
	t.w24.KnownSeconds += dur
	t.w24.UnplannedDowntimeSeconds += unp
	if in6h {
		t.w6.KnownSeconds += dur
		t.w6.UnplannedDowntimeSeconds += unp
	}
	if in1h {
		t.w1.KnownSeconds += dur
		t.w1.UnplannedDowntimeSeconds += unp
	}
}

// AttachBurnRates enriches each Compliance item in res with its live
// BurnRateSummary when res's window is live relative to now. Historical windows
// are left untouched with BurnRate == nil. When tpEval is non-nil and an item
// declares a TimePeriod, exhaustion forecasts advance strictly across active
// in-period spans.
func AttachBurnRates(
	res *ComplianceResult,
	measurements map[Object]BurnWindowMeasurements,
	tpEval *timeperiod.Evaluator,
	now time.Time,
) {
	if res == nil || len(res.Items) == 0 || len(measurements) == 0 {
		return
	}
	refEnd, live := BurnRateReferenceTime(Period{From: res.From, To: res.To}, now)
	if !live {
		return
	}
	for i := range res.Items {
		item := &res.Items[i]
		obj := Object{Type: item.ObjectType, HostName: item.HostName, ServiceDesc: item.ServiceDesc}
		windows, ok := measurements[obj]
		if !ok {
			continue
		}
		summary := ComputeBurnRateInPeriod(
			item.TargetPct,
			item.KnownSeconds,
			item.UnplannedDowntimeSeconds,
			windows,
			tpEval,
			item.Period,
			refEnd,
		)
		item.BurnRate = &summary
	}
}

func windowStats(w WindowMeasurement, allowedErrorRatio float64) (availPct, rawErrRatio, burnRate float64) {
	known := sanitizeFloat(w.KnownSeconds)
	unplanned := sanitizeFloat(w.UnplannedDowntimeSeconds)
	if known <= 0 {
		return 100, 0, 0
	}
	if unplanned < 0 {
		unplanned = 0
	}
	if unplanned > known {
		unplanned = known
	}
	rawErrRatio = unplanned / known
	availPct = roundClean((1 - rawErrRatio) * 100)
	if allowedErrorRatio > 0 {
		burnRate = roundClean(rawErrRatio / allowedErrorRatio)
	}
	return availPct, rawErrRatio, burnRate
}

func sanitizeFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func roundClean(v float64) float64 {
	v = sanitizeFloat(v)
	r := math.Round(v*100) / 100
	if r == 0 {
		return 0
	}
	return r
}
