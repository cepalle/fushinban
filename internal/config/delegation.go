// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// ErrDelegationViolation is returned when a delegated non-admin user attempts
// to read, create, modify, or delete configuration outside their contact scope.
var ErrDelegationViolation = errors.New("delegation scope violation")

// contactScope computes which hosts and services belong to a contact in a CompiledConfig,
// mirroring internal/catalog's contact-group inheritance rules.
type contactScope struct {
	contact  string
	groups   map[string]bool
	hosts    map[string]bool
	services map[domain.ServiceKey]bool
}

func scopeForContact(cfg *CompiledConfig, contact string) *contactScope {
	contact = strings.TrimSpace(contact)
	sc := &contactScope{
		contact:  contact,
		groups:   make(map[string]bool),
		hosts:    make(map[string]bool),
		services: make(map[domain.ServiceKey]bool),
	}
	if cfg == nil || contact == "" {
		return sc
	}
	// Resolve transitive contactgroup membership.
	changed := true
	for changed {
		changed = false
		for name, cg := range cfg.ContactGrp {
			if sc.groups[name] {
				continue
			}
			for _, m := range cg.Members {
				if strings.EqualFold(strings.TrimSpace(m), contact) {
					sc.groups[name] = true
					changed = true
					break
				}
			}
		}
	}
	hasContact := func(contacts, groups []string) bool {
		for _, c := range contacts {
			if strings.EqualFold(strings.TrimSpace(c), contact) {
				return true
			}
		}
		for _, g := range groups {
			if sc.groups[strings.TrimSpace(g)] {
				return true
			}
		}
		return false
	}
	for name, h := range cfg.Hosts {
		if hasContact(h.Contacts, h.ContactGroups) {
			sc.hosts[name] = true
		}
	}
	for key, svc := range cfg.Services {
		if sc.hosts[key.HostName] || hasContact(svc.Contacts, svc.ContactGroups) {
			sc.services[key] = true
		}
	}
	return sc
}

// adminOnlyDirectives are the directives of hosts and services that only administrators may set.
// They choose a command other than the check, where commands run, or reach past the object itself:
// name makes a template that others may inherit from, and service_overrides sets any directive.
var adminOnlyDirectives = words(`name service_overrides event_handler triggers
	poller_tag reactionner_tag maintenance_check_command snapshot_command
	check_modulations checkmodulations result_modulations resultmodulations
	macro_modulations macromodulations business_impact_modulations criticity_modulations`)

var (
	// userMacroRe finds $USERn$, which hold passwords: a check could print them.
	userMacroRe = regexp.MustCompile(`(?i)\$USER`)
	// onDemandMacroRe finds macros like $_HOSTPASSWORD:other-host$, which read other objects.
	onDemandMacroRe = regexp.MustCompile(`\$[A-Za-z0-9_]+:[^$]*\$`)
)

// rawBlockID tells which object a definition is about, to find it in another version of the file.
func rawBlockID(b *RawBlock) string {
	id := strings.ToLower(strings.TrimSpace(b.Type))
	for _, key := range []string{"name", "host_name", "service_description"} {
		id += "\x00" + strings.TrimSpace(b.Directives[key].Value)
	}
	return id
}

// CheckDelegatedRawContent verifies that raw .cfg text written by a delegated user
// contains ONLY concrete host/service definitions: no templates, commands, contacts,
// realms, groups, global settings or user macros, and no directive kept for administrators.
// Directives that an administrator had set are accepted as long as they stay as they are in
// previous, the content that the file has so far.
//
// allowedCommands are the commands that the user may choose as check_command. nil skips that
// check, for callers that do not know the compiled configuration.
func CheckDelegatedRawContent(content, previous, contactName string, allowedCommands map[string]bool) error {
	contactName = strings.TrimSpace(contactName)
	if contactName == "" {
		return fmt.Errorf("%w: delegated user must be linked to a contact", ErrDelegationViolation)
	}
	rc, err := ParseText("delegated.cfg", content)
	if err != nil {
		return fmt.Errorf("parse delegated config: %w", err)
	}
	if rc == nil {
		return nil
	}
	if len(rc.GlobalSettings) > 0 || len(rc.UserMacros) > 0 {
		return fmt.Errorf("%w: global settings and $USERn$ macros may only be edited by administrators", ErrDelegationViolation)
	}
	known := make(map[string]*RawBlock)
	if prev, prevErr := ParseText("delegated.cfg", previous); prevErr == nil && prev != nil {
		for _, blk := range prev.Blocks {
			known[rawBlockID(blk)] = blk
		}
	}
	for _, blk := range rc.Blocks {
		objType := strings.ToLower(strings.TrimSpace(blk.Type))
		if objType != "host" && objType != "service" {
			return fmt.Errorf("%w: object type %q may only be edited by administrators", ErrDelegationViolation, objType)
		}
		if reg, ok := blk.Directives["register"]; ok && strings.TrimSpace(reg.Value) == "0" {
			return fmt.Errorf("%w: templates (register 0) may only be edited by administrators", ErrDelegationViolation)
		}
		old := known[rawBlockID(blk)]
		if old != nil {
			for key, was := range old.Directives {
				name := strings.ToLower(strings.TrimPrefix(key, "+"))
				if adminOnlyDirectives[name] && strings.TrimSpace(was.Value) != "" && strings.TrimSpace(blk.Directives[key].Value) == "" {
					return fmt.Errorf("%w: %s may only be removed by administrators", ErrDelegationViolation, name)
				}
			}
		}
		for key, d := range blk.Directives {
			value := strings.TrimSpace(d.Value)
			if value == "" {
				continue
			}
			if old != nil {
				if was, ok := old.Directives[key]; ok && strings.TrimSpace(was.Value) == value {
					continue
				}
			}
			name := strings.ToLower(strings.TrimPrefix(key, "+"))
			switch {
			case adminOnlyDirectives[name]:
				return fmt.Errorf("%w: %s may only be set by administrators", ErrDelegationViolation, name)
			case userMacroRe.MatchString(value):
				return fmt.Errorf("%w: %s must not use $USERn$ macros", ErrDelegationViolation, name)
			case onDemandMacroRe.MatchString(value):
				return fmt.Errorf("%w: %s must not read the macros of other objects", ErrDelegationViolation, name)
			case name == "check_command" && allowedCommands != nil && !allowedCommands[commandNameOf(value)]:
				return fmt.Errorf("%w: check_command %q is not used by any check yet: ask an administrator to use it first", ErrDelegationViolation, commandNameOf(value))
			}
		}
	}
	return nil
}

// delegatedCommands are the commands that a delegated user may choose: those that already check
// something. It leaves out what administrators wrote to notify, to repair, or for later.
func delegatedCommands(cfg *CompiledConfig) map[string]bool {
	out := make(map[string]bool)
	for _, h := range cfg.Hosts {
		out[commandNameOf(h.CheckCommand)] = true
	}
	for _, s := range cfg.Services {
		out[commandNameOf(s.CheckCommand)] = true
	}
	return out
}

// sameExcept reports whether two lists are equal once the items that skip accepts are left out.
func sameExcept[T any](a, b []T, skip func(T) bool) bool {
	keep := func(list []T) []T {
		out := make([]T, 0, len(list))
		for _, item := range list {
			if !skip(item) {
				out = append(out, item)
			}
		}
		return out
	}
	return reflect.DeepEqual(keep(a), keep(b))
}

// CheckDelegatedChange compares the compiled configuration BEFORE and AFTER a
// delegated edit (save, delete, or rollback) and enforces that:
//   - No global object (commands, contacts, groups, realms, timeperiods, templates,
//     satellites, triggers, modulations, discovery rules, settings, user macros) changed.
//   - Every added host/service belongs to contactName in after, has no event_handler,
//     and if a service, targets a host within contactName's scope.
//   - Every removed host/service belonged to contactName in before.
//   - Every modified host/service belongs to contactName in BOTH before and after
//     (preventing hijacking another team's host or removing one's own contact),
//     and does not add or modify event_handler.
//   - No host moves to a realm where contactName has none.
//
// rawContent is the new content of the file, or "" when it is deleted, and previous the one it
// replaces: see CheckDelegatedRawContent.
func CheckDelegatedChange(before, after *CompiledConfig, rawContent, previous, contactName string) error {
	contactName = strings.TrimSpace(contactName)
	if contactName == "" {
		return fmt.Errorf("%w: delegated user must be linked to a contact", ErrDelegationViolation)
	}
	if before == nil || after == nil {
		return fmt.Errorf("%w: compiled configuration unavailable for semantic delegation check", ErrDelegationViolation)
	}
	if rawContent != "" {
		if err := CheckDelegatedRawContent(rawContent, previous, contactName, delegatedCommands(before)); err != nil {
			return err
		}
	}

	// Non-host/service tables must remain byte-for-byte semantically identical.
	if !reflect.DeepEqual(before.Commands, after.Commands) ||
		!reflect.DeepEqual(before.Contacts, after.Contacts) ||
		!reflect.DeepEqual(before.ContactGrp, after.ContactGrp) ||
		!reflect.DeepEqual(before.TimePeriod, after.TimePeriod) ||
		!reflect.DeepEqual(before.Realms, after.Realms) ||
		!reflect.DeepEqual(before.Satellites, after.Satellites) ||
		!reflect.DeepEqual(before.HostGrp, after.HostGrp) ||
		!reflect.DeepEqual(before.ServiceGrp, after.ServiceGrp) ||
		!reflect.DeepEqual(before.Triggers, after.Triggers) ||
		!reflect.DeepEqual(before.DiscoveryRules, after.DiscoveryRules) ||
		!reflect.DeepEqual(before.CheckMods, after.CheckMods) ||
		!reflect.DeepEqual(before.ResultMods, after.ResultMods) ||
		!reflect.DeepEqual(before.BIMods, after.BIMods) ||
		!reflect.DeepEqual(before.MacroMods, after.MacroMods) ||
		!reflect.DeepEqual(before.UserMacros, after.UserMacros) ||
		!reflect.DeepEqual(before.NotificationWays, after.NotificationWays) ||
		!reflect.DeepEqual(before.SNMPTraps, after.SNMPTraps) ||
		!reflect.DeepEqual(before.CollectorSources, after.CollectorSources) ||
		before.DefaultRealm != after.DefaultRealm ||
		before.IntervalLength != after.IntervalLength ||
		!reflect.DeepEqual(before.GlobalSettings, after.GlobalSettings) {
		return fmt.Errorf("%w: global configuration objects may only be changed by administrators", ErrDelegationViolation)
	}

	beforeScope := scopeForContact(before, contactName)
	afterScope := scopeForContact(after, contactName)

	// Dependencies and escalations may follow the objects of the contact, but not change for others.
	ownHost := func(name string) bool { return beforeScope.hosts[name] || afterScope.hosts[name] }
	ownService := func(host, desc string) bool {
		key := domain.ServiceKey{HostName: host, Description: desc}
		return beforeScope.services[key] || afterScope.services[key]
	}
	if !sameExcept(before.HostDeps, after.HostDeps, func(d domain.HostDependency) bool { return ownHost(d.DependentHostName) }) ||
		!sameExcept(before.ServiceDeps, after.ServiceDeps, func(d domain.ServiceDependency) bool {
			return ownService(d.DependentHostName, d.DependentServiceDescription)
		}) ||
		!sameExcept(before.HostEscs, after.HostEscs, func(e domain.HostEscalation) bool { return ownHost(e.HostName) }) ||
		!sameExcept(before.ServiceEscs, after.ServiceEscs, func(e domain.ServiceEscalation) bool {
			return ownService(e.HostName, e.ServiceDescription)
		}) {
		return fmt.Errorf("%w: dependencies and escalations of other teams may only be changed by administrators", ErrDelegationViolation)
	}

	realms := map[string]bool{before.DefaultRealm: true}
	for name := range beforeScope.hosts {
		realms[before.Hosts[name].Realm] = true
	}
	for name, h := range after.Hosts {
		if old, existed := before.Hosts[name]; (!existed || old.Realm != h.Realm) && afterScope.hosts[name] && !realms[h.Realm] {
			return fmt.Errorf("%w: cannot put host %q in realm %q, where you have no host yet", ErrDelegationViolation, name, h.Realm)
		}
	}

	// Check every host in before ∪ after.
	for name, oldH := range before.Hosts {
		newH, stillExists := after.Hosts[name]
		if !stillExists {
			if !beforeScope.hosts[name] {
				return fmt.Errorf("%w: cannot remove host %q outside your contact scope", ErrDelegationViolation, name)
			}
			continue
		}
		if !reflect.DeepEqual(oldH, newH) {
			if !beforeScope.hosts[name] {
				return fmt.Errorf("%w: cannot modify host %q outside your contact scope", ErrDelegationViolation, name)
			}
			if !afterScope.hosts[name] {
				return fmt.Errorf("%w: cannot remove your contact %q from host %q", ErrDelegationViolation, contactName, name)
			}
			if newH.EventHandler != oldH.EventHandler {
				return fmt.Errorf("%w: cannot set or change event_handler on host %q", ErrDelegationViolation, name)
			}
		}
	}
	for name, newH := range after.Hosts {
		if _, existed := before.Hosts[name]; existed {
			continue
		}
		if !afterScope.hosts[name] {
			return fmt.Errorf("%w: new host %q must include contact %q", ErrDelegationViolation, name, contactName)
		}
		if newH.EventHandler != "" {
			return fmt.Errorf("%w: event_handler is forbidden on new host %q", ErrDelegationViolation, name)
		}
	}

	// Check every service in before ∪ after.
	for key, oldS := range before.Services {
		newS, stillExists := after.Services[key]
		if !stillExists {
			if !beforeScope.services[key] {
				return fmt.Errorf("%w: cannot remove service %q outside your contact scope", ErrDelegationViolation, key.String())
			}
			continue
		}
		if !reflect.DeepEqual(oldS, newS) {
			if !beforeScope.services[key] {
				return fmt.Errorf("%w: cannot modify service %q outside your contact scope", ErrDelegationViolation, key.String())
			}
			if !afterScope.services[key] {
				return fmt.Errorf("%w: cannot remove your contact %q from service %q", ErrDelegationViolation, contactName, key.String())
			}
			if newS.EventHandler != oldS.EventHandler {
				return fmt.Errorf("%w: cannot set or change event_handler on service %q", ErrDelegationViolation, key.String())
			}
		}
	}
	for key, newS := range after.Services {
		if _, existed := before.Services[key]; existed {
			continue
		}
		if !afterScope.services[key] || !afterScope.hosts[key.HostName] {
			return fmt.Errorf("%w: new service %q must belong to a host and contact within your scope", ErrDelegationViolation, key.String())
		}
		if newS.EventHandler != "" {
			return fmt.Errorf("%w: event_handler is forbidden on new service %q", ErrDelegationViolation, key.String())
		}
	}

	return nil
}

// CanDelegatedReadFile reports whether a delegated user with contact scope may read
// a configuration file. Instead of a brittle filename blocklist (D3), it parses the
// file's actual contents:
//   - Any resource_file or main file (nagios.cfg/shinken.cfg) is always denied.
//   - Any file with global settings, $USERn$ macros, templates (register 0), or
//     non-host/service objects (commands, contacts, realms, etc.) is denied.
//   - Empty/comment-only files (which could hold arbitrary notes/passwords) are denied
//     unless explicitly under "delegated/<contact>/".
//   - Every host/service block in the file MUST belong to the contact's scope.
func CanDelegatedReadFile(relPath, content, contactName string, allowsHost func(string) bool, allowsService func(string, string) bool, resourceFiles map[string]bool) bool {
	p := filepath.ToSlash(strings.ToLower(strings.TrimSpace(relPath)))
	base := filepath.Base(p)
	if p == "" || strings.Contains(p, "..") || !strings.HasSuffix(base, ".cfg") {
		return false
	}
	if base == "nagios.cfg" || base == "shinken.cfg" || base == "cgi.cfg" || resourceFiles[p] || resourceFiles[base] {
		return false
	}
	rc, err := ParseText(relPath, content)
	if err != nil || rc == nil {
		return false
	}
	if len(rc.GlobalSettings) > 0 || len(rc.UserMacros) > 0 {
		return false
	}
	if len(rc.Blocks) == 0 {
		prefix := "delegated/" + strings.ToLower(strings.TrimSpace(contactName)) + "/"
		return contactName != "" && strings.HasPrefix(p, prefix)
	}
	for _, blk := range rc.Blocks {
		objType := strings.ToLower(strings.TrimSpace(blk.Type))
		if objType != "host" && objType != "service" {
			return false
		}
		if reg, ok := blk.Directives["register"]; ok && strings.TrimSpace(reg.Value) == "0" {
			return false
		}
		if objType == "host" {
			hName := strings.TrimSpace(blk.Directives["host_name"].Value)
			if hName == "" || !allowsHost(hName) {
				return false
			}
			continue
		}
		hName := strings.TrimSpace(blk.Directives["host_name"].Value)
		sDesc := strings.TrimSpace(blk.Directives["service_description"].Value)
		if hName == "" || sDesc == "" || !allowsService(hName, sDesc) {
			return false
		}
	}
	return true
}
