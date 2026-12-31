// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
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

// CheckDelegatedRawContent verifies that raw .cfg text written by a delegated user
// contains ONLY concrete host/service definitions (no register 0 templates, no
// commands/contacts/realms/groups/global settings/user macros, and no event_handler).
func CheckDelegatedRawContent(content, contactName string, allowedCommands map[string]bool) error {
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
	for _, blk := range rc.Blocks {
		objType := strings.ToLower(strings.TrimSpace(blk.Type))
		if objType != "host" && objType != "service" {
			return fmt.Errorf("%w: object type %q may only be edited by administrators", ErrDelegationViolation, objType)
		}
		if reg, ok := blk.Directives["register"]; ok && strings.TrimSpace(reg.Value) == "0" {
			return fmt.Errorf("%w: templates (register 0) may only be edited by administrators", ErrDelegationViolation)
		}
		if eh, ok := blk.Directives["event_handler"]; ok && strings.TrimSpace(eh.Value) != "" {
			return fmt.Errorf("%w: event_handler directives are forbidden for delegated users", ErrDelegationViolation)
		}
		if len(allowedCommands) > 0 {
			if cc, ok := blk.Directives["check_command"]; ok && strings.TrimSpace(cc.Value) != "" {
				cmdName := commandNameOf(cc.Value)
				if !allowedCommands[cmdName] {
					return fmt.Errorf("%w: check_command %q is not in the delegated allowlist", ErrDelegationViolation, cmdName)
				}
			}
		}
	}
	return nil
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
func CheckDelegatedChange(before, after *CompiledConfig, rawContent, contactName string, allowedCommands map[string]bool) error {
	contactName = strings.TrimSpace(contactName)
	if contactName == "" {
		return fmt.Errorf("%w: delegated user must be linked to a contact", ErrDelegationViolation)
	}
	if rawContent != "" {
		if err := CheckDelegatedRawContent(rawContent, contactName, allowedCommands); err != nil {
			return err
		}
	}
	if before == nil || after == nil {
		return fmt.Errorf("%w: compiled configuration unavailable for semantic delegation check", ErrDelegationViolation)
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
		!reflect.DeepEqual(before.GlobalSettings, after.GlobalSettings) {
		return fmt.Errorf("%w: global configuration objects may only be changed by administrators", ErrDelegationViolation)
	}

	beforeScope := scopeForContact(before, contactName)
	afterScope := scopeForContact(after, contactName)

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
			if len(allowedCommands) > 0 && newH.CheckCommand != "" && !allowedCommands[commandNameOf(newH.CheckCommand)] {
				return fmt.Errorf("%w: check_command %q on host %q is not allowed", ErrDelegationViolation, commandNameOf(newH.CheckCommand), name)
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
		if len(allowedCommands) > 0 && newH.CheckCommand != "" && !allowedCommands[commandNameOf(newH.CheckCommand)] {
			return fmt.Errorf("%w: check_command %q on host %q is not allowed", ErrDelegationViolation, commandNameOf(newH.CheckCommand), name)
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
			if len(allowedCommands) > 0 && newS.CheckCommand != "" && !allowedCommands[commandNameOf(newS.CheckCommand)] {
				return fmt.Errorf("%w: check_command %q on service %q is not allowed", ErrDelegationViolation, commandNameOf(newS.CheckCommand), key.String())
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
		if len(allowedCommands) > 0 && newS.CheckCommand != "" && !allowedCommands[commandNameOf(newS.CheckCommand)] {
			return fmt.Errorf("%w: check_command %q on service %q is not allowed", ErrDelegationViolation, commandNameOf(newS.CheckCommand), key.String())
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
