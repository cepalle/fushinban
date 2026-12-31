// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// ResolveBusinessRule replaces the macros of the rule of a host, or of a service when it is not
// nil.
func ResolveBusinessRule(host *domain.Host, service *domain.Service, userMacros map[string]string) string {
	raw := host.BPRule
	if service != nil {
		raw = service.BPRule
	}
	if !strings.ContainsRune(raw, '$') {
		return raw
	}
	return Resolve(raw, Context{Host: host, Service: service, UserMacros: userMacros})
}
