// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"math"
	"sync/atomic"
	"time"
)

const (
	windowSlices      = 60
	latencySubBuckets = 8
	latencyMaxExp     = 20 // covers up to 2^20 ms (~17.4 minutes)
	// 1 exact-zero bin + 8 sub-millisecond bins + 20*8 log-linear bins + 1 overflow bin.
	numLatencyBins   = 1 + latencySubBuckets + latencyMaxExp*latencySubBuckets + 1
	latencyMaxMs     = float64(1 << latencyMaxExp)
	defaultSliceSecs = 1
	fiveMinSliceSecs = 5
)

type latencySlice struct {
	// total packs (epoch << 32 | count) so empty/expired slices are skipped in a single load.
	total atomic.Uint64
	// bins packs (epoch << 32 | count) per histogram bucket so rollover is lock-free and race-free.
	bins [numLatencyBins]atomic.Uint64
}

// LatencyWindow is a bounded, lock-free, zero-allocation sliding-window latency histogram.
// A zero value defaults to a 1-minute window (60 x 1-second slices).
type LatencyWindow struct {
	sliceSec  int64
	lastEpoch atomic.Uint32
	slices    [windowSlices]latencySlice
}

// NewLatencyWindow creates a lock-free sliding latency window of 60 slices of sliceSec seconds each.
// For example, sliceSec=1 yields a 1-minute window and sliceSec=5 yields a 5-minute window.
func NewLatencyWindow(sliceSec int64) *LatencyWindow {
	if sliceSec <= 0 {
		sliceSec = defaultSliceSecs
	}
	return &LatencyWindow{sliceSec: sliceSec}
}

func (w *LatencyWindow) effectiveSliceSec() int64 {
	if w.sliceSec <= 0 {
		return defaultSliceSecs
	}
	return w.sliceSec
}

// Record adds one latency sample in milliseconds at timestamp now with zero heap allocations.
func (w *LatencyWindow) Record(now time.Time, ms float64) {
	if w == nil || now.IsZero() || math.IsNaN(ms) || math.IsInf(ms, 0) {
		return
	}
	if ms < 0 {
		ms = 0
	}
	w.recordAt(now, ms, w.effectiveSliceSec())
}

func (w *LatencyWindow) syncClock(nowEpoch uint32) {
	for {
		prev := w.lastEpoch.Load()
		if nowEpoch == prev {
			return
		}
		if prev == 0 || int32(nowEpoch-prev) > 0 {
			if w.lastEpoch.CompareAndSwap(prev, nowEpoch) {
				return
			}
			continue
		}
		// Backward wall-clock step detected: resync epoch and clear slices strictly ahead
		// of nowEpoch so new samples are recorded immediately instead of dropped until
		// wall-clock catches up.
		if w.lastEpoch.CompareAndSwap(prev, nowEpoch) {
			w.clearFutureSlices(nowEpoch)
			return
		}
	}
}

func (w *LatencyWindow) clearFutureSlices(nowEpoch uint32) {
	for i := range windowSlices {
		sl := &w.slices[i]
		tv := sl.total.Load()
		if tv != 0 && int32(uint32(tv>>32)-nowEpoch) > 0 {
			sl.total.CompareAndSwap(tv, 0)
		}
		for b := range numLatencyBins {
			bv := sl.bins[b].Load()
			if bv != 0 && int32(uint32(bv>>32)-nowEpoch) > 0 {
				sl.bins[b].CompareAndSwap(bv, 0)
			}
		}
	}
}

func (w *LatencyWindow) recordAt(now time.Time, ms float64, sliceSec int64) {
	epoch, idx := windowBucket(now, sliceSec)
	if epoch == 0 {
		return
	}
	w.syncClock(epoch)
	bin := latencyBin(ms)
	sl := &w.slices[idx]
	atomicAddEpoch(&sl.total, epoch, 1)
	atomicAddEpoch(&sl.bins[bin], epoch, 1)
}

// Quantile returns the estimated q-th quantile (q in [0, 1]) in milliseconds across all
// non-expired slices at timestamp now. Returns 0 when no samples are present in the window.
func (w *LatencyWindow) Quantile(now time.Time, q float64) float64 {
	if w == nil || now.IsZero() {
		return 0
	}
	return w.quantileAt(now, q, w.effectiveSliceSec())
}

// P95 returns the 95th percentile latency in milliseconds across the sliding window at now.
func (w *LatencyWindow) P95(now time.Time) float64 {
	return w.Quantile(now, 0.95)
}

// Count returns the total number of samples currently within the sliding window at now.
func (w *LatencyWindow) Count(now time.Time) int64 {
	if w == nil || now.IsZero() {
		return 0
	}
	return w.countAt(now, w.effectiveSliceSec())
}

func (w *LatencyWindow) countAt(now time.Time, sliceSec int64) int64 {
	nowEpoch, _ := windowBucket(now, sliceSec)
	if nowEpoch == 0 {
		return 0
	}
	w.syncClock(nowEpoch)
	var total int64
	for i := range windowSlices {
		v := w.slices[i].total.Load()
		if epochInWindow(nowEpoch, uint32(v>>32)) {
			total += int64(uint32(v))
		}
	}
	return total
}

func (w *LatencyWindow) quantileAt(now time.Time, q float64, sliceSec int64) float64 {
	nowEpoch, _ := windowBucket(now, sliceSec)
	if nowEpoch == 0 {
		return 0
	}
	w.syncClock(nowEpoch)
	if q < 0 {
		q = 0
	} else if q > 1 {
		q = 1
	}

	var merged [numLatencyBins]uint64
	var total uint64
	for i := range windowSlices {
		tv := w.slices[i].total.Load()
		if !epochInWindow(nowEpoch, uint32(tv>>32)) || uint32(tv) == 0 {
			continue
		}
		sl := &w.slices[i]
		for b := range numLatencyBins {
			bv := sl.bins[b].Load()
			if epochInWindow(nowEpoch, uint32(bv>>32)) {
				c := uint64(uint32(bv))
				merged[b] += c
				total += c
			}
		}
	}
	if total == 0 {
		return 0
	}
	rank := q * float64(total)
	var cum uint64
	for b := range numLatencyBins {
		c := merged[b]
		if c == 0 {
			continue
		}
		if float64(cum+c) >= rank {
			lo, hi := latencyBinBounds(b)
			if lo == hi {
				return lo
			}
			frac := (rank - float64(cum)) / float64(c)
			if frac < 0 {
				frac = 0
			} else if frac > 1 {
				frac = 1
			}
			return lo + frac*(hi-lo)
		}
		cum += c
	}
	return latencyMaxMs
}

// DualLatencyWindow tracks both 1-minute (60x1s) and 5-minute (60x5s) sliding latency windows
// with zero hot-path allocations. Its zero value is ready for immediate concurrent use.
type DualLatencyWindow struct {
	w1m LatencyWindow
	w5m LatencyWindow
}

// Record inserts a latency sample in milliseconds into both the 1-minute and 5-minute windows.
func (d *DualLatencyWindow) Record(now time.Time, ms float64) {
	if d == nil || now.IsZero() || math.IsNaN(ms) || math.IsInf(ms, 0) {
		return
	}
	if ms < 0 {
		ms = 0
	}
	d.w1m.recordAt(now, ms, defaultSliceSecs)
	d.w5m.recordAt(now, ms, fiveMinSliceSecs)
}

// P951m returns the 1-minute sliding-window p95 in milliseconds.
func (d *DualLatencyWindow) P951m(now time.Time) float64 {
	if d == nil || now.IsZero() {
		return 0
	}
	return d.w1m.quantileAt(now, 0.95, defaultSliceSecs)
}

// P955m returns the 5-minute sliding-window p95 in milliseconds.
func (d *DualLatencyWindow) P955m(now time.Time) float64 {
	if d == nil || now.IsZero() {
		return 0
	}
	return d.w5m.quantileAt(now, 0.95, fiveMinSliceSecs)
}

// Count1m returns the sample count in the 1-minute window.
func (d *DualLatencyWindow) Count1m(now time.Time) int64 {
	if d == nil || now.IsZero() {
		return 0
	}
	return d.w1m.countAt(now, defaultSliceSecs)
}

// Count5m returns the sample count in the 5-minute window.
func (d *DualLatencyWindow) Count5m(now time.Time) int64 {
	if d == nil || now.IsZero() {
		return 0
	}
	return d.w5m.countAt(now, fiveMinSliceSecs)
}

// CounterWindow is a lock-free 1-minute sliding counter (60 x 1-second slices)
// suitable for tracking rolling rates such as timeouts_1m with zero allocations.
type CounterWindow struct {
	lastEpoch atomic.Uint32
	slices    [windowSlices]atomic.Uint64
}

func (c *CounterWindow) syncClock(nowEpoch uint32) {
	for {
		prev := c.lastEpoch.Load()
		if nowEpoch == prev {
			return
		}
		if prev == 0 || int32(nowEpoch-prev) > 0 {
			if c.lastEpoch.CompareAndSwap(prev, nowEpoch) {
				return
			}
			continue
		}
		if c.lastEpoch.CompareAndSwap(prev, nowEpoch) {
			for i := range windowSlices {
				v := c.slices[i].Load()
				if v != 0 && int32(uint32(v>>32)-nowEpoch) > 0 {
					c.slices[i].CompareAndSwap(v, 0)
				}
			}
			return
		}
	}
}

// Inc increments the sliding 1-minute counter by 1 at timestamp now.
func (c *CounterWindow) Inc(now time.Time) {
	c.Add(now, 1)
}

// Add increments the sliding 1-minute counter by delta at timestamp now.
func (c *CounterWindow) Add(now time.Time, delta uint32) {
	if c == nil || delta == 0 || now.IsZero() {
		return
	}
	epoch, idx := windowBucket(now, defaultSliceSecs)
	if epoch == 0 {
		return
	}
	c.syncClock(epoch)
	atomicAddEpoch(&c.slices[idx], epoch, delta)
}

// Sum returns the total count accumulated across the last 60 seconds ending at now.
func (c *CounterWindow) Sum(now time.Time) int64 {
	if c == nil || now.IsZero() {
		return 0
	}
	nowEpoch, _ := windowBucket(now, defaultSliceSecs)
	if nowEpoch == 0 {
		return 0
	}
	c.syncClock(nowEpoch)
	var sum int64
	for i := range windowSlices {
		v := c.slices[i].Load()
		if epochInWindow(nowEpoch, uint32(v>>32)) {
			sum += int64(uint32(v))
		}
	}
	return sum
}

// WindowStatsSnapshot holds a point-in-time reading from WindowStats.
type WindowStatsSnapshot struct {
	ExecP951mMs    float64
	ExecP955mMs    float64
	LatencyP951mMs float64
	LatencyP955mMs float64
	Timeouts1m     int64
	OverdueChecks  int64
}

// WindowStats bundles lock-free sliding-window telemetry for check execution p95,
// scheduling lag p95, rolling 1-minute timeouts, and current overdue checks.
type WindowStats struct {
	Exec     DualLatencyWindow
	Latency  DualLatencyWindow
	Timeouts CounterWindow
	Overdue  atomic.Int64
}

// Snapshot reads all sliding-window telemetry gauges at timestamp now with zero allocations.
func (s *WindowStats) Snapshot(now time.Time) WindowStatsSnapshot {
	if s == nil {
		return WindowStatsSnapshot{}
	}
	return WindowStatsSnapshot{
		ExecP951mMs:    RoundMillis(s.Exec.P951m(now)),
		ExecP955mMs:    RoundMillis(s.Exec.P955m(now)),
		LatencyP951mMs: RoundMillis(s.Latency.P951m(now)),
		LatencyP955mMs: RoundMillis(s.Latency.P955m(now)),
		Timeouts1m:     s.Timeouts.Sum(now),
		OverdueChecks:  s.Overdue.Load(),
	}
}

// RoundMillis rounds a millisecond telemetry value to 2 decimal places.
func RoundMillis(v float64) float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func windowBucket(now time.Time, sliceSec int64) (epoch uint32, idx int) {
	if now.IsZero() || sliceSec <= 0 {
		return 0, 0
	}
	raw := now.Unix() / sliceSec
	if raw < 0 {
		raw = 0
	}
	epoch = uint32(raw) + 1
	if epoch == 0 {
		// Avoid reserving 0 as a valid epoch even on 32-bit wraparound.
		epoch = 1
	}
	idx = int(raw % windowSlices)
	return epoch, idx
}

func epochInWindow(nowEpoch, cellEpoch uint32) bool {
	if nowEpoch == 0 || cellEpoch == 0 {
		return false
	}
	diff := int32(nowEpoch - cellEpoch)
	return diff >= 0 && diff < windowSlices
}

func atomicAddEpoch(cell *atomic.Uint64, epoch, delta uint32) {
	for {
		old := cell.Load()
		oldEpoch := uint32(old >> 32)
		var next uint64
		switch {
		case oldEpoch == epoch:
			cnt := uint32(old)
			if cnt > math.MaxUint32-delta {
				next = (uint64(epoch) << 32) | math.MaxUint32
			} else {
				next = (uint64(epoch) << 32) | uint64(cnt+delta)
			}
		case oldEpoch == 0 || int32(epoch-oldEpoch) > 0:
			next = (uint64(epoch) << 32) | uint64(delta)
		default:
			// Out-of-order timestamp older than this slot's active epoch; drop cleanly.
			return
		}
		if cell.CompareAndSwap(old, next) {
			return
		}
	}
}

func latencyBin(ms float64) int {
	if ms <= 0 {
		return 0
	}
	if ms < 1 {
		sub := int(ms * latencySubBuckets)
		if sub >= latencySubBuckets {
			sub = latencySubBuckets - 1
		}
		return 1 + sub
	}
	if ms >= latencyMaxMs {
		return numLatencyBins - 1
	}
	mantissa, exp := math.Frexp(ms)
	e := exp - 1
	if e < 0 {
		return 1 + latencySubBuckets - 1
	}
	if e >= latencyMaxExp {
		return numLatencyBins - 1
	}
	sub := int((mantissa - 0.5) * 2 * latencySubBuckets)
	if sub < 0 {
		sub = 0
	} else if sub >= latencySubBuckets {
		sub = latencySubBuckets - 1
	}
	return 1 + latencySubBuckets + e*latencySubBuckets + sub
}

func latencyBinBounds(bin int) (lo, hi float64) {
	if bin <= 0 {
		return 0, 0
	}
	if bin <= latencySubBuckets {
		sub := bin - 1
		return float64(sub) / latencySubBuckets, float64(sub+1) / latencySubBuckets
	}
	if bin >= numLatencyBins-1 {
		return latencyMaxMs, latencyMaxMs
	}
	off := bin - 1 - latencySubBuckets
	e := off / latencySubBuckets
	sub := off % latencySubBuckets
	base := math.Ldexp(1, e)
	step := base / latencySubBuckets
	lo = base + float64(sub)*step
	hi = base + float64(sub+1)*step
	return lo, hi
}
