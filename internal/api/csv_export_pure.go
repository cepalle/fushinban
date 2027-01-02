// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/csv"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
)

const (
	defaultCSVExportBatchSize = 1000
	defaultCSVExportMaxRows   = 50_000
	csvUTF8BOM                = "\xef\xbb\xbf"
)

func isCSVFormulaTrigger(r rune) bool {
	switch r {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return true
	default:
		return false
	}
}

func needsCSVNeutralization(s string) bool {
	if s == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(s)
	if isCSVFormulaTrigger(first) {
		return true
	}
	trimmed := strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\ufeff'
	})
	if trimmed == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(trimmed)
	return isCSVFormulaTrigger(r)
}

// NeutralizeCSVCell prevents spreadsheet formula injection (CWE-1236) by prefixing a
// single quote (') whenever the cell — or any semicolon-separated segment inside it,
// protecting European locales (e.g. French/German Excel) that split CSV cells on ';' —
// starts with '=', '+', '-', '@', '\t', '\r', or '\n' (including after leading
// whitespace, control characters, or BOM).
func NeutralizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	if !strings.ContainsRune(s, ';') {
		if needsCSVNeutralization(s) {
			return "'" + s
		}
		return s
	}
	var b strings.Builder
	rest := s
	changed := false
	for {
		seg, after, hasSemi := strings.Cut(rest, ";")
		if needsCSVNeutralization(seg) {
			if !changed {
				b.Grow(len(s) + 4)
				b.WriteString(s[:len(s)-len(rest)])
				changed = true
			}
			b.WriteByte('\'')
			b.WriteString(seg)
		} else if changed {
			b.WriteString(seg)
		}
		if !hasSemi {
			break
		}
		if changed {
			b.WriteByte(';')
		}
		rest = after
	}
	if !changed {
		return s
	}
	return b.String()
}

// NeutralizeCSVRow applies NeutralizeCSVCell to every field in a CSV row.
func NeutralizeCSVRow(fields []string) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = NeutralizeCSVCell(f)
	}
	return out
}

// FormatCSVRecord encodes one neutralized RFC 4180 CSV line with CRLF terminator.
func FormatCSVRecord(fields []string) (string, error) {
	var b strings.Builder
	cw := csv.NewWriter(&b)
	cw.UseCRLF = true
	if err := cw.Write(NeutralizeCSVRow(fields)); err != nil {
		return "", err
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return "", err
	}
	return b.String(), nil
}

// HostCSVHeaders returns the RFC 4180 column headers for host CSV exports.
func HostCSVHeaders() []string {
	return []string{
		"name",
		"alias",
		"address",
		"realm",
		"host_groups",
		"state",
		"state_type",
		"attempt",
		"max_attempts",
		"business_impact",
		"effective_business_impact",
		"acknowledged",
		"in_downtime",
		"flapping",
		"active_checks_enabled",
		"notifications_enabled",
		"is_problem",
		"is_impact",
		"last_check",
		"last_state_change",
		"output",
	}
}

// ServiceCSVHeaders returns the RFC 4180 column headers for service CSV exports.
func ServiceCSVHeaders() []string {
	return []string{
		"host_name",
		"description",
		"display_name",
		"realm",
		"service_groups",
		"state",
		"state_type",
		"attempt",
		"max_attempts",
		"business_impact",
		"effective_business_impact",
		"acknowledged",
		"in_downtime",
		"flapping",
		"active_checks_enabled",
		"notifications_enabled",
		"is_problem",
		"is_impact",
		"bp_rule",
		"last_check",
		"last_state_change",
		"output",
	}
}

func formatCSVTimePtr(ts *time.Time) string {
	if ts == nil || ts.IsZero() {
		return ""
	}
	return ts.UTC().Format(time.RFC3339)
}

// FormatHostCSVRow redacts sensitive fields according to role and neutralizes every cell
// against spreadsheet formula injection.
func FormatHostCSVRow(h domain.HostStatus, role string) []string {
	h = redactHostForRole(h, role)
	return NeutralizeCSVRow([]string{
		h.Name,
		h.Alias,
		h.Address,
		h.Realm,
		strings.Join(h.HostGroups, ";"),
		h.State.String(),
		h.StateType.String(),
		strconv.Itoa(h.Attempt),
		strconv.Itoa(h.MaxAttempts),
		strconv.Itoa(int(h.BusinessImpact)),
		strconv.Itoa(int(h.EffectiveBusinessImpact)),
		strconv.FormatBool(h.Acknowledged),
		strconv.FormatBool(h.InDowntime),
		strconv.FormatBool(h.Flapping),
		strconv.FormatBool(h.ActiveChecksEnabled),
		strconv.FormatBool(h.NotificationsEnabled),
		strconv.FormatBool(h.IsProblem),
		strconv.FormatBool(h.IsImpact),
		formatCSVTimePtr(h.LastCheck),
		formatCSVTimePtr(h.LastStateChange),
		h.Output,
	})
}

// FormatServiceCSVRow redacts sensitive fields according to role and neutralizes every cell
// against spreadsheet formula injection.
func FormatServiceCSVRow(svc domain.ServiceStatus, role string) []string {
	svc = redactServiceForRole(svc, role)
	return NeutralizeCSVRow([]string{
		svc.HostName,
		svc.Description,
		svc.DisplayName,
		svc.Realm,
		strings.Join(svc.ServiceGroups, ";"),
		svc.State.String(),
		svc.StateType.String(),
		strconv.Itoa(svc.Attempt),
		strconv.Itoa(svc.MaxAttempts),
		strconv.Itoa(int(svc.BusinessImpact)),
		strconv.Itoa(int(svc.EffectiveBusinessImpact)),
		strconv.FormatBool(svc.Acknowledged),
		strconv.FormatBool(svc.InDowntime),
		strconv.FormatBool(svc.Flapping),
		strconv.FormatBool(svc.ActiveChecksEnabled),
		strconv.FormatBool(svc.NotificationsEnabled),
		strconv.FormatBool(svc.IsProblem),
		strconv.FormatBool(svc.IsImpact),
		svc.BPRule,
		formatCSVTimePtr(svc.LastCheck),
		formatCSVTimePtr(svc.LastStateChange),
		svc.Output,
	})
}

type csvTruncationState int

const (
	csvNotTruncated csvTruncationState = iota
	csvTruncated
	csvNeedTruncationProbe
)

func classifyFirstCSVBatch(firstBatchLen int, nextCursor string, maxRows int) csvTruncationState {
	if nextCursor == "" {
		return csvNotTruncated
	}
	if firstBatchLen >= maxRows {
		return csvTruncated
	}
	return csvNeedTruncationProbe
}

func nextCSVBatchLimit(written, batchSize, maxRows int) int {
	remaining := maxRows - written
	if remaining <= 0 {
		return 0
	}
	if batchSize <= 0 || batchSize > remaining {
		return remaining
	}
	return batchSize
}
