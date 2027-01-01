// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/macro"
)

// overrideTombstoneAge is how long an override taken back is remembered, so that a late copy of
// it cannot come back.
const overrideTombstoneAge = 24 * time.Hour

// overrideOwner designates what an override applies to.
type overrideOwner struct {
	scope         domain.CommandScope // ScopeObject, ScopeContact or ScopeProgram
	host, service string
	contact       string
}

var programOwner = overrideOwner{scope: domain.ScopeProgram}

func objectOwner(key checkKey) overrideOwner {
	return overrideOwner{scope: domain.ScopeObject, host: key.hostName, service: key.svcDesc}
}

func ownerOf(o *domain.RuntimeOverride) overrideOwner {
	return overrideOwner{scope: o.Scope, host: o.HostName, service: o.ServiceDesc, contact: o.ContactName}
}

func (o overrideOwner) key() checkKey {
	if o.service == "" {
		return hostCheckKey(o.host)
	}
	return makeCheckKey(domain.ObjectService, o.host, o.service)
}

// operatorSettings are the settings operators changed at runtime. The configuration itself is
// never written to: configCatalog holds the result of the overrides, and the *Base maps hold
// what they replace. Guarded by Daemon.mu.
type operatorSettings struct {
	overrides   map[overrideOwner]map[domain.Attribute]domain.RuntimeOverride
	hostBase    map[string]domain.Host
	svcBase     map[domain.ServiceKey]domain.Service
	contactBase map[string]domain.Contact
	// program is the outcome of globalSettings and of the program overrides.
	program domain.ProgramSettings
}

func newOperatorSettings() operatorSettings {
	return operatorSettings{
		overrides:   make(map[overrideOwner]map[domain.Attribute]domain.RuntimeOverride),
		hostBase:    make(map[string]domain.Host),
		svcBase:     make(map[domain.ServiceKey]domain.Service),
		contactBase: make(map[string]domain.Contact),
		program:     domain.NewProgramSettings(&domain.GlobalSettings{}, nil),
	}
}

func (s *operatorSettings) putOverrideLocked(o domain.RuntimeOverride) {
	owner := ownerOf(&o)
	if s.overrides[owner] == nil {
		s.overrides[owner] = make(map[domain.Attribute]domain.RuntimeOverride, 1)
	}
	s.overrides[owner][o.Attribute] = o
}

// overrideLocked returns the override in force for an attribute.
func (s *operatorSettings) overrideLocked(owner overrideOwner, attr domain.Attribute) (domain.RuntimeOverride, bool) {
	o, ok := s.overrides[owner][attr]
	return o, ok && !o.Removed
}

// overrideListLocked returns every override, those taken back included.
func (s *operatorSettings) overrideListLocked() []domain.RuntimeOverride {
	var all []domain.RuntimeOverride
	for _, byAttr := range s.overrides {
		for _, o := range byAttr {
			all = append(all, o)
		}
	}
	slices.SortFunc(all, func(a, b domain.RuntimeOverride) int {
		return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.HostName, b.HostName), cmp.Compare(a.ServiceDesc, b.ServiceDesc),
			cmp.Compare(a.ContactName, b.ContactName), cmp.Compare(a.Attribute, b.Attribute))
	})
	return all
}

// configuredSettingLocked returns an attribute as configured. Setting it has no effect.
func (d *Daemon) configuredSettingLocked(owner overrideOwner, attr domain.Attribute) (domain.Setting, bool) {
	switch {
	case owner.scope == domain.ScopeProgram:
		ps := domain.NewProgramSettings(&d.globalSettings, nil)
		return ps.Setting(attr)
	case owner.scope == domain.ScopeContact:
		c, ok := d.contactBase[owner.contact]
		if !ok {
			c = d.contacts[owner.contact]
		}
		return c.Setting(attr)
	case owner.service == "":
		h, ok := d.hostBase[owner.host]
		if !ok {
			h = d.hostCfg[owner.host]
		}
		return h.Setting(attr)
	default:
		k := owner.key().service()
		s, ok := d.svcBase[k]
		if !ok {
			s = d.svcCfg[k]
		}
		return s.Setting(attr)
	}
}

// attributeValueLocked reads the new value a CHANGE_ATTRIBUTE command carries.
func (d *Daemon) attributeValueLocked(cmd *domain.ExternalCommand) (string, error) {
	value := strings.TrimSpace(cmd.Value)
	switch cmd.Attribute {
	case domain.AttrCheckInterval, domain.AttrRetryInterval:
		seconds := cmd.IntervalSec
		if cmd.IntervalUnits != 0 {
			seconds = cmd.IntervalUnits * float64(max(d.intervalLength, 1))
		}
		if seconds != 0 {
			value = strconv.FormatFloat(seconds, 'g', -1, 64)
		}
	case domain.AttrCheckCommand:
		if value == "" {
			return "", fmt.Errorf("%w: a check command is required", domain.ErrValidation)
		}
	default:
	}
	if containsForbiddenRuntimeMacro(value) {
		return "", fmt.Errorf("%w: %s value must not reference $USER or on-demand macros", domain.ErrValidation, cmd.Attribute)
	}
	if !d.knownReferenceLocked(cmd.Attribute, value) {
		return "", fmt.Errorf("%w: %s: %q does not exist", ErrNotFound, cmd.Attribute, value)
	}
	return value, nil
}

// containsForbiddenRuntimeMacro reports whether value contains a $USERn$ secret macro
// reference or an on-demand cross-object macro token ($MACRO:<target>$), mirroring
// internal/macro's token scanner so runtime CHANGE_* overrides cannot exfiltrate
// resource secrets or cross-host custom variables.
func containsForbiddenRuntimeMacro(value string) bool {
	if strings.IndexByte(value, '$') < 0 {
		return false
	}
	isMacroByte := func(b byte) bool {
		return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
	}
	n := len(value)
	for i := 0; i < n; {
		rel := strings.IndexByte(value[i:], '$')
		if rel < 0 {
			return false
		}
		dollar := i + rel
		// Escaped literal dollar ($$) produces a literal '$' and does not start a macro.
		if dollar+1 < n && value[dollar+1] == '$' {
			i = dollar + 2
			continue
		}
		j := dollar + 1
		for j < n && isMacroByte(value[j]) {
			j++
		}
		if j > dollar+1 && j < n {
			if value[j] == '$' {
				name := strings.ToUpper(value[dollar+1 : j])
				if strings.HasPrefix(name, "USER") && len(name) > 4 {
					return true
				}
			} else if value[j] == ':' {
				end := j + 1
				for end < n {
					b := value[end]
					if b < utf8.RuneSelf {
						if b < 0x20 || b == 0x7f || b == '$' {
							break
						}
						end++
						continue
					}
					r, size := utf8.DecodeRuneInString(value[end:])
					if r == utf8.RuneError && size == 1 {
						break
					}
					end += size
				}
				if end > j+1 && end < n && value[end] == '$' {
					return true
				}
			}
		}
		i = dollar + 1
	}
	return false
}

// knownReferenceLocked reports whether the command or timeperiod an attribute designates is
// configured. Other attributes designate nothing.
func (d *Daemon) knownReferenceLocked(attr domain.Attribute, value string) bool {
	if value == "" {
		return true
	}
	switch attr {
	case domain.AttrCheckCommand, domain.AttrEventHandler, domain.AttrGlobalHostEventHandler, domain.AttrGlobalServiceEventHandler:
		name, _ := macro.SplitCommandCall(value)
		_, ok := d.commands[name]
		return ok
	case domain.AttrCheckPeriod, domain.AttrEventHandlerPeriod, domain.AttrNotificationPeriod, domain.AttrHostNotificationPeriod, domain.AttrServiceNotificationPeriod:
		return d.periods.Has(value)
	default:
		return true
	}
}

// changeAttributeLocked gives an attribute another value than the configured one. Going back to
// the configured value removes the override.
func (d *Daemon) changeAttributeLocked(owner overrideOwner, attr domain.Attribute, value, author string, fx *effects) error {
	if containsForbiddenRuntimeMacro(value) {
		return fmt.Errorf("%w: %s value must not reference $USER or on-demand macros", domain.ErrValidation, attr)
	}
	setting, ok := d.configuredSettingLocked(owner, attr)
	if !ok {
		return fmt.Errorf("%w: %q cannot be changed here", domain.ErrValidation, attr)
	}
	configured := setting.Value()
	if err := setting.Set(value); err != nil {
		return err
	}
	d.recordOverrideLocked(owner, attr, setting.Value(), setting.Value() == configured, author, fx)
	d.applyOverridesLocked(owner)
	d.attributeChangedLocked(owner, attr, fx)
	return nil
}

// recordOverrideLocked stores an override, or its removal, and has the Brokers save it.
func (d *Daemon) recordOverrideLocked(owner overrideOwner, attr domain.Attribute, value string, removed bool, author string, fx *effects) {
	held, exists := d.overrides[owner][attr]
	if removed && !exists {
		return
	}
	// The database keeps microseconds, and only takes what is more recent than what it holds.
	at := fx.now.Truncate(time.Microsecond)
	if exists && !at.After(held.UpdatedAt) {
		at = held.UpdatedAt.Add(time.Microsecond)
	}
	o := domain.RuntimeOverride{
		Scope: owner.scope, HostName: owner.host, ServiceDesc: owner.service, ContactName: owner.contact,
		Attribute: attr, Value: value, Author: author, UpdatedAt: at, Removed: removed,
	}
	d.putOverrideLocked(o)
	fx.publish(domain.BrokRuntimeOverride, o)
}

// attributeChangedLocked draws the consequences of a changed attribute.
func (d *Daemon) attributeChangedLocked(owner overrideOwner, attr domain.Attribute, fx *effects) {
	switch owner.scope {
	case domain.ScopeProgram:
		if attr == domain.AttrFlapDetection && !d.program.FlapDetection {
			for _, key := range d.objectsLocked() {
				d.forgetFlappingLocked(key, fx)
			}
		}
		return
	case domain.ScopeContact:
		return
	default:
	}

	key := owner.key()
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS {
		return
	}
	polled := *st.activeChecks && cfg.command != ""
	switch {
	case attr == domain.AttrCheckInterval && polled:
		d.rescheduleLocked(key, cfg.route, fx.now.Add(cfg.interval))
		d.notifyCheckWaitersLocked()
	case attr == domain.AttrCheckCommand && polled && d.queuedKeys[key] == nil && d.leased[key] == 0:
		d.scheduleLocked(key, cfg.route, fx.now, false)
		d.notifyCheckWaitersLocked()
	case attr == domain.AttrFlapDetection && !cfg.flapDetection:
		d.forgetFlappingLocked(key, fx)
	}
	*st.modifiedAttributes = d.modifiedAttributesLocked(key, &cfg, &st)
	d.publishStatusLocked(key, fx)
}

// applyOverridesLocked puts the configuration of owner back, with its overrides on top. It
// returns the overrides that do not make sense any more.
func (d *Daemon) applyOverridesLocked(owner overrideOwner) (ignored []domain.RuntimeOverride) {
	apply := func(setting func(domain.Attribute) (domain.Setting, bool)) (some bool) {
		for attr, o := range d.overrides[owner] {
			s, ok := setting(attr)
			if o.Removed || !ok {
				continue // some overrides are not settings of the configuration
			}
			if containsForbiddenRuntimeMacro(o.Value) || !d.knownReferenceLocked(attr, o.Value) || s.Set(o.Value) != nil {
				ignored = append(ignored, o)
				continue
			}
			some = true
		}
		return some
	}
	switch {
	case owner.scope == domain.ScopeProgram:
		d.program = domain.NewProgramSettings(&d.globalSettings, nil)
		apply(d.program.Setting)
	case owner.scope == domain.ScopeContact:
		overlay(d.contacts, d.contactBase, owner.contact, func(c *domain.Contact) bool { return apply(c.Setting) })
	case owner.service == "":
		if overlay(d.hostCfg, d.hostBase, owner.host, func(h *domain.Host) bool { return apply(h.Setting) }) {
			mirrorHostSettings(d.hosts[owner.host], d.hostCfg[owner.host])
		}
	default:
		k := owner.key().service()
		if overlay(d.svcCfg, d.svcBase, k, func(s *domain.Service) bool { return apply(s.Setting) }) {
			mirrorServiceSettings(d.svcs[k], d.svcCfg[k])
		}
	}
	return ignored
}

// overlay sets current[key] to its base changed by apply, which tells whether it changed
// anything. It returns false when there is no such key.
func overlay[K comparable, V any](current, base map[K]V, key K, apply func(*V) bool) bool {
	v, changed := base[key]
	if !changed {
		var ok bool
		if v, ok = current[key]; !ok {
			return false
		}
	}
	original := v
	if apply(&v) {
		base[key] = original
	} else {
		delete(base, key)
	}
	current[key] = v
	return true
}

// mirrorHostSettings copies to the status the settings it shows.
func mirrorHostSettings(st *domain.HostStatus, cfg domain.Host) {
	if st == nil {
		return
	}
	st.MaxAttempts = cfg.MaxCheckAttempts
	st.CheckCommand = cfg.CheckCommand
	st.EventHandler = cfg.EventHandler
	st.CustomVars = cfg.CustomVars
}

func mirrorServiceSettings(st *domain.ServiceStatus, cfg domain.Service) {
	if st == nil {
		return
	}
	st.MaxAttempts = cfg.MaxCheckAttempts
	st.CheckCommand = cfg.CheckCommand
	st.EventHandler = cfg.EventHandler
	st.CustomVars = cfg.CustomVars
}

// modifiedAttributesLocked returns the bits of what operators changed on an object.
func (d *Daemon) modifiedAttributesLocked(key checkKey, cfg *objectConfig, st *liveStatus) uint64 {
	bits := flagBits(cfg, st)
	for attr, o := range d.overrides[objectOwner(key)] {
		if !o.Removed {
			bits |= attr.ModifiedBit()
		}
	}
	return bits
}

// resetModifiedAttributesLocked puts back to the configuration what operators changed on an
// object, except the attributes whose bit is in keep.
func (d *Daemon) resetModifiedAttributesLocked(key checkKey, keep uint64, author string, fx *effects) {
	cfg, okC := d.configLocked(key)
	st, okS := d.statusLocked(key)
	if !okC || !okS {
		return
	}
	wasPolled := *st.activeChecks
	for _, f := range objectFlags(&cfg, &st) {
		if keep&f.bit == 0 {
			*f.live = f.configured
		}
	}
	for _, attr := range d.resetOverridesLocked(objectOwner(key), func(attr domain.Attribute) bool {
		bit := attr.ModifiedBit()
		return bit != 0 && keep&bit == 0
	}, author, fx) {
		d.attributeChangedLocked(objectOwner(key), attr, fx)
	}
	if cfg, _ = d.configLocked(key); *st.activeChecks && !wasPolled && cfg.command != "" {
		d.scheduleLocked(key, cfg.route, fx.now, false)
		d.notifyCheckWaitersLocked()
	}
	*st.modifiedAttributes = d.modifiedAttributesLocked(key, &cfg, &st)
	d.publishStatusLocked(key, fx)
}

// resetContactAttributesLocked does the same for a contact: what concerns hosts, services, or,
// when object is empty, its custom variables.
func (d *Daemon) resetContactAttributesLocked(owner overrideOwner, object domain.ObjectType, keep uint64, author string, fx *effects) {
	d.resetOverridesLocked(owner, func(attr domain.Attribute) bool {
		if keep&attr.ModifiedBit() != 0 {
			return false
		}
		_, isVar := attr.CustomVar()
		switch object {
		case domain.ObjectHost:
			return attr == domain.AttrHostNotifications || attr == domain.AttrHostNotificationPeriod
		case domain.ObjectService:
			return attr == domain.AttrServiceNotifications || attr == domain.AttrServiceNotificationPeriod
		default:
			return isVar
		}
	}, author, fx)
}

// resetOverridesLocked takes back the overrides of owner that match and returns their attributes.
func (d *Daemon) resetOverridesLocked(owner overrideOwner, match func(domain.Attribute) bool, author string, fx *effects) []domain.Attribute {
	var attrs []domain.Attribute
	for attr, o := range d.overrides[owner] {
		if !o.Removed && match(attr) {
			attrs = append(attrs, attr)
		}
	}
	slices.Sort(attrs)
	for _, attr := range attrs {
		d.recordOverrideLocked(owner, attr, "", true, author, fx)
	}
	d.applyOverridesLocked(owner)
	return attrs
}

// adoptOverridesLocked takes the overrides saved by the Brokers that are more recent than those
// held. ownsHost tells for which hosts what was saved matters.
func (d *Daemon) adoptOverridesLocked(saved []domain.RuntimeOverride, ownsHost func(string) bool, fx *effects) {
	for i := range saved {
		o := saved[i]
		owner := ownerOf(&o)
		if held, ok := d.overrides[owner][o.Attribute]; ok && !o.UpdatedAt.After(held.UpdatedAt) {
			continue
		}
		if owner.scope == domain.ScopeObject && !ownsHost(owner.host) {
			continue
		}
		d.putOverrideLocked(o)
		if !o.Removed && !d.retainsOverrideLocked(owner, o.Attribute) {
			d.recordOverrideLocked(owner, o.Attribute, "", true, o.Author, fx)
		}
	}
}

// retainsOverrideLocked reports whether the configuration lets an override survive a restart.
func (d *Daemon) retainsOverrideLocked(owner overrideOwner, attr domain.Attribute) bool {
	enabled := func(p *bool) bool { return p == nil || *p }
	switch {
	case owner.scope == domain.ScopeProgram:
		return enabled(d.globalSettings.UseRetainedProgramState) && !d.globalSettings.RetainedProcessMasks.Forgets(attr)
	case owner.scope == domain.ScopeContact:
		return enabled(d.contacts[owner.contact].RetainNonStatusInformation) && !d.globalSettings.RetainedContactMasks.Forgets(attr)
	case owner.service == "":
		return enabled(d.hostCfg[owner.host].RetainNonStatusInformation) &&
			uint64(d.globalSettings.RetainedHostAttributeMask)&attr.ModifiedBit() == 0
	default:
		return enabled(d.svcCfg[owner.key().service()].RetainNonStatusInformation) &&
			uint64(d.globalSettings.RetainedServiceAttributeMask)&attr.ModifiedBit() == 0
	}
}

// reapplyOverridesLocked puts the overrides on top of a configuration that was just loaded and
// forgets those of the objects that left it. It returns those it could not apply.
func (d *Daemon) reapplyOverridesLocked(now time.Time) (ignored []domain.RuntimeOverride) {
	d.hostBase = make(map[string]domain.Host)
	d.svcBase = make(map[domain.ServiceKey]domain.Service)
	d.contactBase = make(map[string]domain.Contact)
	d.applyOverridesLocked(programOwner)
	for owner, byAttr := range d.overrides {
		known := true
		switch {
		case owner.scope == domain.ScopeObject && owner.service == "":
			_, known = d.hostCfg[owner.host]
		case owner.scope == domain.ScopeObject:
			_, known = d.svcCfg[owner.key().service()]
		default:
		}
		for attr, o := range byAttr {
			if o.Removed && now.Sub(o.UpdatedAt) > overrideTombstoneAge {
				delete(byAttr, attr)
			}
		}
		if !known || len(byAttr) == 0 {
			delete(d.overrides, owner)
			continue
		}
		ignored = append(ignored, d.applyOverridesLocked(owner)...)
	}
	return ignored
}

func (d *Daemon) logIgnoredOverrides(ignored []domain.RuntimeOverride) {
	for i := range ignored {
		o := &ignored[i]
		d.logger.Warn("a setting changed by an operator does not fit the configuration any more, using the configured value",
			"attribute", o.Attribute, "value", o.Value, "host", o.HostName, "service", o.ServiceDesc, "contact", o.ContactName, "author", o.Author)
	}
}

// delayNotificationsLocked holds the problem notifications of an object for some time, or until
// its state changes.
func (d *Daemon) delayNotificationsLocked(key checkKey, cmd *domain.ExternalCommand, fx *effects) error {
	var until time.Time
	switch {
	case cmd.DelayUntil != nil && !cmd.DelayUntil.IsZero():
		until = cmd.DelayUntil.UTC()
	case cmd.EndTime != nil && !cmd.EndTime.IsZero():
		until = cmd.EndTime.UTC()
	case cmd.Duration > 0:
		until = fx.now.Add(cmd.Duration)
	default:
		return fmt.Errorf("%w: the time until which notifications wait is required", domain.ErrValidation)
	}
	d.recordOverrideLocked(objectOwner(key), domain.AttrNotificationsDelayed, until.Format(time.RFC3339), !until.After(fx.now), cmd.Author, fx)
	return nil
}

// problemsHeldUntilLocked returns until when the problem notifications of an object wait, the
// zero time when they do not.
func (d *Daemon) problemsHeldUntilLocked(key checkKey) time.Time {
	o, ok := d.overrideLocked(objectOwner(key), domain.AttrNotificationsDelayed)
	if !ok {
		return time.Time{}
	}
	until, err := time.Parse(time.RFC3339, o.Value)
	if err != nil {
		return time.Time{}
	}
	return until
}

func (d *Daemon) endNotificationDelayLocked(key checkKey, fx *effects) {
	if o, ok := d.overrideLocked(objectOwner(key), domain.AttrNotificationsDelayed); ok {
		d.recordOverrideLocked(objectOwner(key), domain.AttrNotificationsDelayed, "", true, o.Author, fx)
	}
}
