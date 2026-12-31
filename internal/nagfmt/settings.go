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
type Settings map[domain.ServiceKey]objectSettings

type objectSettings struct {
	checkPeriod, notificationPeriod, handlerPeriod     string
	checkInterval, retryInterval, notificationInterval time.Duration
	importance                                         int
	flapDetection, perfdata, obsess                    bool
	customVars                                         map[string]string
}

// SettingsOf keeps what status.dat needs of a configuration.
func SettingsOf(o *catalog.Objects) Settings {
	out := make(Settings, len(o.Hosts)+len(o.Services))
	for i := range o.Hosts {
		h := &o.Hosts[i]
		out[domain.ServiceKey{HostName: h.Name}] = objectSettings{
			checkPeriod: h.CheckPeriod, notificationPeriod: h.NotificationPeriod, handlerPeriod: h.EventHandlerPeriod,
			checkInterval: h.CheckInterval, retryInterval: h.RetryInterval, notificationInterval: h.NotificationInterval,
			importance: h.Importance, flapDetection: h.FlapDetectionEnabled, obsess: h.ObsessOver,
			perfdata: h.ProcessPerformanceData == nil || *h.ProcessPerformanceData, customVars: h.CustomVars,
		}
	}
	for i := range o.Services {
		s := &o.Services[i]
		out[s.Key()] = objectSettings{
			checkPeriod: s.CheckPeriod, notificationPeriod: s.NotificationPeriod, handlerPeriod: s.EventHandlerPeriod,
			checkInterval: s.CheckInterval, retryInterval: s.RetryInterval, notificationInterval: s.NotificationInterval,
			importance: s.Importance, flapDetection: s.FlapDetectionEnabled, obsess: s.ObsessOver,
			perfdata: s.ProcessPerformanceData == nil || *s.ProcessPerformanceData, customVars: s.CustomVars,
		}
	}
	return out
}

// with returns the settings once changed by operators, and the names of the variables changed.
func (o objectSettings) with(changes []*domain.RuntimeOverride) (objectSettings, map[string]bool) {
	if len(changes) == 0 {
		return o, nil
	}
	s := domain.Service{
		CheckPeriod: o.checkPeriod, NotificationPeriod: o.notificationPeriod, EventHandlerPeriod: o.handlerPeriod,
		CheckInterval: o.checkInterval, RetryInterval: o.retryInterval,
		FlapDetectionEnabled: o.flapDetection, ObsessOver: o.obsess, CustomVars: maps.Clone(o.customVars),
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
	o.checkPeriod, o.notificationPeriod, o.handlerPeriod = s.CheckPeriod, s.NotificationPeriod, s.EventHandlerPeriod
	o.checkInterval, o.retryInterval = s.CheckInterval, s.RetryInterval
	o.flapDetection, o.obsess, o.customVars = s.FlapDetectionEnabled, s.ObsessOver, s.CustomVars
	return o, changed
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
