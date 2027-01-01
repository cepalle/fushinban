// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"reflect"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/redact"
	"github.com/cepalle/fushinban/internal/store"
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

type redactCommandMode int

const (
	redactCommandNone redactCommandMode = iota
	redactCommandFull
	redactCommandSecrets
)

type redactTreeOpts struct {
	clone           bool
	commandMode     redactCommandMode
	redactStrings   bool
	secretVarKeys   bool
	normalizeStruct bool
}

var (
	streamViewerRedactOpts = redactTreeOpts{
		commandMode:   redactCommandFull,
		redactStrings: true,
	}
	streamOperatorRedactOpts = redactTreeOpts{
		commandMode:   redactCommandSecrets,
		secretVarKeys: true,
	}
	configCloneRedactOpts = redactTreeOpts{
		clone:           true,
		redactStrings:   true,
		normalizeStruct: true,
	}
	configInPlaceRedactOpts = redactTreeOpts{
		redactStrings: true,
	}
)

func redactStringArgs(items []string, redactStrings bool) []string {
	cp := make([]string, len(items))
	redactNext := false
	for i, s := range items {
		if redactNext {
			cp[i] = "[REDACTED]"
			redactNext = false
			continue
		}
		if redactStrings {
			cp[i] = redactSecretString(s)
		} else {
			cp[i] = s
		}
		if redact.IsSecretFlagArg(s) {
			redactNext = true
		}
	}
	return cp
}

func redactTree(key string, v any, opts redactTreeOpts) any {
	lk := strings.ToLower(strings.TrimSpace(key))
	if opts.commandMode != redactCommandNone && (lk == "check_command" || lk == "event_handler" || lk == "command") {
		if s, ok := v.(string); ok && s != "" {
			if opts.commandMode == redactCommandFull {
				return "[REDACTED]"
			}
			return redactSecretString(s)
		}
	}
	if lk == "user_macros" {
		switch m := v.(type) {
		case map[string]any:
			dst := m
			if opts.clone {
				dst = make(map[string]any, len(m))
			}
			for mk := range m {
				dst[mk] = "[REDACTED]"
			}
			return dst
		case map[string]string:
			dst := m
			if opts.clone {
				dst = make(map[string]string, len(m))
			}
			for mk := range m {
				dst[mk] = "[REDACTED]"
			}
			return dst
		}
	}
	if lk == "custom_vars" {
		switch m := v.(type) {
		case map[string]any:
			dst := m
			if opts.clone {
				dst = make(map[string]any, len(m))
			}
			for mk, mv := range m {
				if isSecretVarKey(mk) {
					dst[mk] = "[REDACTED]"
				} else if s, ok := mv.(string); ok {
					dst[mk] = redactSecretString(s)
				} else {
					dst[mk] = redactTree(mk, mv, opts)
				}
			}
			return dst
		case map[string]string:
			return redactCustomVars(m)
		}
	}
	if (opts.secretVarKeys && isSecretVarKey(key)) || (!opts.secretVarKeys && isSecretKey(key)) {
		return "[REDACTED]"
	}
	switch val := v.(type) {
	case map[string]any:
		dst := val
		if opts.clone {
			dst = make(map[string]any, len(val))
		}
		for k, item := range val {
			dst[k] = redactTree(k, item, opts)
		}
		return dst
	case map[string]string:
		if !opts.clone {
			for k, item := range val {
				if isSecretVarKey(k) {
					val[k] = "[REDACTED]"
				} else if opts.redactStrings {
					val[k] = redactSecretString(item)
				}
			}
			return val
		}
		cp := make(map[string]string, len(val))
		for k, item := range val {
			if isSecretVarKey(k) {
				cp[k] = "[REDACTED]"
			} else if opts.redactStrings {
				cp[k] = redactSecretString(item)
			} else {
				cp[k] = item
			}
		}
		return cp
	case []string:
		return redactStringArgs(val, opts.redactStrings)
	case []any:
		dst := val
		if opts.clone {
			dst = make([]any, len(val))
		}
		redactNext := false
		for i, item := range val {
			if s, ok := item.(string); ok {
				if redactNext {
					dst[i] = "[REDACTED]"
					redactNext = false
					continue
				}
				if opts.redactStrings {
					dst[i] = redactSecretString(s)
				} else {
					dst[i] = s
				}
				if redact.IsSecretFlagArg(s) {
					redactNext = true
				}
			} else {
				redactNext = false
				dst[i] = redactTree("", item, opts)
			}
		}
		return dst
	case string:
		if opts.redactStrings {
			return redactSecretString(val)
		}
		return val
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return val
	default:
		if !opts.normalizeStruct {
			return v
		}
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
			return redactTree("", normalized, configInPlaceRedactOpts)
		default:
			return val
		}
	}
}

// redactStreamValue mutates freshly json.Unmarshal'd stream event payloads in place.
func redactStreamValue(key string, v any) any {
	return redactTree(key, v, streamViewerRedactOpts)
}

// redactStreamValueForOperator mutates freshly json.Unmarshal'd stream event payloads in place.
func redactStreamValueForOperator(key string, v any) any {
	return redactTree(key, v, streamOperatorRedactOpts)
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

func redactConfigValue(key string, v any) any {
	return redactTree(key, v, configCloneRedactOpts)
}

// redactConfigValueInPlace mutates a freshly json.Unmarshal'd config object tree in place
// without cloning every nested map and slice. Callers passing shared maps/slices must use
// redactConfigValue instead.
func redactConfigValueInPlace(key string, v any) any {
	return redactTree(key, v, configInPlaceRedactOpts)
}
