// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
)

// Settings are the directives of hosts and services that status.dat repeats. A host has the key
// of a service without description.
type Settings map[domain.ServiceKey]Details

// Details are the directives of a host or of a service.
type Details struct {
	CheckPeriod, NotificationPeriod, EventHandlerPeriod string
	CheckInterval, RetryInterval, NotificationInterval  time.Duration
	Importance                                          int
	FlapDetection, PerfData, Obsess                     bool
	CustomVars                                          map[string]string
	CheckCommand, EventHandler                          string
	Groups                                              []string            // of hosts, or of services
	Parents                                             []string            // of a host
	ServiceParents                                      []domain.ServiceKey // of a service
	// What maps draw, for a host.
	MapImage, VRMLImage, Coords3D string
}

// SettingsOf keeps what status.dat needs of a configuration.
func SettingsOf(o *catalog.Objects) Settings {
	out := make(Settings, len(o.Hosts)+len(o.Services))
	for i := range o.Hosts {
		h := &o.Hosts[i]
		out[domain.ServiceKey{HostName: h.Name}] = Details{
			CheckPeriod: h.CheckPeriod, NotificationPeriod: h.NotificationPeriod, EventHandlerPeriod: h.EventHandlerPeriod,
			CheckInterval: h.CheckInterval, RetryInterval: h.RetryInterval, NotificationInterval: h.NotificationInterval,
			Importance: h.Importance, FlapDetection: h.FlapDetectionEnabled, Obsess: h.ObsessOver,
			PerfData: h.ProcessPerformanceData == nil || *h.ProcessPerformanceData, CustomVars: h.CustomVars,
			CheckCommand: h.CheckCommand, EventHandler: h.EventHandler, Groups: h.HostGroups, Parents: h.Parents,
			MapImage: h.StatusMapImage, VRMLImage: h.VRMLImage, Coords3D: h.Coords3D,
		}
	}
	for i := range o.Services {
		s := &o.Services[i]
		out[s.Key()] = Details{
			CheckPeriod: s.CheckPeriod, NotificationPeriod: s.NotificationPeriod, EventHandlerPeriod: s.EventHandlerPeriod,
			CheckInterval: s.CheckInterval, RetryInterval: s.RetryInterval, NotificationInterval: s.NotificationInterval,
			Importance: s.Importance, FlapDetection: s.FlapDetectionEnabled, Obsess: s.ObsessOver,
			PerfData: s.ProcessPerformanceData == nil || *s.ProcessPerformanceData, CustomVars: s.CustomVars,
			CheckCommand: s.CheckCommand, EventHandler: s.EventHandler, Groups: s.ServiceGroups, ServiceParents: s.Parents,
		}
	}
	return out
}

// with returns the settings once changed by operators, and the names of the variables changed.
func (o Details) with(changes []*domain.RuntimeOverride) (Details, map[string]bool) {
	if len(changes) == 0 {
		return o, nil
	}
	s := domain.Service{
		CheckPeriod: o.CheckPeriod, NotificationPeriod: o.NotificationPeriod, EventHandlerPeriod: o.EventHandlerPeriod,
		CheckInterval: o.CheckInterval, RetryInterval: o.RetryInterval,
		FlapDetectionEnabled: o.FlapDetection, ObsessOver: o.Obsess, CustomVars: maps.Clone(o.CustomVars),
	}
	changed := make(map[string]bool)
	for _, c := range changes {
		setting, ok := s.Setting(c.Attribute)
		if !ok || setting.Set(c.Value) != nil {
			continue
		}
		if name, isVar := c.Attribute.CustomVar(); isVar {
			changed[varName(name)] = true
		}
	}
	o.CheckPeriod, o.NotificationPeriod, o.EventHandlerPeriod = s.CheckPeriod, s.NotificationPeriod, s.EventHandlerPeriod
	o.CheckInterval, o.RetryInterval = s.CheckInterval, s.RetryInterval
	o.FlapDetection, o.Obsess, o.CustomVars = s.FlapDetectionEnabled, s.ObsessOver, s.CustomVars
	return o, changed
}

// NextNotification returns when contacts are told again of a problem they know of, nil when they
// are not to be, and whether that is because they are told only once.
func (o *Details) NextNotification(st *domain.ServiceStatus) (next *time.Time, never bool) {
	if st.NotificationNumber == 0 || st.LastNotification == nil {
		return nil, false
	}
	if o.NotificationInterval <= 0 {
		return nil, true
	}
	return new(st.LastNotification.Add(o.NotificationInterval)), false
}

// Of returns the settings of a host, or of a service, once changed by operators. known is false
// when the configuration does not have it.
func (s *State) Of(key domain.ServiceKey) (d Details, known bool) {
	d, known = s.Settings[key]
	if !known {
		return d, false
	}
	if s.changes == nil {
		s.changes = s.objectChanges()
	}
	d, _ = d.with(s.changes[key])
	return d, true
}

func varName(name string) string { return "_" + strings.TrimPrefix(name, "_") }

// customVars writes variables with whether operators changed them.
func (b *blocks) customVars(vars map[string]string, changed map[string]bool) {
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		mark := "0;"
		if changed[varName(name)] {
			mark = "1;"
		}
		b.text(varName(name), mark+vars[name])
	}
}
