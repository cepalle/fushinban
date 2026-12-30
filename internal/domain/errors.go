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
	// ErrProcessFileSource refuses PROCESS_FILE where the file it names cannot be trusted or read.
	ErrProcessFileSource = errors.New("PROCESS_FILE is only accepted from the command file of a Receiver")
)

// ValidationIssue describes a configuration parsing, resolution, or validation diagnostic.
type ValidationIssue struct {
	Severity string `json:"severity"` // "error" | "warning"
	Object   string `json:"object"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}
