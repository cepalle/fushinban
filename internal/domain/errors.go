// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "errors"

// Typed sentinel errors shared across domain, config, and service layers.
var (
	ErrNotFound      = errors.New("not found")
	ErrConflict      = errors.New("conflict")
	ErrValidation    = errors.New("validation failed")
	ErrUnauthorized  = errors.New("unauthorized")
	ErrForbidden     = errors.New("forbidden")
	ErrInvalidConfig = errors.New("invalid configuration")
)

// ValidationIssue describes a configuration parsing, resolution, or validation diagnostic.
type ValidationIssue struct {
	Severity string `json:"severity"` // "error" | "warning"
	Object   string `json:"object"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}
