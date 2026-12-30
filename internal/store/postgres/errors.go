// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cepalle/shinken-go/internal/store"
)

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

func isLongOutputDictFKViolation(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		return false
	}
	return pgErr.ConstraintName == "fk_host_states_long_output_dict" ||
		pgErr.ConstraintName == "fk_service_states_long_output_dict" ||
		strings.Contains(pgErr.ConstraintName, "long_output_dict")
}

func isPartitionMissingError(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		return false
	}
	return strings.Contains(strings.ToLower(pgErr.Message), "no partition of relation")
}

func isTransientPGSQLState(code string) bool {
	if strings.HasPrefix(code, "08") || strings.HasPrefix(code, "53") {
		return true
	}
	switch code {
	case "40001", // serialization_failure
		"40P01", // deadlock_detected
		"55P03", // lock_not_available
		"57P01", // admin_shutdown
		"57P02", // crash_shutdown
		"57P03": // cannot_connect_now
		return true
	default:
		return false
	}
}

// mapPGError classifies PostgreSQL driver and SQLSTATE errors into canonical store
// sentinels so callers can distinguish validation errors (23514 -> ErrValidation) and
// retryable transient failures (connection/deadlock/serialization/lock/overload -> ErrTransient).
func mapPGError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, store.ErrValidation) || errors.Is(err, store.ErrConflict) ||
		errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrTransient) ||
		errors.Is(err, store.ErrLastAdmin) || errors.Is(err, store.ErrStaleEpoch) ||
		errors.Is(err, store.ErrLeaseNotHeld) || errors.Is(err, store.ErrNotOwner) ||
		errors.Is(err, store.ErrLongOutputDesync) {
		return err
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23514":
			return fmt.Errorf("%w: %w", store.ErrValidation, err)
		case "23503", "23505":
			return fmt.Errorf("%w: %w", store.ErrConflict, err)
		}
		if isTransientPGSQLState(pgErr.Code) {
			return fmt.Errorf("%w: %w", store.ErrTransient, err)
		}
		return err
	}

	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return fmt.Errorf("%w: %w", store.ErrTransient, err)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: %w", store.ErrTransient, err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return fmt.Errorf("%w: %w", store.ErrTransient, err)
	}
	return err
}
