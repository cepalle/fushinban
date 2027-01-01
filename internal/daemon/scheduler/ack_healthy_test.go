// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"errors"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

// An acknowledgement put on a healthy object would stay there and silence its next outage.
func TestScheduler_AcknowledgingAHealthyObjectIsRefused(t *testing.T) {
	for name, key := range map[string]checkKey{"host": hostH, "service": svcS} {
		t.Run(name, func(t *testing.T) {
			s, _ := newLoadedScheduler(t, testNow, oneOfEach(domain.GlobalSettings{}), nil)
			ack := domain.ExternalCommand{
				Kind: domain.CmdAcknowledge, ObjectType: key.objectType, HostName: key.hostName, ServiceDesc: key.svcDesc,
				Author: "ops", Comment: "on it", Sticky: true,
			}
			acknowledged := func() bool {
				if key.objectType == domain.ObjectHost {
					return s.hosts[key.hostName].Acknowledged
				}
				return s.svcs[key.service()].Acknowledged
			}

			if err := s.ExecuteCommand(ack); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("acknowledging a pending object: %v, want a validation error", err)
			}
			mustExecute(t, s, result(key, 0, "OK"))
			if err := s.ExecuteCommand(ack); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("acknowledging a healthy object: %v, want a validation error", err)
			}
			if acknowledged() {
				t.Fatal("the refused acknowledgement was kept")
			}

			mustExecute(t, s, result(key, 2, "broken"))
			if acknowledged() {
				t.Fatal("the new problem is already acknowledged")
			}
			mustExecute(t, s, ack)
			if !acknowledged() {
				t.Fatal("the acknowledgement of a real problem was not kept")
			}
		})
	}
}
