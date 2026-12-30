// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"fmt"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// PrepareDowntime checks a downtime and gives it the form every backend stores.
func PrepareDowntime(d domain.Downtime, now time.Time) (domain.Downtime, error) {
	if !d.EndTime.After(d.StartTime) {
		return d, fmt.Errorf("%w: downtime end_time must be after start_time", ErrValidation)
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	// Schedulers older than flexible downtimes do not say that theirs are fixed.
	d.Fixed = !d.Flexible()
	if d.StartedAt != nil {
		started := *d.StartedAt
		d.StartedAt = &started
	}
	return d, nil
}

// PrepareOverride checks a runtime override and gives it the form every backend stores.
func PrepareOverride(o domain.RuntimeOverride, now time.Time) (domain.RuntimeOverride, error) {
	if o.Attribute == "" {
		return o, fmt.Errorf("%w: runtime override without attribute", ErrValidation)
	}
	named := o.HostName
	switch o.Scope {
	case domain.ScopeProgram:
		named = string(o.Scope)
	case domain.ScopeContact:
		named = o.ContactName
	default:
	}
	if named == "" {
		return o, fmt.Errorf("%w: runtime override of %s names no object", ErrValidation, o.Attribute)
	}
	if o.UpdatedAt.IsZero() {
		o.UpdatedAt = now
	}
	return o, nil
}
