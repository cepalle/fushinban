// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// commandSubject is the object a command is about, with the macro modulations in force applied
// to its custom variables.
type commandSubject struct {
	host          *domain.Host
	hostStatus    *domain.HostStatus
	service       *domain.Service // nil when the command is about the host itself
	serviceStatus *domain.ServiceStatus
	// modulations are the macro modulations of the object itself.
	modulations []string
}

func (d *Daemon) commandSubjectLocked(key checkKey, now time.Time) commandSubject {
	h := d.hostCfg[key.hostName]
	vars, mods := d.applyMacroModulationsLocked(h.CustomVars, h.MacroModulations, now)
	h.CustomVars = vars
	subject := commandSubject{host: &h, hostStatus: d.hosts[key.hostName], modulations: mods}
	if key.isHost() {
		return subject
	}
	s := d.svcCfg[key.service()]
	s.CustomVars, subject.modulations = d.applyMacroModulationsLocked(s.CustomVars, s.MacroModulations, now)
	subject.service, subject.serviceStatus = &s, d.svcs[key.service()]
	return subject
}

// message is what a command tells: the type of notification, and who wrote what.
type message struct {
	typ             domain.NotificationType
	author, comment string
}

func (d *Daemon) sanitizeMacroOutputLocked(s string) string {
	if d.globalSettings.IllegalMacroOutputChars == "" || s == "" {
		return s
	}
	return macro.StripIllegalChars(s, d.globalSettings.IllegalMacroOutputChars)
}

// isSensitiveEnvKey reports whether the name of a variable tells that it holds a secret.
func isSensitiveEnvKey(name string) bool {
	name = strings.ToUpper(name)
	for _, needle := range []string{"SECRET", "PASSWORD", "PASSWD", "TOKEN", "AUTH", "CRED", "DATABASE_URL", "DSN", "PRIVATE_KEY", "API_KEY"} {
		if strings.Contains(name, needle) {
			return true
		}
	}
	return false
}

// envMacrosLocked returns the macros given to a command as environment variables, nil unless
// enable_environment_macros is on. $USERn$ macros and the custom variables whose name looks like
// a secret are left out: every child process could read them.
func (d *Daemon) envMacrosLocked(subject *commandSubject, contact *domain.Contact, msg message, now time.Time) map[string]string {
	if d.globalSettings.EnableEnvironmentMacros == nil || !*d.globalSettings.EnableEnvironmentMacros {
		return nil
	}
	env := macro.BuildEnvMacros(macro.Context{
		Host:                subject.host,
		HostStatus:          d.materializedHostCopyLocked(subject.hostStatus, true, true),
		Service:             subject.service,
		ServiceStatus:       d.materializedSvcCopyLocked(subject.serviceStatus, true, true),
		Contact:             contact,
		OnDemand:            lockedOnDemandLookup{d: d},
		NotificationType:    msg.typ,
		NotificationComment: d.sanitizeMacroOutputLocked(msg.comment),
		NotificationAuthor:  msg.author,
		Now:                 now,
	}, "NAGIOS_")
	for name := range env {
		if isSensitiveEnvKey(name) {
			delete(env, name)
		}
	}
	return env
}
