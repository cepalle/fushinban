// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "time"

// Clone returns a deep copy of Realm.
func (r Realm) Clone() Realm {
	cp := r
	cp.RealmMembers = cloneStrings(r.RealmMembers)
	return cp
}

// Clone returns a deep copy of SatelliteConfig.
func (s SatelliteConfig) Clone() SatelliteConfig {
	cp := s
	cp.Modules = cloneStrings(s.Modules)
	return cp
}

// Clone returns a deep copy of CheckRequest.
func (r CheckRequest) Clone() CheckRequest {
	cp := r
	cp.CommandArgs = cloneStrings(r.CommandArgs)
	return cp
}

// Clone returns a deep copy of NotificationRequest.
func (r NotificationRequest) Clone() NotificationRequest {
	cp := r
	cp.CommandArgs = cloneStrings(r.CommandArgs)
	return cp
}

// Clone returns a deep copy of Acknowledgement.
func (a Acknowledgement) Clone() Acknowledgement {
	cp := a
	cp.ExpiresAt = cloneTime(a.ExpiresAt)
	return cp
}

// Clone returns a deep copy of Host with all slices and maps independently allocated.
func (h Host) Clone() Host {
	cp := h
	cp.Parents = cloneStrings(h.Parents)
	cp.HostGroups = cloneStrings(h.HostGroups)
	cp.NotificationOptions = cloneStrings(h.NotificationOptions)
	cp.Contacts = cloneStrings(h.Contacts)
	cp.ContactGroups = cloneStrings(h.ContactGroups)
	cp.CheckModulations = cloneStrings(h.CheckModulations)
	cp.ResultModulations = cloneStrings(h.ResultModulations)
	cp.BIModulations = cloneStrings(h.BIModulations)
	cp.MacroModulations = cloneStrings(h.MacroModulations)
	cp.Triggers = cloneStrings(h.Triggers)
	cp.CustomVars = cloneMap(h.CustomVars)
	return cp
}

// Clone returns a deep copy of Service with all slices and maps independently allocated.
func (s Service) Clone() Service {
	cp := s
	cp.ServiceGroups = cloneStrings(s.ServiceGroups)
	cp.NotificationOptions = cloneStrings(s.NotificationOptions)
	cp.Contacts = cloneStrings(s.Contacts)
	cp.ContactGroups = cloneStrings(s.ContactGroups)
	cp.CheckModulations = cloneStrings(s.CheckModulations)
	cp.ResultModulations = cloneStrings(s.ResultModulations)
	cp.BIModulations = cloneStrings(s.BIModulations)
	cp.MacroModulations = cloneStrings(s.MacroModulations)
	cp.Triggers = cloneStrings(s.Triggers)
	cp.CustomVars = cloneMap(s.CustomVars)
	return cp
}

// Clone returns a deep copy of Contact.
func (c Contact) Clone() Contact {
	cp := c
	cp.HostNotificationOptions = cloneStrings(c.HostNotificationOptions)
	cp.ServiceNotificationOptions = cloneStrings(c.ServiceNotificationOptions)
	cp.HostNotificationCommands = cloneStrings(c.HostNotificationCommands)
	cp.ServiceNotificationCommands = cloneStrings(c.ServiceNotificationCommands)
	cp.NotificationWays = cloneStrings(c.NotificationWays)
	cp.ContactGroups = cloneStrings(c.ContactGroups)
	cp.CustomVars = cloneMap(c.CustomVars)
	return cp
}

// Clone returns a deep copy of NotificationWay.
func (n NotificationWay) Clone() NotificationWay {
	cp := n
	cp.HostNotificationOptions = cloneStrings(n.HostNotificationOptions)
	cp.ServiceNotificationOptions = cloneStrings(n.ServiceNotificationOptions)
	cp.HostNotificationCommands = cloneStrings(n.HostNotificationCommands)
	cp.ServiceNotificationCommands = cloneStrings(n.ServiceNotificationCommands)
	return cp
}

// Clone returns a deep copy of ContactGroup.
func (g ContactGroup) Clone() ContactGroup {
	cp := g
	cp.Members = cloneStrings(g.Members)
	return cp
}

// Clone returns a deep copy of HostGroup.
func (g HostGroup) Clone() HostGroup {
	cp := g
	cp.Members = cloneStrings(g.Members)
	return cp
}

// Clone returns a deep copy of ServiceGroup.
func (g ServiceGroup) Clone() ServiceGroup {
	cp := g
	if len(g.Members) > 0 {
		cp.Members = make([]ServiceKey, len(g.Members))
		copy(cp.Members, g.Members)
	} else {
		cp.Members = nil
	}
	return cp
}

// Clone returns a deep copy of DateException.
func (e DateException) Clone() DateException {
	cp := e
	cp.Ranges = cloneTimeRanges(e.Ranges)
	return cp
}

// Clone returns a deep copy of TimePeriod.
func (t TimePeriod) Clone() TimePeriod {
	cp := t
	if len(t.Weekdays) > 0 {
		cp.Weekdays = make(map[time.Weekday][]TimeRange, len(t.Weekdays))
		for wd, ranges := range t.Weekdays {
			cp.Weekdays[wd] = cloneTimeRanges(ranges)
		}
	} else {
		cp.Weekdays = nil
	}
	if len(t.Exceptions) > 0 {
		cp.Exceptions = make([]DateException, len(t.Exceptions))
		for i, exc := range t.Exceptions {
			cp.Exceptions[i] = exc.Clone()
		}
	} else {
		cp.Exceptions = nil
	}
	cp.Exclude = cloneStrings(t.Exclude)
	return cp
}

// Clone returns a deep copy of HostDependency.
func (d HostDependency) Clone() HostDependency {
	cp := d
	cp.ExecutionFailureCriteria = cloneStrings(d.ExecutionFailureCriteria)
	cp.NotificationFailureCriteria = cloneStrings(d.NotificationFailureCriteria)
	return cp
}

// Clone returns a deep copy of ServiceDependency.
func (d ServiceDependency) Clone() ServiceDependency {
	cp := d
	cp.ExecutionFailureCriteria = cloneStrings(d.ExecutionFailureCriteria)
	cp.NotificationFailureCriteria = cloneStrings(d.NotificationFailureCriteria)
	return cp
}

// Clone returns a deep copy of HostEscalation.
func (e HostEscalation) Clone() HostEscalation {
	cp := e
	cp.EscalationOptions = cloneStrings(e.EscalationOptions)
	cp.Contacts = cloneStrings(e.Contacts)
	cp.ContactGroups = cloneStrings(e.ContactGroups)
	return cp
}

// Clone returns a deep copy of ServiceEscalation.
func (e ServiceEscalation) Clone() ServiceEscalation {
	cp := e
	cp.EscalationOptions = cloneStrings(e.EscalationOptions)
	cp.Contacts = cloneStrings(e.Contacts)
	cp.ContactGroups = cloneStrings(e.ContactGroups)
	return cp
}

// Clone returns a deep copy of ResultModulation.
func (m ResultModulation) Clone() ResultModulation {
	cp := m
	cp.ExitCodesMatch = cloneInts(m.ExitCodesMatch)
	return cp
}

// Clone returns a deep copy of MacroModulation.
func (m MacroModulation) Clone() MacroModulation {
	cp := m
	cp.Macros = cloneMap(m.Macros)
	return cp
}

// Clone returns a deep copy of DiscoveryRule.
func (r DiscoveryRule) Clone() DiscoveryRule {
	cp := r
	cp.MatchesPorts = cloneInts(r.MatchesPorts)
	cp.AddHostGroups = cloneStrings(r.AddHostGroups)
	cp.AddServices = cloneStrings(r.AddServices)
	return cp
}

// Clone returns a deep copy of RealmConfigSlice so no two consumers share
// mutable backing slices or maps.
func (r RealmConfigSlice) Clone() RealmConfigSlice {
	cp := r

	if len(r.Hosts) > 0 {
		cp.Hosts = make([]Host, len(r.Hosts))
		for i, h := range r.Hosts {
			cp.Hosts[i] = h.Clone()
		}
	} else {
		cp.Hosts = nil
	}

	if len(r.Services) > 0 {
		cp.Services = make([]Service, len(r.Services))
		for i, s := range r.Services {
			cp.Services[i] = s.Clone()
		}
	} else {
		cp.Services = nil
	}

	if len(r.Commands) > 0 {
		cp.Commands = make([]Command, len(r.Commands))
		copy(cp.Commands, r.Commands)
	} else {
		cp.Commands = nil
	}

	if len(r.Contacts) > 0 {
		cp.Contacts = make([]Contact, len(r.Contacts))
		for i, c := range r.Contacts {
			cp.Contacts[i] = c.Clone()
		}
	} else {
		cp.Contacts = nil
	}

	if len(r.ContactGroups) > 0 {
		cp.ContactGroups = make([]ContactGroup, len(r.ContactGroups))
		for i, cg := range r.ContactGroups {
			cp.ContactGroups[i] = cg.Clone()
		}
	} else {
		cp.ContactGroups = nil
	}

	if len(r.HostGroups) > 0 {
		cp.HostGroups = make([]HostGroup, len(r.HostGroups))
		for i, hg := range r.HostGroups {
			cp.HostGroups[i] = hg.Clone()
		}
	} else {
		cp.HostGroups = nil
	}

	if len(r.ServiceGroups) > 0 {
		cp.ServiceGroups = make([]ServiceGroup, len(r.ServiceGroups))
		for i, sg := range r.ServiceGroups {
			cp.ServiceGroups[i] = sg.Clone()
		}
	} else {
		cp.ServiceGroups = nil
	}

	if len(r.TimePeriods) > 0 {
		cp.TimePeriods = make([]TimePeriod, len(r.TimePeriods))
		for i, tp := range r.TimePeriods {
			cp.TimePeriods[i] = tp.Clone()
		}
	} else {
		cp.TimePeriods = nil
	}

	if len(r.HostDependencies) > 0 {
		cp.HostDependencies = make([]HostDependency, len(r.HostDependencies))
		for i, d := range r.HostDependencies {
			cp.HostDependencies[i] = d.Clone()
		}
	} else {
		cp.HostDependencies = nil
	}

	if len(r.ServiceDependencies) > 0 {
		cp.ServiceDependencies = make([]ServiceDependency, len(r.ServiceDependencies))
		for i, d := range r.ServiceDependencies {
			cp.ServiceDependencies[i] = d.Clone()
		}
	} else {
		cp.ServiceDependencies = nil
	}

	if len(r.HostEscalations) > 0 {
		cp.HostEscalations = make([]HostEscalation, len(r.HostEscalations))
		for i, e := range r.HostEscalations {
			cp.HostEscalations[i] = e.Clone()
		}
	} else {
		cp.HostEscalations = nil
	}

	if len(r.ServiceEscalations) > 0 {
		cp.ServiceEscalations = make([]ServiceEscalation, len(r.ServiceEscalations))
		for i, e := range r.ServiceEscalations {
			cp.ServiceEscalations[i] = e.Clone()
		}
	} else {
		cp.ServiceEscalations = nil
	}

	if len(r.CheckModulations) > 0 {
		cp.CheckModulations = make([]CheckModulation, len(r.CheckModulations))
		copy(cp.CheckModulations, r.CheckModulations)
	} else {
		cp.CheckModulations = nil
	}

	if len(r.ResultModulations) > 0 {
		cp.ResultModulations = make([]ResultModulation, len(r.ResultModulations))
		for i, m := range r.ResultModulations {
			cp.ResultModulations[i] = m.Clone()
		}
	} else {
		cp.ResultModulations = nil
	}

	if len(r.BIModulations) > 0 {
		cp.BIModulations = make([]BusinessImpactModulation, len(r.BIModulations))
		copy(cp.BIModulations, r.BIModulations)
	} else {
		cp.BIModulations = nil
	}

	if len(r.MacroModulations) > 0 {
		cp.MacroModulations = make([]MacroModulation, len(r.MacroModulations))
		for i, m := range r.MacroModulations {
			cp.MacroModulations[i] = m.Clone()
		}
	} else {
		cp.MacroModulations = nil
	}

	if len(r.DiscoveryRules) > 0 {
		cp.DiscoveryRules = make([]DiscoveryRule, len(r.DiscoveryRules))
		for i, dr := range r.DiscoveryRules {
			cp.DiscoveryRules[i] = dr.Clone()
		}
	} else {
		cp.DiscoveryRules = nil
	}

	if len(r.NotificationWays) > 0 {
		cp.NotificationWays = make([]NotificationWay, len(r.NotificationWays))
		for i, nw := range r.NotificationWays {
			cp.NotificationWays[i] = nw.Clone()
		}
	} else {
		cp.NotificationWays = nil
	}

	if len(r.Triggers) > 0 {
		cp.Triggers = make([]Trigger, len(r.Triggers))
		copy(cp.Triggers, r.Triggers)
	} else {
		cp.Triggers = nil
	}

	cp.UserMacros = cloneMap(r.UserMacros)
	return cp
}

func cloneTimeRanges(in []TimeRange) []TimeRange {
	if len(in) == 0 {
		return nil
	}
	out := make([]TimeRange, len(in))
	copy(out, in)
	return out
}
