// SPDX-License-Identifier: AGPL-3.0-or-later

package sla

import (
	"cmp"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// ComplianceStatus reports whether an object met, is approaching, or breached its SLA target.
type ComplianceStatus string

const (
	ComplianceMet      ComplianceStatus = "met"
	ComplianceWarning  ComplianceStatus = "warning"
	ComplianceBreached ComplianceStatus = "breached"
)

// Target defines an availability SLA objective for a host or service.
type Target struct {
	ObjectType    domain.ObjectType `json:"object_type"`
	HostName      string            `json:"host_name"`
	ServiceDesc   string            `json:"service_desc,omitempty"`
	TargetPct     float64           `json:"target_pct"`
	WarningMargin float64           `json:"warning_margin_pct"`
	Window        string            `json:"window,omitempty"`
	Period        string            `json:"period,omitempty"`
	BurnRateAlert bool              `json:"burn_rate_alert,omitempty"`
}

// Compliance evaluates one monitored object's availability against an SLA target.
type Compliance struct {
	ObjectType                  domain.ObjectType `json:"object_type"`
	HostName                    string            `json:"host_name"`
	ServiceDesc                 string            `json:"service_desc,omitempty"`
	Status                      ComplianceStatus  `json:"status"`
	TargetPct                   float64           `json:"target_pct"`
	WarningThresholdPct         float64           `json:"warning_threshold_pct"`
	ActualPct                   float64           `json:"actual_pct"`
	MarginPct                   float64           `json:"margin_pct"`
	TotalSeconds                float64           `json:"total_seconds"`
	KnownSeconds                float64           `json:"known_seconds"`
	UnplannedDowntimeSeconds    float64           `json:"unplanned_downtime_seconds"`
	ErrorBudgetSeconds          float64           `json:"error_budget_seconds"`
	DowntimeBudgetRemainingSecs float64           `json:"downtime_budget_remaining_seconds"`
	ScheduledDowntimeSeconds    float64           `json:"scheduled_downtime_seconds"`
	IndeterminateSeconds        float64           `json:"indeterminate_seconds"`
	Transitions                 int               `json:"transitions"`
	Window                      string            `json:"window,omitempty"`
	Period                      string            `json:"period,omitempty"`
	Configured                  bool              `json:"configured"`
	BurnRate                    *BurnRateSummary  `json:"burn_rate,omitempty"`
}

// ComplianceSummary aggregates counts across evaluated SLA compliance items.
type ComplianceSummary struct {
	Total    int `json:"total"`
	Met      int `json:"met"`
	Warning  int `json:"warning"`
	Breached int `json:"breached"`
}

// ComplianceAlert represents a warning or breach alert generated from an SLA evaluation.
type ComplianceAlert struct {
	Severity    string            `json:"severity"` // "critical" | "warning"
	ObjectType  domain.ObjectType `json:"object_type"`
	HostName    string            `json:"host_name"`
	ServiceDesc string            `json:"service_desc,omitempty"`
	TargetPct   float64           `json:"target_pct"`
	ActualPct   float64           `json:"actual_pct"`
	MarginPct   float64           `json:"margin_pct"`
	Message     string            `json:"message"`
}

// ComplianceResult holds evaluated items, alerts, and summary counts.
type ComplianceResult struct {
	From    time.Time         `json:"from"`
	To      time.Time         `json:"to"`
	Summary ComplianceSummary `json:"summary"`
	Items   []Compliance      `json:"items"`
	Alerts  []ComplianceAlert `json:"alerts"`
}

// DefaultWarningMarginPct is used when an SLA target specifies no warning margin.
const DefaultWarningMarginPct = 0.5

// EvaluateCompliance compares measured availability items against configured per-object targets
// or a fallback default target percentage. Items without a target (when defaultTargetPct <= 0)
// are omitted. Results are sorted with breaches first, then warnings, then lowest margin.
func EvaluateCompliance(
	period Period,
	measured []Availability,
	targets map[Object]Target,
	defaultTargetPct float64,
	defaultWarningMarginPct float64,
) ComplianceResult {
	res := ComplianceResult{
		From:   period.From,
		To:     period.To,
		Items:  make([]Compliance, 0, len(measured)),
		Alerts: make([]ComplianceAlert, 0),
	}
	if defaultWarningMarginPct < 0 {
		defaultWarningMarginPct = 0
	}

	for _, a := range measured {
		key := Object{Type: a.ObjectType, HostName: a.HostName, ServiceDesc: a.ServiceDesc}
		tgt, configured := targets[key]
		targetPct := tgt.TargetPct
		marginCfg := tgt.WarningMargin
		window := tgt.Window
		if !configured || targetPct <= 0 {
			if defaultTargetPct <= 0 {
				continue
			}
			configured = false
			targetPct = defaultTargetPct
			marginCfg = defaultWarningMarginPct
			if marginCfg <= 0 {
				marginCfg = DefaultWarningMarginPct
			}
		} else if marginCfg <= 0 {
			marginCfg = defaultWarningMarginPct
			if marginCfg <= 0 {
				marginCfg = DefaultWarningMarginPct
			}
		}
		if targetPct > 100 {
			targetPct = 100
		}
		warningThreshold := min(100, targetPct+marginCfg)

		known := max(0, a.TotalSeconds-a.IndeterminateSecs)
		okState := stateNames(a.ObjectType)[0]
		availableSecs := min(known, a.StateSeconds[okState]+a.ScheduledDowntimeSecs)
		unplanned := max(0, known-availableSecs)
		budget := known * (1 - targetPct/100.0)
		remaining := budget - unplanned

		actualPct := a.AvailabilityPct
		if known == 0 {
			actualPct = 100
		}
		marginPct := round(actualPct - targetPct)

		status := ComplianceMet
		switch {
		case known > 0 && actualPct < targetPct:
			status = ComplianceBreached
		case known > 0 && actualPct < warningThreshold:
			status = ComplianceWarning
		}

		item := Compliance{
			ObjectType:                  a.ObjectType,
			HostName:                    a.HostName,
			ServiceDesc:                 a.ServiceDesc,
			Status:                      status,
			TargetPct:                   round(targetPct),
			WarningThresholdPct:         round(warningThreshold),
			ActualPct:                   round(actualPct),
			MarginPct:                   marginPct,
			TotalSeconds:                round(a.TotalSeconds),
			KnownSeconds:                round(known),
			UnplannedDowntimeSeconds:    round(unplanned),
			ErrorBudgetSeconds:          round(budget),
			DowntimeBudgetRemainingSecs: round(remaining),
			ScheduledDowntimeSeconds:    round(a.ScheduledDowntimeSecs),
			IndeterminateSeconds:        round(a.IndeterminateSecs),
			Transitions:                 a.Transitions,
			Window:                      window,
			Period:                      tgt.Period,
			Configured:                  configured,
		}
		res.Items = append(res.Items, item)
		res.Summary.Total++
		switch status {
		case ComplianceMet:
			res.Summary.Met++
		case ComplianceWarning:
			res.Summary.Warning++
			res.Alerts = append(res.Alerts, ComplianceAlert{
				Severity:    "warning",
				ObjectType:  item.ObjectType,
				HostName:    item.HostName,
				ServiceDesc: item.ServiceDesc,
				TargetPct:   item.TargetPct,
				ActualPct:   item.ActualPct,
				MarginPct:   item.MarginPct,
				Message:     "availability is approaching the SLA threshold",
			})
		case ComplianceBreached:
			res.Summary.Breached++
			res.Alerts = append(res.Alerts, ComplianceAlert{
				Severity:    "critical",
				ObjectType:  item.ObjectType,
				HostName:    item.HostName,
				ServiceDesc: item.ServiceDesc,
				TargetPct:   item.TargetPct,
				ActualPct:   item.ActualPct,
				MarginPct:   item.MarginPct,
				Message:     "availability breached the SLA target",
			})
		}
	}

	statusRank := func(s ComplianceStatus) int {
		switch s {
		case ComplianceBreached:
			return 0
		case ComplianceWarning:
			return 1
		default:
			return 2
		}
	}
	slices.SortFunc(res.Items, func(x, y Compliance) int {
		return cmp.Or(
			cmp.Compare(statusRank(x.Status), statusRank(y.Status)),
			cmp.Compare(x.MarginPct, y.MarginPct),
			cmp.Compare(x.HostName, y.HostName),
			cmp.Compare(x.ServiceDesc, y.ServiceDesc),
		)
	})
	slices.SortFunc(res.Alerts, func(x, y ComplianceAlert) int {
		return cmp.Or(
			cmp.Compare(x.MarginPct, y.MarginPct),
			cmp.Compare(x.HostName, y.HostName),
			cmp.Compare(x.ServiceDesc, y.ServiceDesc),
		)
	})
	if len(res.Items) == 0 {
		res.Items = []Compliance{}
	}
	if len(res.Alerts) == 0 {
		res.Alerts = []ComplianceAlert{}
	}
	return res
}
