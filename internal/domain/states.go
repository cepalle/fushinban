// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"strings"
	"unicode/utf8"
)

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

// HostStateFromExitCode maps a Nagios/Shinken host plugin exit code to HostState.
// Per Nagios/Shinken conventions, exit code 0 is UP and any non-zero code is DOWN
// (UNREACHABLE is derived separately from the parent reachability graph).
func HostStateFromExitCode(code int) HostState {
	if code == 0 {
		return HostUp
	}
	return HostDown
}

// ValidHostState reports whether v is a valid HostState enum value.
func ValidHostState(v int) (HostState, bool) {
	st := HostState(v)
	switch st {
	case HostUp, HostDown, HostUnreachable, HostPending:
		return st, true
	default:
		return HostPending, false
	}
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

// ServiceStateFromExitCode maps a Nagios/Shinken service plugin exit code to ServiceState.
// 0=OK, 1=WARNING, 2=CRITICAL, all other codes=UNKNOWN.
func ServiceStateFromExitCode(code int) ServiceState {
	switch code {
	case 0:
		return ServiceOK
	case 1:
		return ServiceWarning
	case 2:
		return ServiceCritical
	default:
		return ServiceUnknown
	}
}

// ValidServiceState reports whether v is a valid ServiceState enum value.
func ValidServiceState(v int) (ServiceState, bool) {
	st := ServiceState(v)
	switch st {
	case ServiceOK, ServiceWarning, ServiceCritical, ServiceUnknown, ServicePending:
		return st, true
	default:
		return ServicePending, false
	}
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

// ObjectID returns the canonical object identifier for a host ("host:<name>")
// or service ("service:<host>/<desc>").
func ObjectID(objType ObjectType, hostName, serviceDesc string) string {
	if objType == ObjectService {
		return "service:" + hostName + "/" + serviceDesc
	}
	return "host:" + hostName
}

// HostObjectID returns the canonical identifier for a host.
func HostObjectID(hostName string) string {
	return ObjectID(ObjectHost, hostName, "")
}

// ServiceObjectID returns the canonical identifier for a service.
func ServiceObjectID(hostName, serviceDesc string) string {
	return ObjectID(ObjectService, hostName, serviceDesc)
}

// ParseObjectID parses a canonical ObjectID ("host:<name>" or "service:<host>/<desc>").
func ParseObjectID(id string) (ObjectType, string, string, bool) {
	if host, ok := strings.CutPrefix(id, "host:"); ok {
		if !isValidObjectIDPart(host) || strings.ContainsRune(host, '/') {
			return "", "", "", false
		}
		return ObjectHost, host, "", true
	}
	if rest, ok := strings.CutPrefix(id, "service:"); ok {
		host, desc, ok := strings.Cut(rest, "/")
		if !ok || !isValidObjectIDPart(host) || !isValidObjectIDPart(desc) {
			return "", "", "", false
		}
		return ObjectService, host, desc, true
	}
	return "", "", "", false
}

func isValidObjectIDPart(s string) bool {
	if s == "" || strings.TrimSpace(s) == "" || !utf8.ValidString(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// DateExceptionKind classifies TimePeriod calendar exceptions.
// Aliased to string to preserve JSON and cross-package compatibility.
type DateExceptionKind = string

const (
	DateExceptionExactDate          DateExceptionKind = "exact_date"
	DateExceptionMonthDay           DateExceptionKind = "month_day"
	DateExceptionNthWeekday         DateExceptionKind = "nth_weekday"
	DateExceptionDateRange          DateExceptionKind = "date_range"
	DateExceptionMonthDayRange      DateExceptionKind = "month_day_range"
	DateExceptionDayOfMonth         DateExceptionKind = "day_of_month"
	DateExceptionDayRange           DateExceptionKind = "day_range"
	DateExceptionNthWeekdayAnyMonth DateExceptionKind = "nth_weekday_any_month"

	DateExceptionNthWeekdayRange         DateExceptionKind = "nth_weekday_range"
	DateExceptionNthWeekdayRangeAnyMonth DateExceptionKind = "nth_weekday_range_any_month"
)

// TriggerAction enumerates supported safe declarative trigger actions.
// Aliased to string to preserve JSON and cross-package compatibility.
type TriggerAction = string

const (
	TriggerActionSetExitCode       TriggerAction = "set_exit_code"
	TriggerActionSetOutput         TriggerAction = "set_output"
	TriggerActionAddMetric         TriggerAction = "add_metric"
	TriggerActionSetBusinessImpact TriggerAction = "set_business_impact"
)

// NotificationKind distinguishes regular alerts from event-handler actions.
// Aliased to string to preserve JSON and cross-package compatibility.
type NotificationKind = string

const (
	NotificationKindNotification NotificationKind = "notification"
	NotificationKindEventHandler NotificationKind = "event_handler"
	// NotificationKindFollowUp is for the commands run after each check. Nobody waits for their
	// outcome.
	NotificationKindFollowUp NotificationKind = "follow_up"
)

// NotificationType classifies emitted notifications and reactionner events.
// Aliased to string to preserve JSON and cross-package compatibility.
type NotificationType = string

const (
	NotificationProblem           NotificationType = "PROBLEM"
	NotificationRecovery          NotificationType = "RECOVERY"
	NotificationAcknowledgement   NotificationType = "ACKNOWLEDGEMENT"
	NotificationCustom            NotificationType = "CUSTOM"
	NotificationFlappingStart     NotificationType = "FLAPPING_START"
	NotificationFlappingStop      NotificationType = "FLAPPING_STOP"
	NotificationFlappingDisabled  NotificationType = "FLAPPING_DISABLED"
	NotificationDowntimeStart     NotificationType = "DOWNTIME_START"
	NotificationDowntimeEnd       NotificationType = "DOWNTIME_END"
	NotificationDowntimeCancelled NotificationType = "DOWNTIME_CANCELLED"
	NotificationEventHandler      NotificationType = "EVENT_HANDLER"
)

// EdgeKind classifies directed causal edges in the dependency/impact graph.
// Aliased to string to preserve JSON and cross-package compatibility.
type EdgeKind = string

const (
	EdgeKindParent            EdgeKind = "parent"
	EdgeKindHostService       EdgeKind = "host_service"
	EdgeKindHostDependency    EdgeKind = "host_dependency"
	EdgeKindServiceDependency EdgeKind = "service_dependency"
	EdgeKindBPRule            EdgeKind = "bp_rule"
)

func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// OptionAllowed reports whether code is permitted by Nagios/Shinken option tokens
// (e.g. notification_options, escalation_options, flap_detection_options,
// stalking_options, or dependency failure criteria).
// An empty options slice defaults to allowed; any "n"/"none" token anywhere in
// opts denies all; otherwise "a"/"all" or a case-insensitive code match allows.
func OptionAllowed(opts []string, code string) bool {
	if len(opts) == 0 {
		return true
	}
	allowed := false
	codeByte := byte(0)
	if len(code) == 1 {
		codeByte = lowerASCII(code[0])
	}
	for _, o := range opts {
		if len(o) == 1 {
			lb := lowerASCII(o[0])
			if lb == 'n' {
				return false
			}
			if lb == 'a' || (codeByte != 0 && lb == codeByte) {
				allowed = true
			}
			continue
		}
		s := strings.TrimSpace(o)
		if len(s) == 1 {
			lb := lowerASCII(s[0])
			if lb == 'n' {
				return false
			}
			if lb == 'a' || (codeByte != 0 && lb == codeByte) {
				allowed = true
			}
			continue
		}
		if strings.EqualFold(s, "none") {
			return false
		}
		if strings.EqualFold(s, "all") || strings.EqualFold(s, code) {
			allowed = true
		}
	}
	return allowed
}

// StalkingOptionAllowed evaluates Nagios 4.4+ stalking_options / stalk_on tokens
// while preserving the case distinction between uppercase "N" (stalk on
// notifications) and lowercase "n"/"none" (disable stalking).
func StalkingOptionAllowed(opts []string, opt string) bool {
	if len(opts) == 0 {
		return false
	}
	wantUpperN := opt == "N"
	allowed := false
	for _, raw := range opts {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if s == "n" || strings.EqualFold(s, "none") {
			return false
		}
		if s == "a" || strings.EqualFold(s, "all") {
			allowed = true
			continue
		}
		if wantUpperN {
			if s == "N" {
				allowed = true
			}
			continue
		}
		if s == "N" {
			continue
		}
		if strings.EqualFold(s, opt) {
			allowed = true
		}
	}
	return allowed
}

// ServiceStateFromOption reads a state written the way configuration options do: o, w, c, u or
// the full name.
func ServiceStateFromOption(raw string) (ServiceState, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "o", "ok":
		return ServiceOK, true
	case "w", "warning", "warn":
		return ServiceWarning, true
	case "c", "critical", "crit":
		return ServiceCritical, true
	case "u", "unknown":
		return ServiceUnknown, true
	default:
		return ServicePending, false
	}
}
