// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

// sseEventTarget holds pre-extracted contact-scope routing metadata for a
// recorded SSE event. Extracted once in sseHub.Record before JSON marshaling so
// fan-out and replay filter per client in O(1) without per-client json.Unmarshal.
// Zero value fails closed for every scoped caller.
type sseEventTarget struct {
	unscoped  bool
	isObject  bool
	isContact bool
	objType   domain.ObjectType
	host      string
	service   string
	contact   string
}

// extractSSEEventTarget parses contact-scope routing metadata from ev once,
// failing closed (zero sseEventTarget) on unknown event types or malformed JSON.
func extractSSEEventTarget(ev domain.StreamEvent) sseEventTarget {
	kind := domain.BrokType(ev.Type)
	switch kind {
	case domain.BrokInitialSync, domain.BrokDaemonStatus, domain.BrokConfigSnapshot, resyncObjectEvent:
		// About the installation, not about monitored objects.
		return sseEventTarget{unscoped: true}
	case domain.BrokHostStatus:
		var d struct {
			Name string `json:"name"`
		}
		if len(ev.Data) == 0 || json.Unmarshal(ev.Data, &d) != nil {
			return sseEventTarget{}
		}
		return sseEventTarget{
			isObject: true,
			objType:  domain.ObjectHost,
			host:     d.Name,
		}
	case domain.BrokServiceStatus:
		var d struct {
			HostName    string `json:"host_name"`
			Description string `json:"description"`
		}
		if len(ev.Data) == 0 || json.Unmarshal(ev.Data, &d) != nil {
			return sseEventTarget{}
		}
		return sseEventTarget{
			isObject: true,
			objType:  domain.ObjectService,
			host:     d.HostName,
			service:  d.Description,
		}
	case domain.BrokStateHistory, domain.BrokPerfdata, domain.BrokDowntime, domain.BrokAcknowledgement,
		domain.BrokComment, domain.BrokNotification, domain.BrokRuntimeOverride:
		var d struct {
			ObjectType  domain.ObjectType `json:"object_type"`
			HostName    string            `json:"host_name"`
			ServiceDesc string            `json:"service_desc"`
		}
		if len(ev.Data) == 0 || json.Unmarshal(ev.Data, &d) != nil {
			return sseEventTarget{}
		}
		return sseEventTarget{
			isObject: true,
			objType:  d.ObjectType,
			host:     d.HostName,
			service:  d.ServiceDesc,
		}
	case domain.BrokContactDowntime:
		var d struct {
			ContactName string `json:"contact_name"`
		}
		if len(ev.Data) == 0 || json.Unmarshal(ev.Data, &d) != nil {
			return sseEventTarget{}
		}
		return sseEventTarget{
			isContact: true,
			contact:   d.ContactName,
		}
	default:
		// Unknown, internal, or unroutable event types fail closed for scoped callers.
		return sseEventTarget{}
	}
}

// eventInScope reports whether an SSE event with pre-extracted target metadata
// may be sent to a caller with scope. Events without valid routing metadata are
// held back for contact-scoped callers.
func eventInScope(scope *catalog.Scope, target sseEventTarget) bool {
	if scope.Unrestricted() {
		return true
	}
	if target.unscoped {
		return true
	}
	if target.isContact {
		return target.contact != "" && target.contact == scope.Contact()
	}
	if target.isObject {
		return scope.Allows(target.objType, target.host, target.service)
	}
	return false
}
