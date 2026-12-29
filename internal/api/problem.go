// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	requestIDKey ctxKey = "shinken_request_id"

	defaultPageLimit = 1000
	maxPageLimit     = 5000
	maxHistoryLimit  = 500
	maxRevisionsLim  = 200
)

// ProblemDetails implements RFC 7807 Problem Details for HTTP APIs.
type ProblemDetails struct {
	Type      string                   `json:"type"`
	Title     string                   `json:"title"`
	Status    int                      `json:"status"`
	Detail    string                   `json:"detail"`
	Code      string                   `json:"code,omitempty"`
	RequestID string                   `json:"request_id,omitempty"`
	Errors    []config.ValidationIssue `json:"errors,omitempty"`
}

// RequestIDFromContext returns the correlation ID attached by requestIDMiddleware.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(requestIDKey).(string); ok && v != "" {
		return v
	}
	return rpc.RequestIDFromContext(ctx)
}

func defaultProblemCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusPreconditionFailed:
		return "precondition_failed"
	case http.StatusRequestEntityTooLarge:
		return "payload_too_large"
	case http.StatusUnprocessableEntity:
		return "validation_failed"
	case http.StatusTooManyRequests:
		return "rate_limit_exceeded"
	case http.StatusBadGateway:
		return "bad_gateway"
	case http.StatusServiceUnavailable:
		return "service_unavailable"
	case http.StatusGatewayTimeout:
		return "gateway_timeout"
	default:
		return "internal_error"
	}
}

func writeProblemReq(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	if code == "" {
		code = defaultProblemCode(status)
	}
	writeProblemWithErrors(w, r, status, code, detail, nil)
}

func writeValidationProblem(w http.ResponseWriter, r *http.Request, detail string, issues []config.ValidationIssue) {
	writeProblemWithErrors(w, r, http.StatusUnprocessableEntity, "validation_failed", detail, issues)
}

func writeProblemWithErrors(w http.ResponseWriter, r *http.Request, status int, code, detail string, issues []config.ValidationIssue) {
	if code == "" {
		code = defaultProblemCode(status)
	}
	reqID := ""
	if r != nil {
		reqID = RequestIDFromContext(r.Context())
	}
	p := ProblemDetails{
		Type:      "https://shinken.dev/problems/" + code,
		Title:     http.StatusText(status),
		Status:    status,
		Detail:    detail,
		Code:      code,
		RequestID: reqID,
		Errors:    issues,
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p) //nolint:errcheck // best-effort HTTP problem response write after status sent
}

func (s *Server) writeInternalError(w http.ResponseWriter, r *http.Request, msg string, err error) {
	reqID := ""
	path := ""
	if r != nil {
		reqID = RequestIDFromContext(r.Context())
		path = r.URL.Path
	}
	s.logger.Error(msg, "request_id", reqID, "path", path, "err", err)
	writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
}

func (s *Server) writeBadGatewayError(w http.ResponseWriter, r *http.Request, msg string, err error) {
	reqID := ""
	path := ""
	if r != nil {
		reqID = RequestIDFromContext(r.Context())
		path = r.URL.Path
	}
	s.logger.Warn(msg, "request_id", reqID, "path", path, "err", err)
	writeProblemReq(w, r, http.StatusBadGateway, "upstream_unavailable", "upstream cluster daemon unavailable")
}

func (s *Server) audit(ctx context.Context, actor, action, target string, details json.RawMessage) {
	if s.historyStore == nil {
		return
	}
	if err := s.historyStore.AppendAudit(ctx, actor, action, target, details); err != nil {
		s.logger.Warn("audit log append failed",
			"request_id", RequestIDFromContext(ctx),
			"actor", actor,
			"action", action,
			"target", target,
			"err", err,
		)
	}
}

func encodeCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(offset)))
}

func decodeCursor(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, errors.New("invalid cursor")
	}
	s := string(b)
	if !strings.HasPrefix(s, "o:") {
		return 0, errors.New("invalid cursor")
	}
	n, err := strconv.Atoi(strings.TrimPrefix(s, "o:"))
	if err != nil || n < 0 {
		return 0, errors.New("invalid cursor")
	}
	return n, nil
}

func parsePaginationParams(r *http.Request, defaultLim int) (limit, offset int, err error) {
	if defaultLim <= 0 {
		defaultLim = defaultPageLimit
	}
	q := r.URL.Query()
	limit = defaultLim
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		parsed, pErr := strconv.Atoi(rawLim)
		if pErr != nil || parsed <= 0 {
			return 0, 0, errors.New("limit must be a positive integer")
		}
		if parsed > maxPageLimit {
			parsed = maxPageLimit
		}
		limit = parsed
	}
	if rawCursor := strings.TrimSpace(q.Get("cursor")); rawCursor != "" {
		parsed, cErr := decodeCursor(rawCursor)
		if cErr != nil {
			return 0, 0, errors.New("invalid cursor parameter")
		}
		offset = parsed
	} else if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		parsed, oErr := strconv.Atoi(rawOffset)
		if oErr != nil || parsed < 0 {
			return 0, 0, errors.New("offset must be a non-negative integer")
		}
		offset = parsed
	}
	return limit, offset, nil
}

func writePrePaginatedJSON[T any](w http.ResponseWriter, r *http.Request, page []T, total, limit, offset int) {
	writePrePaginatedJSONOpt(w, r, page, total, limit, offset, true)
}

func writePrePaginatedJSONOpt[T any](w http.ResponseWriter, r *http.Request, page []T, total, limit, offset int, emitCursor bool) {
	if page == nil {
		page = []T{}
	}
	var nextCursor string
	if emitCursor && offset+len(page) < total {
		nextCursor = encodeCursor(offset + len(page))
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	if nextCursor != "" {
		w.Header().Set("X-Next-Cursor", nextCursor)
	}
	envParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("envelope")))
	if envParam == "true" || envParam == "1" {
		resp := map[string]any{
			"items": page,
			"total": total,
			"limit": limit,
		}
		if nextCursor != "" {
			resp["next_cursor"] = nextCursor
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func writeKeysetJSON[T any](w http.ResponseWriter, r *http.Request, items []T, nextCursor string, total int, hasTotal bool, limit int) {
	if items == nil {
		items = []T{}
	}
	if hasTotal {
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
	}
	if nextCursor != "" {
		w.Header().Set("X-Next-Cursor", nextCursor)
	}
	envParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("envelope")))
	if envParam == "true" || envParam == "1" {
		resp := map[string]any{
			"items": items,
			"limit": limit,
		}
		if hasTotal {
			resp["total"] = total
		}
		if nextCursor != "" {
			resp["next_cursor"] = nextCursor
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func isInvalidCursorErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, store.ErrValidation) || strings.Contains(strings.ToLower(err.Error()), "cursor")
}

func parseLimitParam(r *http.Request, defaultLim int) (int, error) {
	return parseLimitParamMax(r, defaultLim, maxPageLimit)
}

func parseLimitParamMax(r *http.Request, defaultLim, maxLim int) (int, error) {
	if defaultLim <= 0 {
		defaultLim = defaultPageLimit
	}
	if maxLim <= 0 {
		maxLim = maxPageLimit
	}
	rawLim := strings.TrimSpace(r.URL.Query().Get("limit"))
	if rawLim == "" {
		return defaultLim, nil
	}
	parsed, err := strconv.Atoi(rawLim)
	if err != nil || parsed <= 0 {
		return 0, errors.New("limit must be a positive integer")
	}
	if parsed > maxLim {
		parsed = maxLim
	}
	return parsed, nil
}

// parseRelativeDuration parses standard Go durations plus day/week suffixes ("7d", "30d", "90d", "2w").
func parseRelativeDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n <= 0 {
			return 0, errors.New("invalid day duration")
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	if strings.HasSuffix(s, "w") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "w"))
		if err != nil || n <= 0 {
			return 0, errors.New("invalid week duration")
		}
		return time.Duration(n) * 7 * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

// writePaginatedJSON applies optional ?limit=, ?cursor=/offset=, and ?envelope=true
// pagination while preserving default JSON array responses for existing clients.
func writePaginatedJSON[T any](w http.ResponseWriter, r *http.Request, items []T, defaultLim int) {
	limit, offset, err := parsePaginationParams(r, defaultLim)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	total := len(items)
	var page []T
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = items[offset:end]
	}
	writePrePaginatedJSON(w, r, page, total, limit, offset)
}
