// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave1_NthWeekdaySkipInterval(t *testing.T) {
	exc1, err := ParseException("monday 1 september / 2", "09:00-17:00")
	if err != nil {
		t.Fatalf("ParseException(monday 1 september / 2): %v", err)
	}
	if exc1.SkipInterval != 2 {
		t.Fatalf("SkipInterval = %d, want 2", exc1.SkipInterval)
	}
	tp := domain.TimePeriod{Name: "tp1", Exceptions: []domain.DateException{exc1}}
	ev := NewEvaluator([]domain.TimePeriod{tp})
	// 2026-09-07 is the 1st Monday of September 2026.
	if !ev.IsActive("tp1", time.Date(2026, time.September, 7, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-09-07 10:00 active")
	}
	if ev.IsActive("tp1", time.Date(2026, time.September, 8, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-09-08 10:00 inactive (skip=2)")
	}
	if !ev.IsActive("tp1", time.Date(2026, time.September, 9, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-09-09 10:00 active (skip=2)")
	}

	exc2, err := ParseException("monday 1 / 2", "09:00-17:00")
	if err != nil {
		t.Fatalf("ParseException(monday 1 / 2): %v", err)
	}
	tp2 := domain.TimePeriod{Name: "tp2", Exceptions: []domain.DateException{exc2}}
	ev2 := NewEvaluator([]domain.TimePeriod{tp2})
	// 2026-10-05 is the 1st Monday of October 2026.
	if !ev2.IsActive("tp2", time.Date(2026, time.October, 5, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-10-05 10:00 active")
	}
	if ev2.IsActive("tp2", time.Date(2026, time.October, 6, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-10-06 10:00 inactive (skip=2)")
	}
	if !ev2.IsActive("tp2", time.Date(2026, time.October, 7, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("expected 2026-10-07 10:00 active (skip=2)")
	}
}
