// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// macros gives the value of the macros in the notes and the addresses of objects. Those of the
// resource file, which may be secrets, stay as they are.
type macros struct{ macro.Context }

// macros is about a host or a service, or about none when st is nil.
func (s *Site) macros(st *domain.ServiceStatus) *macros {
	m := &macros{macro.Context{
		GlobalSettings: &s.settings, DateFormat: s.DateFormat, Location: s.Now.Location(), Now: s.Now, ProgramStartTime: s.Started,
	}}
	if st != nil {
		if m.HostStatus = s.hosts[st.HostName]; m.HostStatus == nil { // out of reach
			m.HostStatus = &domain.HostStatus{Name: st.HostName}
		}
		if st.Description != "" {
			m.ServiceStatus = st
		}
	}
	return m
}

// text returns the value of a macro, with that of the macros in it: encoded, in an address.
func (m *macros) text(name string) string { return macro.Resolve("$"+name+"$", m.Context) }

// notesMacro returns the name of a macro of a host or of a service.
func notesMacro(isHost bool, name string) string {
	if isHost {
		return "HOST" + name
	}
	return "SERVICE" + name
}
