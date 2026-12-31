// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import (
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"
	"time"
)

// maxSettingSeconds bounds the intervals an operator may ask for.
const maxSettingSeconds = 365 * 24 * 3600

// Setting reads and writes one attribute of a configured object in the textual form that
// overrides use. Writing never touches what the object shares with its copies.
type Setting struct {
	get func() string
	set func(v string) error
}

// Value returns the current value.
func (s Setting) Value() string { return s.get() }

// Set changes the value, or leaves it untouched and says why v is not acceptable.
func (s Setting) Set(v string) error { return s.set(v) }

func textSetting(p *string) Setting {
	return Setting{
		get: func() string { return *p },
		set: func(v string) error { *p = strings.TrimSpace(v); return nil },
	}
}

func boolSetting(p *bool) Setting {
	return Setting{
		get: func() string { return BoolValue(*p) },
		set: func(v string) error { *p = ParseBoolValue(v); return nil },
	}
}

func intervalSetting(p *time.Duration) Setting {
	return Setting{
		get: func() string { return strconv.FormatFloat(p.Seconds(), 'g', -1, 64) },
		set: func(v string) error {
			sec, err := strconv.ParseFloat(v, 64)
			if err != nil || math.IsNaN(sec) || sec <= 0 || sec > maxSettingSeconds {
				return fmt.Errorf("%w: interval %q must be above 0 and at most %d seconds", ErrValidation, v, maxSettingSeconds)
			}
			*p = time.Duration(sec * float64(time.Second))
			return nil
		},
	}
}

func attemptsSetting(p *int) Setting {
	const most = 1000
	return Setting{
		get: func() string { return strconv.Itoa(*p) },
		set: func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > most {
				return fmt.Errorf("%w: check attempts %q must be between 1 and %d", ErrValidation, v, most)
			}
			*p = n
			return nil
		},
	}
}

func listSetting(p *[]string) Setting {
	return Setting{
		get: func() string { return strings.Join(*p, ",") },
		set: func(v string) error {
			var items []string
			for item := range strings.SplitSeq(v, ",") {
				if item = strings.TrimSpace(item); item != "" {
					items = append(items, item)
				}
			}
			*p = items
			return nil
		},
	}
}

func customVarSetting(p *map[string]string, name string) Setting {
	// The configuration may spell the variable in another case.
	key := "_" + name
	for k := range *p {
		if strings.EqualFold(strings.TrimPrefix(k, "_"), name) {
			key = k
			break
		}
	}
	return Setting{
		get: func() string { return (*p)[key] },
		set: func(v string) error {
			vars := make(map[string]string, len(*p)+1)
			maps.Copy(vars, *p)
			vars[key] = v
			*p = vars
			return nil
		},
	}
}

// Setting returns the attribute attr of the host, if operators can change it.
func (h *Host) Setting(attr Attribute) (Setting, bool) {
	switch attr {
	case AttrCheckInterval:
		return intervalSetting(&h.CheckInterval), true
	case AttrRetryInterval:
		return intervalSetting(&h.RetryInterval), true
	case AttrMaxCheckAttempts:
		return attemptsSetting(&h.MaxCheckAttempts), true
	case AttrCheckCommand:
		return textSetting(&h.CheckCommand), true
	case AttrCheckPeriod:
		return textSetting(&h.CheckPeriod), true
	case AttrEventHandler:
		return textSetting(&h.EventHandler), true
	case AttrEventHandlerPeriod:
		return textSetting(&h.EventHandlerPeriod), true
	case AttrNotificationPeriod:
		return textSetting(&h.NotificationPeriod), true
	case AttrNotificationOptions:
		return listSetting(&h.NotificationOptions), true
	case AttrFlapDetection:
		return boolSetting(&h.FlapDetectionEnabled), true
	case AttrObsess:
		return boolSetting(&h.ObsessOver), true
	default:
	}
	if name, ok := attr.CustomVar(); ok {
		return customVarSetting(&h.CustomVars, name), true
	}
	return Setting{}, false
}

// Setting returns the attribute attr of the service, if operators can change it.
func (s *Service) Setting(attr Attribute) (Setting, bool) {
	switch attr {
	case AttrCheckInterval:
		return intervalSetting(&s.CheckInterval), true
	case AttrRetryInterval:
		return intervalSetting(&s.RetryInterval), true
	case AttrMaxCheckAttempts:
		return attemptsSetting(&s.MaxCheckAttempts), true
	case AttrCheckCommand:
		return textSetting(&s.CheckCommand), true
	case AttrCheckPeriod:
		return textSetting(&s.CheckPeriod), true
	case AttrEventHandler:
		return textSetting(&s.EventHandler), true
	case AttrEventHandlerPeriod:
		return textSetting(&s.EventHandlerPeriod), true
	case AttrNotificationPeriod:
		return textSetting(&s.NotificationPeriod), true
	case AttrNotificationOptions:
		return listSetting(&s.NotificationOptions), true
	case AttrFlapDetection:
		return boolSetting(&s.FlapDetectionEnabled), true
	case AttrObsess:
		return boolSetting(&s.ObsessOver), true
	default:
	}
	if name, ok := attr.CustomVar(); ok {
		return customVarSetting(&s.CustomVars, name), true
	}
	return Setting{}, false
}

// Setting returns the attribute attr of the contact, if operators can change it.
func (c *Contact) Setting(attr Attribute) (Setting, bool) {
	switch attr {
	case AttrHostNotifications:
		return boolSetting(&c.HostNotificationsEnabled), true
	case AttrServiceNotifications:
		return boolSetting(&c.ServiceNotificationsEnabled), true
	case AttrHostNotificationPeriod:
		return textSetting(&c.HostNotificationPeriod), true
	case AttrServiceNotificationPeriod:
		return textSetting(&c.ServiceNotificationPeriod), true
	default:
	}
	if name, ok := attr.CustomVar(); ok {
		return customVarSetting(&c.CustomVars, name), true
	}
	return Setting{}, false
}

// ProgramSettings are the settings of the whole installation that operators can change at
// runtime, once the configuration, its defaults and the overrides are combined.
type ProgramSettings struct {
	Notifications              bool
	EventHandlers              bool
	FlapDetection              bool
	ExecuteHostChecks          bool
	ExecuteServiceChecks       bool
	AcceptPassiveHostChecks    bool
	AcceptPassiveServiceChecks bool
	CheckHostFreshness         bool
	CheckServiceFreshness      bool
	PerformanceData            bool
	ObsessOverHosts            bool
	ObsessOverServices         bool
	GlobalHostEventHandler     string
	GlobalServiceEventHandler  string
}

// NewProgramSettings applies the program overrides found in overrides to the configuration.
func NewProgramSettings(gs *GlobalSettings, overrides []RuntimeOverride) ProgramSettings {
	on := func(p *bool, byDefault bool) bool {
		if p == nil {
			return byDefault
		}
		return *p
	}
	ps := ProgramSettings{
		Notifications:              on(gs.EnableNotifications, true),
		EventHandlers:              on(gs.EnableEventHandlers, true),
		FlapDetection:              on(gs.EnableFlapDetection, true),
		ExecuteHostChecks:          on(gs.ExecuteHostChecks, true),
		ExecuteServiceChecks:       on(gs.ExecuteServiceChecks, true),
		AcceptPassiveHostChecks:    on(gs.AcceptPassiveHostChecks, true),
		AcceptPassiveServiceChecks: on(gs.AcceptPassiveServiceChecks, true),
		CheckHostFreshness:         on(gs.CheckHostFreshness, true),
		CheckServiceFreshness:      on(gs.CheckServiceFreshness, true),
		PerformanceData:            on(gs.ProcessPerformanceData, true),
		ObsessOverHosts:            on(gs.ObsessOverHosts, false),
		ObsessOverServices:         on(gs.ObsessOverServices, false),
		GlobalHostEventHandler:     gs.GlobalHostEventHandler,
		GlobalServiceEventHandler:  gs.GlobalServiceEventHandler,
	}
	for i := range overrides {
		if o := &overrides[i]; o.Scope == ScopeProgram && !o.Removed {
			if s, ok := ps.Setting(o.Attribute); ok {
				// A value this version does not understand leaves the configuration in force.
				_ = s.Set(o.Value) //nolint:errcheck // see above
			}
		}
	}
	return ps
}

// Setting returns the program attribute attr, if operators can change it.
func (p *ProgramSettings) Setting(attr Attribute) (Setting, bool) {
	switch attr {
	case AttrNotifications:
		return boolSetting(&p.Notifications), true
	case AttrEventHandlers:
		return boolSetting(&p.EventHandlers), true
	case AttrFlapDetection:
		return boolSetting(&p.FlapDetection), true
	case AttrExecuteHostChecks:
		return boolSetting(&p.ExecuteHostChecks), true
	case AttrExecuteServiceChecks:
		return boolSetting(&p.ExecuteServiceChecks), true
	case AttrAcceptPassiveHost:
		return boolSetting(&p.AcceptPassiveHostChecks), true
	case AttrAcceptPassiveService:
		return boolSetting(&p.AcceptPassiveServiceChecks), true
	case AttrCheckHostFreshness:
		return boolSetting(&p.CheckHostFreshness), true
	case AttrCheckServiceFreshness:
		return boolSetting(&p.CheckServiceFreshness), true
	case AttrPerformanceData:
		return boolSetting(&p.PerformanceData), true
	case AttrObsessOverHosts:
		return boolSetting(&p.ObsessOverHosts), true
	case AttrObsessOverServices:
		return boolSetting(&p.ObsessOverServices), true
	case AttrGlobalHostEventHandler:
		return textSetting(&p.GlobalHostEventHandler), true
	case AttrGlobalServiceEventHandler:
		return textSetting(&p.GlobalServiceEventHandler), true
	default:
		return Setting{}, false
	}
}
