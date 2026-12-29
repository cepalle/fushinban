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

func isViewerRole(role string) bool {
	return role != "admin" && role != "operator"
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
			*sp = redactSecretString(*sp)
		}
	}
	if len(*f.customVars) > 0 {
		*f.customVars = redactCustomVars(*f.customVars)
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

func redactHostForRole(h domain.HostStatus, role string) domain.HostStatus {
	if !isViewerRole(role) {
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
	return redactSliceForRole(hosts, role, redactHostForRole)
}

func redactServiceForRole(svc domain.ServiceStatus, role string) domain.ServiceStatus {
	if !isViewerRole(role) {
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
	return redactSliceForRole(svcs, role, redactServiceForRole)
}

func redactProblemsForRole(probs []store.ProblemSummary, role string) []store.ProblemSummary {
	return redactSliceForRole(probs, role, func(p store.ProblemSummary, _ string) store.ProblemSummary {
		if p.Output != "" {
			p.Output = redactSecretString(p.Output)
		}
		return p
	})
}

func redactStateHistoryForRole(items []domain.StateHistoryEntry, role string) []domain.StateHistoryEntry {
	return redactSliceForRole(items, role, func(item domain.StateHistoryEntry, _ string) domain.StateHistoryEntry {
		if item.Output != "" {
			item.Output = redactSecretString(item.Output)
		}
		return item
	})
}

func redactNotificationsForRole(items []domain.NotificationLogEntry, role string) []domain.NotificationLogEntry {
	return redactSliceForRole(items, role, func(item domain.NotificationLogEntry, _ string) domain.NotificationLogEntry {
		if item.Output != "" {
			item.Output = redactSecretString(item.Output)
		}
		if item.CommandName != "" {
			item.CommandName = redactSecretString(item.CommandName)
		}
		return item
	})
}

func redactDowntimesForRole(items []domain.Downtime, role string) []domain.Downtime {
	return redactSliceForRole(items, role, func(item domain.Downtime, _ string) domain.Downtime {
		if item.Comment != "" {
			item.Comment = redactSecretString(item.Comment)
		}
		return item
	})
}

func redactAcknowledgementsForRole(items []domain.Acknowledgement, role string) []domain.Acknowledgement {
	return redactSliceForRole(items, role, func(item domain.Acknowledgement, _ string) domain.Acknowledgement {
		if item.Comment != "" {
			item.Comment = redactSecretString(item.Comment)
		}
		return item
	})
}

func redactCommentsForRole(items []domain.Comment, role string) []domain.Comment {
	return redactSliceForRole(items, role, func(item domain.Comment, _ string) domain.Comment {
		if item.Content != "" {
			item.Content = redactSecretString(item.Content)
		}
		return item
	})
}

func redactStreamValue(key string, v any) any {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "check_command" || lk == "event_handler" {
		if s, ok := v.(string); ok && s != "" {
			return "[REDACTED]"
		}
	}
	if lk == "custom_vars" {
		if m, ok := v.(map[string]any); ok {
			cp := make(map[string]any, len(m))
			for mk, mv := range m {
				if isSecretKey(mk) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(mk)), "$USER") {
					cp[mk] = "[REDACTED]"
				} else if s, ok := mv.(string); ok {
					cp[mk] = redactSecretString(s)
				} else {
					cp[mk] = redactStreamValue(mk, mv)
				}
			}
			return cp
		}
	}
	if isSecretKey(key) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, item := range val {
			cp[k] = redactStreamValue(k, item)
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = redactStreamValue("", item)
		}
		return cp
	case string:
		return redactSecretString(val)
	default:
		return v
	}
}

func redactStreamEventJSON(raw []byte) []byte {
	var ev domain.StreamEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		// Fail closed: never return unparsed raw bytes to viewer streams.
		return redactedStreamEnvelope
	}
	if len(ev.Data) == 0 {
		return raw
	}
	var payload any
	if err := json.Unmarshal(ev.Data, &payload); err != nil {
		return redactedStreamEnvelope
	}
	ev.Data = mustJSON(redactStreamValue("", payload))
	out, err := json.Marshal(ev)
	if err != nil {
		return redactedStreamEnvelope
	}
	return out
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
			if isSecretKey(k) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(k)), "$USER") {
				cp[k] = "[REDACTED]"
			} else {
				cp[k] = redactSecretString(item)
			}
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = redactConfigValue("", item)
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
			return redactConfigValue("", normalized)
		default:
			return val
		}
	}
}
