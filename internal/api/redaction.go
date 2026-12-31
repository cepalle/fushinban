// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"reflect"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/redact"
	"github.com/cepalle/shinken-go/internal/store"
)

var (
	redactedStreamEnvelope = []byte(`{"type":"redacted","source":"unknown","data":{"redacted":true}}`)
)

func isAdminRole(role string) bool {
	return role == "admin"
}

func isOperatorRole(role string) bool {
	return role == "operator"
}

func isViewerRole(role string) bool {
	return !isAdminRole(role) && !isOperatorRole(role)
}

func isSecretKey(k string) bool {
	return redact.IsSecretKey(k)
}

func redactSecretString(s string) string {
	return redact.SecretString(s)
}

func redactCustomVars(vars map[string]string) map[string]string {
	return redact.CustomVars(vars)
}

type statusSecretFields struct {
	checkCommand *string
	eventHandler *string
	output       *string
	longOutput   *string
	perfdataRaw  *string
	notesURL     *string
	actionURL    *string
	customVars   *map[string]string
}

func redactStatusFields(f statusSecretFields) {
	if *f.checkCommand != "" {
		*f.checkCommand = "[REDACTED]"
	}
	if *f.eventHandler != "" {
		*f.eventHandler = "[REDACTED]"
	}
	for _, sp := range []*string{f.output, f.longOutput, f.perfdataRaw, f.notesURL, f.actionURL} {
		if *sp != "" {
			*sp = redact.SecretOutputString(*sp)
		}
	}
	if len(*f.customVars) > 0 {
		*f.customVars = redactCustomVars(*f.customVars)
	}
}

func redactOperatorStatusSecrets(checkCommand, eventHandler *string, customVars *map[string]string) {
	if *checkCommand != "" {
		*checkCommand = redactSecretString(*checkCommand)
	}
	if *eventHandler != "" {
		*eventHandler = redactSecretString(*eventHandler)
	}
	if len(*customVars) > 0 {
		*customVars = redactCustomVars(*customVars)
	}
}

func redactSliceForRole[T any](items []T, role string, fn func(T, string) T) []T {
	if !isViewerRole(role) || len(items) == 0 {
		return items
	}
	out := make([]T, len(items))
	for i, item := range items {
		out[i] = fn(item, role)
	}
	return out
}

func redactNonAdminSliceForRole[T any](items []T, role string, fn func(T, string) T) []T {
	if isAdminRole(role) || len(items) == 0 {
		return items
	}
	out := make([]T, len(items))
	for i, item := range items {
		out[i] = fn(item, role)
	}
	return out
}

func redactHostForRole(h domain.HostStatus, role string) domain.HostStatus {
	if isAdminRole(role) {
		return h
	}
	if isOperatorRole(role) {
		redactOperatorStatusSecrets(&h.CheckCommand, &h.EventHandler, &h.CustomVars)
		return h
	}
	redactStatusFields(statusSecretFields{
		checkCommand: &h.CheckCommand,
		eventHandler: &h.EventHandler,
		output:       &h.Output,
		longOutput:   &h.LongOutput,
		perfdataRaw:  &h.PerfdataRaw,
		notesURL:     &h.NotesURL,
		actionURL:    &h.ActionURL,
		customVars:   &h.CustomVars,
	})
	return h
}

func redactHostsForRole(hosts []domain.HostStatus, role string) []domain.HostStatus {
	return redactNonAdminSliceForRole(hosts, role, redactHostForRole)
}

func redactServiceForRole(svc domain.ServiceStatus, role string) domain.ServiceStatus {
	if isAdminRole(role) {
		return svc
	}
	if isOperatorRole(role) {
		redactOperatorStatusSecrets(&svc.CheckCommand, &svc.EventHandler, &svc.CustomVars)
		return svc
	}
	redactStatusFields(statusSecretFields{
		checkCommand: &svc.CheckCommand,
		eventHandler: &svc.EventHandler,
		output:       &svc.Output,
		longOutput:   &svc.LongOutput,
		perfdataRaw:  &svc.PerfdataRaw,
		notesURL:     &svc.NotesURL,
		actionURL:    &svc.ActionURL,
		customVars:   &svc.CustomVars,
	})
	return svc
}

func redactServicesForRole(svcs []domain.ServiceStatus, role string) []domain.ServiceStatus {
	return redactNonAdminSliceForRole(svcs, role, redactServiceForRole)
}

func redactProblemsForRole(probs []store.ProblemSummary, role string) []store.ProblemSummary {
	return redactSliceForRole(probs, role, func(p store.ProblemSummary, _ string) store.ProblemSummary {
		if p.Output != "" {
			p.Output = redact.SecretOutputString(p.Output)
		}
		return p
	})
}

func redactStateHistoryForRole(items []domain.StateHistoryEntry, role string) []domain.StateHistoryEntry {
	return redactSliceForRole(items, role, func(item domain.StateHistoryEntry, _ string) domain.StateHistoryEntry {
		if item.Output != "" {
			item.Output = redact.SecretOutputString(item.Output)
		}
		return item
	})
}

func redactNotificationsForRole(items []domain.NotificationLogEntry, role string) []domain.NotificationLogEntry {
	return redactSliceForRole(items, role, func(item domain.NotificationLogEntry, _ string) domain.NotificationLogEntry {
		if item.Output != "" {
			item.Output = redact.SecretOutputString(item.Output)
		}
		if item.CommandName != "" {
			item.CommandName = redactSecretString(item.CommandName)
		}
		// Its arguments may hold passwords, as those of check_command.
		item.Command = ""
		item.PluginOutput = redact.SecretOutputString(item.PluginOutput)
		item.Comment = redact.SecretOutputString(item.Comment)
		return item
	})
}

func redactDowntimesForRole(items []domain.Downtime, role string) []domain.Downtime {
	return redactSliceForRole(items, role, func(item domain.Downtime, _ string) domain.Downtime {
		if item.Comment != "" {
			item.Comment = redact.SecretOutputString(item.Comment)
		}
		return item
	})
}

func redactContactDowntimesForRole(items []domain.ContactDowntime, role string) []domain.ContactDowntime {
	return redactSliceForRole(items, role, func(item domain.ContactDowntime, _ string) domain.ContactDowntime {
		if item.Comment != "" {
			item.Comment = redact.SecretOutputString(item.Comment)
		}
		return item
	})
}

func redactAcknowledgementsForRole(items []domain.Acknowledgement, role string) []domain.Acknowledgement {
	return redactSliceForRole(items, role, func(item domain.Acknowledgement, _ string) domain.Acknowledgement {
		if item.Comment != "" {
			item.Comment = redact.SecretOutputString(item.Comment)
		}
		return item
	})
}

func redactCommentsForRole(items []domain.Comment, role string) []domain.Comment {
	return redactSliceForRole(items, role, func(item domain.Comment, _ string) domain.Comment {
		if item.Content != "" {
			item.Content = redact.SecretOutputString(item.Content)
		}
		return item
	})
}

// redactStreamValue mutates freshly json.Unmarshal'd stream event payloads in place.
func redactStreamValue(key string, v any) any {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "check_command" || lk == "event_handler" || lk == "command" {
		if s, ok := v.(string); ok && s != "" {
			return "[REDACTED]"
		}
	}
	if lk == "custom_vars" {
		if m, ok := v.(map[string]any); ok {
			for mk, mv := range m {
				if isSecretVarKey(mk) {
					m[mk] = "[REDACTED]"
				} else if s, ok := mv.(string); ok {
					m[mk] = redactSecretString(s)
				} else {
					m[mk] = redactStreamValue(mk, mv)
				}
			}
			return m
		}
	}
	if isSecretKey(key) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			val[k] = redactStreamValue(k, item)
		}
		return val
	case []any:
		for i, item := range val {
			val[i] = redactStreamValue("", item)
		}
		return val
	case string:
		return redactSecretString(val)
	default:
		return v
	}
}

// redactStreamValueForOperator mutates freshly json.Unmarshal'd stream event payloads in place.
func redactStreamValueForOperator(key string, v any) any {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "check_command" || lk == "event_handler" || lk == "command" {
		if s, ok := v.(string); ok && s != "" {
			return redactSecretString(s)
		}
	}
	if lk == "user_macros" {
		if m, ok := v.(map[string]any); ok {
			for mk := range m {
				m[mk] = "[REDACTED]"
			}
			return m
		}
	}
	if lk == "custom_vars" {
		if m, ok := v.(map[string]any); ok {
			for mk, mv := range m {
				if isSecretVarKey(mk) {
					m[mk] = "[REDACTED]"
				} else if s, ok := mv.(string); ok {
					m[mk] = redactSecretString(s)
				} else {
					m[mk] = redactStreamValueForOperator(mk, mv)
				}
			}
			return m
		}
	}
	if isSecretVarKey(key) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			val[k] = redactStreamValueForOperator(k, item)
		}
		return val
	case []any:
		for i, item := range val {
			val[i] = redactStreamValueForOperator("", item)
		}
		return val
	default:
		return v
	}
}

func redactStreamEventJSONWith(raw []byte, fn func(string, any) any) []byte {
	var ev domain.StreamEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		// Fail closed: never return unparsed raw bytes to non-admin streams.
		return redactedStreamEnvelope
	}
	if len(ev.Data) == 0 {
		return raw
	}
	var payload any
	if err := json.Unmarshal(ev.Data, &payload); err != nil {
		return redactedStreamEnvelope
	}
	ev.Data = mustJSON(fn("", payload))
	out, err := json.Marshal(ev)
	if err != nil {
		return redactedStreamEnvelope
	}
	return out
}

func redactStreamEventJSON(raw []byte) []byte {
	return redactStreamEventJSONWith(raw, redactStreamValue)
}

func redactStreamEventJSONForOperator(raw []byte) []byte {
	return redactStreamEventJSONWith(raw, redactStreamValueForOperator)
}

func isSecretVarKey(k string) bool {
	return isSecretKey(k) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(k)), "$USER")
}

func redactStringArgs(items []string) []string {
	cp := make([]string, len(items))
	redactNext := false
	for i, s := range items {
		if redactNext {
			cp[i] = "[REDACTED]"
			redactNext = false
			continue
		}
		cp[i] = redactSecretString(s)
		if redact.IsSecretFlagArg(s) {
			redactNext = true
		}
	}
	return cp
}

func redactConfigValue(key string, v any) any {
	if strings.EqualFold(key, "user_macros") {
		if m, ok := v.(map[string]any); ok {
			cp := make(map[string]any, len(m))
			for mk := range m {
				cp[mk] = "[REDACTED]"
			}
			return cp
		}
		if m, ok := v.(map[string]string); ok {
			cp := make(map[string]string, len(m))
			for mk := range m {
				cp[mk] = "[REDACTED]"
			}
			return cp
		}
	}
	if strings.EqualFold(key, "custom_vars") {
		if m, ok := v.(map[string]any); ok {
			cp := make(map[string]any, len(m))
			for mk, mv := range m {
				if isSecretVarKey(mk) {
					cp[mk] = "[REDACTED]"
				} else if s, ok := mv.(string); ok {
					cp[mk] = redactSecretString(s)
				} else {
					cp[mk] = redactConfigValue(mk, mv)
				}
			}
			return cp
		}
		if m, ok := v.(map[string]string); ok {
			return redactCustomVars(m)
		}
	}
	if isSecretKey(key) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, item := range val {
			cp[k] = redactConfigValue(k, item)
		}
		return cp
	case map[string]string:
		cp := make(map[string]string, len(val))
		for k, item := range val {
			if isSecretVarKey(k) {
				cp[k] = "[REDACTED]"
			} else {
				cp[k] = redactSecretString(item)
			}
		}
		return cp
	case []string:
		return redactStringArgs(val)
	case []any:
		cp := make([]any, len(val))
		redactNext := false
		for i, item := range val {
			if s, ok := item.(string); ok {
				if redactNext {
					cp[i] = "[REDACTED]"
					redactNext = false
					continue
				}
				cp[i] = redactSecretString(s)
				if redact.IsSecretFlagArg(s) {
					redactNext = true
				}
			} else {
				redactNext = false
				cp[i] = redactConfigValue("", item)
			}
		}
		return cp
	case string:
		return redactSecretString(val)
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return val
	default:
		rv := reflect.ValueOf(val)
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil
		}
		switch rv.Kind() {
		case reflect.Struct, reflect.Slice, reflect.Array, reflect.Map, reflect.Pointer:
			raw, err := json.Marshal(val)
			if err != nil {
				return "[REDACTED]"
			}
			var normalized any
			if err := json.Unmarshal(raw, &normalized); err != nil {
				return "[REDACTED]"
			}
			return redactConfigValueInPlace("", normalized)
		default:
			return val
		}
	}
}

// redactConfigValueInPlace mutates a freshly json.Unmarshal'd config object tree in place
// without cloning every nested map and slice. Callers passing shared maps/slices must use
// redactConfigValue instead.
func redactConfigValueInPlace(key string, v any) any {
	if strings.EqualFold(key, "user_macros") {
		if m, ok := v.(map[string]any); ok {
			for mk := range m {
				m[mk] = "[REDACTED]"
			}
			return m
		}
	}
	if strings.EqualFold(key, "custom_vars") {
		if m, ok := v.(map[string]any); ok {
			for mk, mv := range m {
				if isSecretVarKey(mk) {
					m[mk] = "[REDACTED]"
				} else if s, ok := mv.(string); ok {
					m[mk] = redactSecretString(s)
				} else {
					m[mk] = redactConfigValueInPlace(mk, mv)
				}
			}
			return m
		}
	}
	if isSecretKey(key) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			val[k] = redactConfigValueInPlace(k, item)
		}
		return val
	case []any:
		redactNext := false
		for i, item := range val {
			if s, ok := item.(string); ok {
				if redactNext {
					val[i] = "[REDACTED]"
					redactNext = false
					continue
				}
				val[i] = redactSecretString(s)
				if redact.IsSecretFlagArg(s) {
					redactNext = true
				}
			} else {
				redactNext = false
				val[i] = redactConfigValueInPlace("", item)
			}
		}
		return val
	case string:
		return redactSecretString(val)
	default:
		return v
	}
}
