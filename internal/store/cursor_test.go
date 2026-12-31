// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"errors"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Clients keep cursors between two versions of shinken-go: their format must not change.
func TestCursorsKeepTheirFormat(t *testing.T) {
	host := domain.HostStatus{Name: "wéb-01", EffectiveBusinessImpact: 4, State: domain.HostDown}
	service := domain.ServiceStatus{HostName: "wéb-01", Description: "Disk /", EffectiveBusinessImpact: 3, State: domain.ServiceCritical}
	entry := HistoryCursor{time.Date(2026, 3, 4, 5, 6, 7, 890, time.FixedZone("", 3600)), 42}

	for _, tc := range []struct{ name, got, want string }{
		{"host by name", EncodeHostCursor("", &host), "eyJzIjoibmFtZSIsImkiOjQsInQiOjEsIm4iOiJ3w6liLTAxIn0"},
		{"host by impact", EncodeHostCursor("impact", &host), "eyJzIjoiaW1wYWN0IiwiaSI6NCwidCI6MSwibiI6InfDqWItMDEifQ"},
		{"host, unknown order", EncodeHostCursor("bogus", &host), "eyJzIjoibmFtZSIsImkiOjQsInQiOjEsIm4iOiJ3w6liLTAxIn0"},
		{"service by state", EncodeServiceCursor("state", &service), "eyJzIjoic3RhdGUiLCJpIjozLCJ0IjoyLCJoIjoid8OpYi0wMSIsImQiOiJEaXNrIC8ifQ"},
		{"history", EncodeHistoryCursor(entry), "eyJ0IjoiMjAyNi0wMy0wNFQwNDowNjowNy4wMDAwMDA4OVoiLCJpIjo0Mn0"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, tc.got, tc.want)
		}
	}

	h, err := DecodeHostCursor(EncodeHostCursor("impact", &host), "impact")
	if want := (HostCursor{"impact", 4, 1, "wéb-01"}); err != nil || h != want {
		t.Errorf("host: %+v, %v", h, err)
	}
	s, err := DecodeServiceCursor(EncodeServiceCursor("state", &service), "state")
	if want := (ServiceCursor{"state", 3, 2, "wéb-01", "Disk /"}); err != nil || s != want {
		t.Errorf("service: %+v, %v", s, err)
	}
	e, err := DecodeHistoryCursor(EncodeHistoryCursor(entry))
	if err != nil || !e.OccurredAt.Equal(entry.OccurredAt) || e.ID != entry.ID {
		t.Errorf("history: %+v, %v", e, err)
	}
}

func TestInvalidCursorsAreRefused(t *testing.T) {
	byName := EncodeHostCursor("name", &domain.HostStatus{Name: "h"})
	for name, decode := range map[string]func() error{
		"not base64":     func() error { _, err := DecodeHostCursor("!!", ""); return err },
		"not JSON":       func() error { _, err := DecodeServiceCursor("AAAA", ""); return err },
		"another order":  func() error { _, err := DecodeHostCursor(byName, "impact"); return err },
		"without a date": func() error { _, err := DecodeHistoryCursor("e30"); return err },
	} {
		if err := decode(); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: got %v, want ErrValidation", name, err)
		}
	}
}

func TestCutPage(t *testing.T) {
	cursor := func(s *string) string { return "after " + *s }
	for _, tc := range []struct {
		limit, kept int
		next        string
	}{{0, 3, ""}, {2, 2, "after b"}, {3, 3, ""}, {4, 3, ""}} {
		page, next := CutPage([]string{"a", "b", "c"}, tc.limit, cursor)
		if len(page) != tc.kept || next != tc.next {
			t.Errorf("limit %d: got %v, %q", tc.limit, page, next)
		}
	}
}
