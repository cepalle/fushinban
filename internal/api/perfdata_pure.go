// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

const (
	maxPerfdataBatchTargets = 16
	defaultPerfdataMaxPts   = 200
	maxPerfdataMaxPts       = 1000
)

type perfdataBatchTarget struct {
	Host    string `json:"host"`
	Service string `json:"service,omitempty"`
	Metric  string `json:"metric,omitempty"`
	Label   string `json:"label,omitempty"`
}

type perfdataBatchSeries struct {
	Host    string                 `json:"host"`
	Service string                 `json:"service,omitempty"`
	Metric  string                 `json:"metric"`
	Label   string                 `json:"label"`
	Points  []domain.PerfdataPoint `json:"points"`
}

type perfdataBatchRequest struct {
	From    string                `json:"from"`
	To      string                `json:"to"`
	Points  int                   `json:"points"`
	Targets []perfdataBatchTarget `json:"targets"`
}

type preparedPerfdataBatch struct {
	From      time.Time
	To        time.Time
	MaxPoints int
	Targets   []perfdataBatchTarget
}

// parsePerfdataTimeRange resolves optional RFC3339 'to' and RFC3339/relative 'from'
// bounds against now, defaulting to [now-1h, now].
func parsePerfdataTimeRange(rawFrom, rawTo string, now time.Time) (from, to time.Time, code, detail string) {
	to = now.UTC()
	from = to.Add(-1 * time.Hour)
	if v := strings.TrimSpace(rawTo); v != "" {
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return time.Time{}, time.Time{}, "invalid_input", "invalid 'to' timestamp; expected RFC3339 format"
		}
		to = parsed.UTC()
		from = to.Add(-1 * time.Hour)
	}
	if v := strings.TrimSpace(rawFrom); v != "" {
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			from = parsed.UTC()
		} else if d, errD := parseRelativeDuration(v); errD == nil {
			from = to.Add(-d)
		} else {
			return time.Time{}, time.Time{}, "invalid_input", "invalid 'from' timestamp; expected RFC3339 or relative duration"
		}
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, "invalid_time_range", "'to' must not be before 'from'"
	}
	return from, to, "", ""
}

// preparePerfdataBatch validates batch targets, time bounds, max points, and contact scope.
func preparePerfdataBatch(req perfdataBatchRequest, scope *catalog.Scope, now time.Time) (preparedPerfdataBatch, int, string, string) {
	if len(req.Targets) == 0 || len(req.Targets) > maxPerfdataBatchTargets {
		return preparedPerfdataBatch{}, statusBadRequest, "invalid_input", "targets must contain between 1 and 16 entries"
	}
	from, to, code, detail := parsePerfdataTimeRange(req.From, req.To, now)
	if code != "" {
		return preparedPerfdataBatch{}, statusBadRequest, code, detail
	}
	maxPts := req.Points
	if maxPts < 0 || maxPts > maxPerfdataMaxPts {
		return preparedPerfdataBatch{}, statusBadRequest, "invalid_input", "points must be between 0 and 1000"
	}
	if maxPts == 0 {
		maxPts = defaultPerfdataMaxPts
	}
	targets := make([]perfdataBatchTarget, len(req.Targets))
	for i, raw := range req.Targets {
		t := perfdataBatchTarget{
			Host:    strings.TrimSpace(raw.Host),
			Service: strings.TrimSpace(raw.Service),
			Metric:  strings.TrimSpace(raw.Metric),
			Label:   strings.TrimSpace(raw.Label),
		}
		if t.Host == "" {
			return preparedPerfdataBatch{}, statusBadRequest, "invalid_input", "each target must specify host"
		}
		if !scope.Allows(domain.ObjectHost, t.Host, t.Service) {
			return preparedPerfdataBatch{}, statusForbidden, "forbidden", "target is outside your contact scope"
		}
		targets[i] = t
	}
	return preparedPerfdataBatch{
		From:      from,
		To:        to,
		MaxPoints: maxPts,
		Targets:   targets,
	}, 0, "", ""
}

// formatPerfdataSeriesLabel produces a human-readable legend label for one batch series.
func formatPerfdataSeriesLabel(t perfdataBatchTarget, resolvedMetric string) string {
	if label := strings.TrimSpace(t.Label); label != "" {
		return label
	}
	label := t.Host
	if t.Service != "" {
		label = t.Host + " / " + t.Service
	}
	if resolvedMetric != "" {
		label += " (" + resolvedMetric + ")"
	}
	return label
}
