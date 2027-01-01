// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"encoding/json"
	"maps"
	"time"
)

// CloneStrings returns a deep copy of in, preserving nil vs empty non-nil slices.
func CloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// CloneInts returns a deep copy of in, preserving nil vs empty non-nil slices.
func CloneInts(in []int) []int {
	if in == nil {
		return nil
	}
	out := make([]int, len(in))
	copy(out, in)
	return out
}

// CloneStringMap returns a deep copy of in, preserving nil vs empty non-nil maps.
func CloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

// ClonePerfMetrics returns a deep copy of in, preserving nil vs empty non-nil slices.
func ClonePerfMetrics(in []PerfMetric) []PerfMetric {
	if in == nil {
		return nil
	}
	out := make([]PerfMetric, len(in))
	for i, m := range in {
		cp := m
		cp.Warn = cloneFloat(m.Warn)
		cp.Crit = cloneFloat(m.Crit)
		cp.Min = cloneFloat(m.Min)
		cp.Max = cloneFloat(m.Max)
		out[i] = cp
	}
	return out
}

// CloneTimePtr returns a deep copy of t, or nil if t is nil.
func CloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	return new(*t)
}

// CloneBoolPtr returns a deep copy of b, or nil if b is nil.
func CloneBoolPtr(b *bool) *bool {
	if b == nil {
		return nil
	}
	return new(*b)
}

// CloneIntPtr returns a deep copy of v, or nil if v is nil.
func CloneIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	return new(*v)
}

// CloneIntMap returns a deep copy of in, preserving nil vs empty non-nil maps.
func CloneIntMap(in map[int]int) map[int]int {
	if in == nil {
		return nil
	}
	out := make(map[int]int, len(in))
	maps.Copy(out, in)
	return out
}

func cloneRawJSON(in json.RawMessage) json.RawMessage {
	if in == nil {
		return nil
	}
	out := make(json.RawMessage, len(in))
	copy(out, in)
	return out
}

func cloneSlice[T any](in []T) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	copy(out, in)
	return out
}

func cloneSliceFunc[T any](in []T, fn func(T) T) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	for i, v := range in {
		out[i] = fn(v)
	}
	return out
}

// Clone returns a deep copy of Realm.
func (r Realm) Clone() Realm {
	cp := r
	cp.RealmMembers = CloneStrings(r.RealmMembers)
	return cp
}

// Clone returns a deep copy of SatelliteConfig.
func (s SatelliteConfig) Clone() SatelliteConfig {
	cp := s
	cp.Modules = CloneStrings(s.Modules)
	cp.PollerTags = CloneStrings(s.PollerTags)
	cp.ReactionnerTags = CloneStrings(s.ReactionnerTags)
	return cp
}

// Clone returns a deep copy of CheckRequest.
func (r CheckRequest) Clone() CheckRequest {
	cp := r
	cp.CommandArgs = CloneStrings(r.CommandArgs)
	cp.Env = CloneStringMap(r.Env)
	return cp
}

// Clone returns a deep copy of CheckResult.
func (r CheckResult) Clone() CheckResult {
	cp := r
	cp.Perfdata = ClonePerfMetrics(r.Perfdata)
	return cp
}

// Clone returns a deep copy of NotificationRequest.
func (r NotificationRequest) Clone() NotificationRequest {
	cp := r
	cp.CommandArgs = CloneStrings(r.CommandArgs)
	cp.Env = CloneStringMap(r.Env)
	return cp
}

// Clone returns a deep copy of Downtime.
func (d Downtime) Clone() Downtime {
	cp := d
	cp.StartedAt = CloneTimePtr(d.StartedAt)
	return cp
}

// Clone returns a deep copy of Acknowledgement.
func (a Acknowledgement) Clone() Acknowledgement {
	cp := a
	cp.ExpiresAt = CloneTimePtr(a.ExpiresAt)
	return cp
}

// Clone returns a deep copy of ExternalCommand.
func (c ExternalCommand) Clone() ExternalCommand {
	cp := c
	cp.Fixed = CloneBoolPtr(c.Fixed)
	cp.DelayUntil = CloneTimePtr(c.DelayUntil)
	cp.StartTime = CloneTimePtr(c.StartTime)
	cp.EndTime = CloneTimePtr(c.EndTime)
	cp.ExpiresAt = CloneTimePtr(c.ExpiresAt)
	return cp
}

// Clone returns a deep copy of PerfdataPoint.
func (p PerfdataPoint) Clone() PerfdataPoint {
	cp := p
	cp.Warn = cloneFloat(p.Warn)
	cp.Crit = cloneFloat(p.Crit)
	cp.Min = cloneFloat(p.Min)
	cp.Max = cloneFloat(p.Max)
	return cp
}

// Clone returns a deep copy of PerfdataBatchPayload.
func (p PerfdataBatchPayload) Clone() PerfdataBatchPayload {
	cp := p
	cp.Points = cloneSliceFunc(p.Points, PerfdataPoint.Clone)
	return cp
}

// Clone returns a deep copy of Brok.
func (b Brok) Clone() Brok {
	cp := b
	cp.Payload = cloneRawJSON(b.Payload)
	cp.LongOutputBlob = cloneSlice(b.LongOutputBlob)
	return cp
}

// Clone returns a deep copy of AuditEntry.
func (a AuditEntry) Clone() AuditEntry {
	cp := a
	cp.Details = cloneRawJSON(a.Details)
	return cp
}

// Clone returns a deep copy of ConfigSnapshot.
func (c ConfigSnapshot) Clone() ConfigSnapshot {
	cp := c
	cp.RawSummary = cloneRawJSON(c.RawSummary)
	return cp
}

// Clone returns a deep copy of LongOutputSidecar.
func (s LongOutputSidecar) Clone() LongOutputSidecar {
	cp := s
	cp.Blob = cloneSlice(s.Blob)
	return cp
}

// Clone returns a deep copy of InitialSyncPayload (and its alias RetentionSnapshot).
func (p InitialSyncPayload) Clone() InitialSyncPayload {
	cp := p
	cp.Hosts = cloneSliceFunc(p.Hosts, func(h HostStatus) HostStatus {
		return *h.Clone()
	})
	cp.Services = cloneSliceFunc(p.Services, func(s ServiceStatus) ServiceStatus {
		return *s.Clone()
	})
	cp.HostLongSidecars = cloneSliceFunc(p.HostLongSidecars, LongOutputSidecar.Clone)
	cp.ServiceLongSidecars = cloneSliceFunc(p.ServiceLongSidecars, LongOutputSidecar.Clone)
	cp.Downtimes = cloneSliceFunc(p.Downtimes, Downtime.Clone)
	cp.Acknowledgements = cloneSliceFunc(p.Acknowledgements, Acknowledgement.Clone)
	cp.Comments = cloneSlice(p.Comments)
	cp.ContactDowntimes = cloneSlice(p.ContactDowntimes)
	cp.Overrides = cloneSlice(p.Overrides)
	return cp
}

// Clone returns a deep copy of Host with all slices and maps independently allocated.
func (h Host) Clone() Host {
	cp := h
	cp.Parents = CloneStrings(h.Parents)
	cp.HostGroups = CloneStrings(h.HostGroups)
	cp.NotificationOptions = CloneStrings(h.NotificationOptions)
	cp.FlapDetectionOptions = CloneStrings(h.FlapDetectionOptions)
	cp.StalkingOptions = CloneStrings(h.StalkingOptions)
	cp.Contacts = CloneStrings(h.Contacts)
	cp.ContactGroups = CloneStrings(h.ContactGroups)
	cp.CheckModulations = CloneStrings(h.CheckModulations)
	cp.ResultModulations = CloneStrings(h.ResultModulations)
	cp.BIModulations = CloneStrings(h.BIModulations)
	cp.MacroModulations = CloneStrings(h.MacroModulations)
	cp.Triggers = CloneStrings(h.Triggers)
	cp.ProcessPerformanceData = CloneBoolPtr(h.ProcessPerformanceData)
	cp.RetainStatusInformation = CloneBoolPtr(h.RetainStatusInformation)
	cp.RetainNonStatusInformation = CloneBoolPtr(h.RetainNonStatusInformation)
	cp.CustomVars = CloneStringMap(h.CustomVars)
	cp.Labels = CloneStrings(h.Labels)
	cp.ObjectOptions = h.cloneOptions()
	cp.Templates = CloneStrings(h.Templates)
	return cp
}

// Clone returns a deep copy of ObjectOptions with all nested pointers and slices cloned.
func (o ObjectOptions) Clone() ObjectOptions {
	if o.BusinessRuleOptions != nil {
		rule := *o.BusinessRuleOptions
		o.BusinessRuleOptions = &rule
	}
	if o.MaintenanceCheck != nil {
		check := *o.MaintenanceCheck
		o.MaintenanceCheck = &check
	}
	if o.Snapshot != nil {
		snap := *o.Snapshot
		snap.Criteria = CloneStrings(snap.Criteria)
		o.Snapshot = &snap
	}
	return o
}

func (o ObjectOptions) cloneOptions() ObjectOptions {
	return o.Clone()
}

// Clone returns a deep copy of Service with all slices and maps independently allocated.
func (s Service) Clone() Service {
	cp := s
	cp.Parents = cloneSlice(s.Parents)
	cp.ServiceGroups = CloneStrings(s.ServiceGroups)
	cp.NotificationOptions = CloneStrings(s.NotificationOptions)
	cp.FlapDetectionOptions = CloneStrings(s.FlapDetectionOptions)
	cp.StalkingOptions = CloneStrings(s.StalkingOptions)
	cp.Contacts = CloneStrings(s.Contacts)
	cp.ContactGroups = CloneStrings(s.ContactGroups)
	cp.CheckModulations = CloneStrings(s.CheckModulations)
	cp.ResultModulations = CloneStrings(s.ResultModulations)
	cp.BIModulations = CloneStrings(s.BIModulations)
	cp.MacroModulations = CloneStrings(s.MacroModulations)
	cp.Triggers = CloneStrings(s.Triggers)
	cp.ProcessPerformanceData = CloneBoolPtr(s.ProcessPerformanceData)
	cp.RetainStatusInformation = CloneBoolPtr(s.RetainStatusInformation)
	cp.RetainNonStatusInformation = CloneBoolPtr(s.RetainNonStatusInformation)
	cp.CustomVars = CloneStringMap(s.CustomVars)
	cp.Labels = CloneStrings(s.Labels)
	cp.ObjectOptions = s.cloneOptions()
	return cp
}

// Clone returns a deep copy of Contact.
func (c Contact) Clone() Contact {
	cp := c
	cp.Addresses = CloneStrings(c.Addresses)
	cp.RetainStatusInformation = CloneBoolPtr(c.RetainStatusInformation)
	cp.RetainNonStatusInformation = CloneBoolPtr(c.RetainNonStatusInformation)
	cp.CanSubmitCommands = CloneBoolPtr(c.CanSubmitCommands)
	cp.HostNotificationOptions = CloneStrings(c.HostNotificationOptions)
	cp.ServiceNotificationOptions = CloneStrings(c.ServiceNotificationOptions)
	cp.HostNotificationCommands = CloneStrings(c.HostNotificationCommands)
	cp.ServiceNotificationCommands = CloneStrings(c.ServiceNotificationCommands)
	cp.NotificationWays = CloneStrings(c.NotificationWays)
	cp.ContactGroups = CloneStrings(c.ContactGroups)
	cp.CustomVars = CloneStringMap(c.CustomVars)
	return cp
}

// Clone returns a deep copy of NotificationWay.
func (n NotificationWay) Clone() NotificationWay {
	cp := n
	cp.HostNotificationOptions = CloneStrings(n.HostNotificationOptions)
	cp.ServiceNotificationOptions = CloneStrings(n.ServiceNotificationOptions)
	cp.HostNotificationCommands = CloneStrings(n.HostNotificationCommands)
	cp.ServiceNotificationCommands = CloneStrings(n.ServiceNotificationCommands)
	return cp
}

// Clone returns a deep copy of ContactGroup.
func (g ContactGroup) Clone() ContactGroup {
	cp := g
	cp.Members = CloneStrings(g.Members)
	cp.ContactGroupMembers = CloneStrings(g.ContactGroupMembers)
	return cp
}

// Clone returns a deep copy of HostGroup.
func (g HostGroup) Clone() HostGroup {
	cp := g
	cp.Members = CloneStrings(g.Members)
	cp.HostGroupMembers = CloneStrings(g.HostGroupMembers)
	cp.Contacts = CloneStrings(g.Contacts)
	cp.ContactGroups = CloneStrings(g.ContactGroups)
	return cp
}

// Clone returns a deep copy of ServiceGroup.
func (g ServiceGroup) Clone() ServiceGroup {
	cp := g
	cp.Members = cloneSlice(g.Members)
	cp.ServiceGroupMembers = CloneStrings(g.ServiceGroupMembers)
	cp.Contacts = CloneStrings(g.Contacts)
	cp.ContactGroups = CloneStrings(g.ContactGroups)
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
	if t.Weekdays != nil {
		cp.Weekdays = make(map[time.Weekday][]TimeRange, len(t.Weekdays))
		for wd, ranges := range t.Weekdays {
			cp.Weekdays[wd] = cloneTimeRanges(ranges)
		}
	} else {
		cp.Weekdays = nil
	}
	cp.Exceptions = cloneSliceFunc(t.Exceptions, DateException.Clone)
	cp.Exclude = CloneStrings(t.Exclude)
	return cp
}

// Clone returns a deep copy of HostDependency.
func (d HostDependency) Clone() HostDependency {
	cp := d
	cp.ExecutionFailureCriteria = CloneStrings(d.ExecutionFailureCriteria)
	cp.NotificationFailureCriteria = CloneStrings(d.NotificationFailureCriteria)
	return cp
}

// Clone returns a deep copy of ServiceDependency.
func (d ServiceDependency) Clone() ServiceDependency {
	cp := d
	cp.ExecutionFailureCriteria = CloneStrings(d.ExecutionFailureCriteria)
	cp.NotificationFailureCriteria = CloneStrings(d.NotificationFailureCriteria)
	return cp
}

// Clone returns a deep copy of HostEscalation.
func (e HostEscalation) Clone() HostEscalation {
	cp := e
	cp.EscalationOptions = CloneStrings(e.EscalationOptions)
	cp.Contacts = CloneStrings(e.Contacts)
	cp.ContactGroups = CloneStrings(e.ContactGroups)
	return cp
}

// Clone returns a deep copy of ServiceEscalation.
func (e ServiceEscalation) Clone() ServiceEscalation {
	cp := e
	cp.EscalationOptions = CloneStrings(e.EscalationOptions)
	cp.Contacts = CloneStrings(e.Contacts)
	cp.ContactGroups = CloneStrings(e.ContactGroups)
	return cp
}

// Clone returns a deep copy of ResultModulation.
func (m ResultModulation) Clone() ResultModulation {
	cp := m
	cp.ExitCodesMatch = CloneInts(m.ExitCodesMatch)
	cp.ExitCodesTranslate = CloneIntMap(m.ExitCodesTranslate)
	return cp
}

// Clone returns a deep copy of MacroModulation.
func (m MacroModulation) Clone() MacroModulation {
	cp := m
	cp.Macros = CloneStringMap(m.Macros)
	return cp
}

// Clone returns a deep copy of DiscoveryRule.
func (r DiscoveryRule) Clone() DiscoveryRule {
	cp := r
	cp.MatchesPorts = CloneInts(r.MatchesPorts)
	cp.MatchesLabels = CloneStrings(r.MatchesLabels)
	cp.AddHostGroups = CloneStrings(r.AddHostGroups)
	cp.AddServices = CloneStrings(r.AddServices)
	cp.IsUp = CloneBoolPtr(r.IsUp)
	cp.UseTemplates = CloneStrings(r.UseTemplates)
	return cp
}

// Clone returns a deep copy of DiscoveryHostResult.
func (r DiscoveryHostResult) Clone() DiscoveryHostResult {
	cp := r
	cp.OpenPorts = CloneInts(r.OpenPorts)
	cp.MatchedRules = CloneStrings(r.MatchedRules)
	cp.SuggestedGroups = CloneStrings(r.SuggestedGroups)
	cp.SuggestedService = CloneStrings(r.SuggestedService)
	return cp
}

// Clone returns a deep copy of DiscoveryRun.
func (r DiscoveryRun) Clone() DiscoveryRun {
	cp := r
	cp.Ports = CloneInts(r.Ports)
	cp.Results = cloneSliceFunc(r.Results, DiscoveryHostResult.Clone)
	return cp
}

// Clone returns a deep copy of PackManifest.
func (m PackManifest) Clone() PackManifest {
	cp := m
	cp.Tags = CloneStrings(m.Tags)
	cp.Files = CloneStringMap(m.Files)
	return cp
}

// Clone returns a deep copy of RealmConfigSlice so no two consumers share
// mutable backing slices or maps.
func (r RealmConfigSlice) Clone() RealmConfigSlice {
	cp := r
	cp.GlobalSettings = r.GlobalSettings.Clone()
	cp.Hosts = cloneSliceFunc(r.Hosts, Host.Clone)
	cp.Services = cloneSliceFunc(r.Services, Service.Clone)
	cp.Commands = cloneSlice(r.Commands)
	cp.Contacts = cloneSliceFunc(r.Contacts, Contact.Clone)
	cp.ContactGroups = cloneSliceFunc(r.ContactGroups, ContactGroup.Clone)
	cp.HostGroups = cloneSliceFunc(r.HostGroups, HostGroup.Clone)
	cp.ServiceGroups = cloneSliceFunc(r.ServiceGroups, ServiceGroup.Clone)
	cp.TimePeriods = cloneSliceFunc(r.TimePeriods, TimePeriod.Clone)
	cp.HostDependencies = cloneSliceFunc(r.HostDependencies, HostDependency.Clone)
	cp.ServiceDependencies = cloneSliceFunc(r.ServiceDependencies, ServiceDependency.Clone)
	cp.HostEscalations = cloneSliceFunc(r.HostEscalations, HostEscalation.Clone)
	cp.ServiceEscalations = cloneSliceFunc(r.ServiceEscalations, ServiceEscalation.Clone)
	cp.CheckModulations = cloneSlice(r.CheckModulations)
	cp.ResultModulations = cloneSliceFunc(r.ResultModulations, ResultModulation.Clone)
	cp.BIModulations = cloneSlice(r.BIModulations)
	cp.MacroModulations = cloneSliceFunc(r.MacroModulations, MacroModulation.Clone)
	cp.DiscoveryRules = cloneSliceFunc(r.DiscoveryRules, DiscoveryRule.Clone)
	cp.NotificationWays = cloneSliceFunc(r.NotificationWays, NotificationWay.Clone)
	cp.Triggers = cloneSlice(r.Triggers)
	cp.UserMacros = CloneStringMap(r.UserMacros)
	return cp
}

func cloneTimeRanges(in []TimeRange) []TimeRange {
	return cloneSlice(in)
}
