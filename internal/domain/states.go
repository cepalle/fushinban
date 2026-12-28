// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "strings"

// HostState represents the Nagios/Shinken state of a monitored host.
type HostState int

const (
	HostUp          HostState = 0
	HostDown        HostState = 1
	HostUnreachable HostState = 2
	HostPending     HostState = 3
)

func (s HostState) String() string {
	switch s {
	case HostUp:
		return "UP"
	case HostDown:
		return "DOWN"
	case HostUnreachable:
		return "UNREACHABLE"
	case HostPending:
		return "PENDING"
	default:
		return "UNKNOWN"
	}
}

func (s HostState) IsProblem() bool {
	return s == HostDown || s == HostUnreachable
}

func ParseHostState(v string) (HostState, bool) {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "UP", "OK", "0":
		return HostUp, true
	case "DOWN", "1":
		return HostDown, true
	case "UNREACHABLE", "2":
		return HostUnreachable, true
	case "PENDING", "3":
		return HostPending, true
	default:
		return HostPending, false
	}
}

// ServiceState represents the Nagios/Shinken state of a monitored service.
type ServiceState int

const (
	ServiceOK       ServiceState = 0
	ServiceWarning  ServiceState = 1
	ServiceCritical ServiceState = 2
	ServiceUnknown  ServiceState = 3
	ServicePending  ServiceState = 4
)

func (s ServiceState) String() string {
	switch s {
	case ServiceOK:
		return "OK"
	case ServiceWarning:
		return "WARNING"
	case ServiceCritical:
		return "CRITICAL"
	case ServiceUnknown:
		return "UNKNOWN"
	case ServicePending:
		return "PENDING"
	default:
		return "UNKNOWN"
	}
}

func (s ServiceState) IsProblem() bool {
	return s == ServiceWarning || s == ServiceCritical || s == ServiceUnknown
}

// Severity orders states from healthiest (0) to most severe (4).
func (s ServiceState) Severity() int {
	switch s {
	case ServiceOK:
		return 0
	case ServicePending:
		return 1
	case ServiceUnknown:
		return 2
	case ServiceWarning:
		return 3
	case ServiceCritical:
		return 4
	default:
		return 2
	}
}

func ParseServiceState(v string) (ServiceState, bool) {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "OK", "UP", "0":
		return ServiceOK, true
	case "WARNING", "WARN", "1":
		return ServiceWarning, true
	case "CRITICAL", "CRIT", "DOWN", "2":
		return ServiceCritical, true
	case "UNKNOWN", "3":
		return ServiceUnknown, true
	case "PENDING", "4":
		return ServicePending, true
	default:
		return ServicePending, false
	}
}

// StateType distinguishes transient retry states from confirmed states.
type StateType int

const (
	StateSoft StateType = 0
	StateHard StateType = 1
)

func (t StateType) String() string {
	if t == StateHard {
		return "HARD"
	}
	return "SOFT"
}

// BusinessImpact reflects Shinken's business criticity level (0..5).
type BusinessImpact int

const (
	ImpactMinimal  BusinessImpact = 0
	ImpactLow      BusinessImpact = 1
	ImpactMedium   BusinessImpact = 2
	ImpactHigh     BusinessImpact = 3
	ImpactTop      BusinessImpact = 4
	ImpactCritical BusinessImpact = 5
)

func (b BusinessImpact) String() string {
	switch b {
	case ImpactMinimal:
		return "Minimal"
	case ImpactLow:
		return "Low"
	case ImpactMedium:
		return "Medium"
	case ImpactHigh:
		return "High"
	case ImpactTop:
		return "Top"
	case ImpactCritical:
		return "Critical"
	default:
		if b < 0 {
			return "Minimal"
		}
		return "Critical"
	}
}

func (b BusinessImpact) Clamp() BusinessImpact {
	if b < ImpactMinimal {
		return ImpactMinimal
	}
	if b > ImpactCritical {
		return ImpactCritical
	}
	return b
}

// ObjectType identifies whether an entity is a host or a service.
type ObjectType string

const (
	ObjectHost    ObjectType = "host"
	ObjectService ObjectType = "service"
)
