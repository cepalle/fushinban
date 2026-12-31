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

// message is what a command tells: the type of notification, who wrote what, and who gets it.
type message struct {
	typ             domain.NotificationType
	author, comment string
	recipients      string // the names of all of them
	escalated       bool
}

// command is a command of the configuration for one object, its macros expanded.
type command struct {
	name string
	line string
	args []string
	env  map[string]string
}

// macroContextLocked gives macros their values for a command about subject. contact is nil when
// the command is not for someone.
func (d *Daemon) macroContextLocked(subject *commandSubject, contact *domain.Contact, msg *message, now time.Time) macro.Context {
	return macro.Context{
		GlobalSettings:          &d.globalSettings,
		Host:                    subject.host,
		HostStatus:              subject.hostStatus,
		Service:                 subject.service,
		ServiceStatus:           subject.serviceStatus,
		Contact:                 contact,
		OnDemand:                lockedOnDemandLookup{d: d},
		TimePeriods:             d.periods,
		Location:                d.location,
		ProgramStartTime:        d.startedAt,
		EventStartTime:          d.activatedAt,
		NotificationType:        msg.typ,
		NotificationComment:     msg.comment,
		NotificationAuthor:      msg.author,
		NotificationIsEscalated: msg.escalated,
		NotificationRecipients:  msg.recipients,
		UserMacros:              d.userMacros,
		Now:                     now,
	}
}

// resolveCommandLocked prepares the command that spec ("name!arg1!arg2") calls, about subject.
// found is false when the configuration does not have it. Macros are expanded in each argument
// of the command line, never in the line itself: their values cannot add arguments.
func (d *Daemon) resolveCommandLocked(spec string, subject *commandSubject, contact *domain.Contact, msg *message, now time.Time) (cmd command, found bool, err error) {
	var args []string
	cmd.name, args = macro.SplitCommandCall(spec)
	configured, ok := d.commands[cmd.name]
	line, compiled := configured.CommandLine, d.compiledCmds[cmd.name]
	if !ok {
		if !strings.HasPrefix(spec, "builtin://") {
			return cmd, false, nil
		}
		line, args, compiled = spec, nil, nil
	}
	mctx := d.macroContextLocked(subject, contact, msg, now)
	hostStatus, serviceStatus := mctx.HostStatus, mctx.ServiceStatus
	mctx.Args, mctx.IllegalChars = args, d.globalSettings.IllegalMacroOutputChars

	if compiled != nil {
		needs := compiled.OutputNeeds()
		mctx.HostStatus = d.materializedHostCopyLocked(hostStatus, needs.HostOutput, needs.HostLongOutput)
		mctx.ServiceStatus = d.materializedSvcCopyLocked(serviceStatus, needs.ServiceOutput, needs.ServiceLongOutput)
		cmd.args = compiled.ResolveArgs(&mctx)
	} else {
		hostOut, hostLong, svcOut, svcLong := commandOutputNeeds(line)
		mctx.HostStatus = d.materializedHostCopyLocked(hostStatus, hostOut, hostLong)
		mctx.ServiceStatus = d.materializedSvcCopyLocked(serviceStatus, svcOut, svcLong)
		if cmd.args, err = macro.ResolveArgs(line, mctx); err != nil {
			d.statErrors.Add(1)
			return cmd, true, err
		}
	}
	cmd.line = strings.Join(cmd.args, " ")
	if isOn(d.globalSettings.EnableEnvironmentMacros) {
		mctx.IllegalChars = ""
		mctx.HostStatus = d.materializedHostCopyLocked(hostStatus, true, true)
		mctx.ServiceStatus = d.materializedSvcCopyLocked(serviceStatus, true, true)
		cmd.env = commandEnvironment(mctx)
	}
	return cmd, true, nil
}

func commandOutputNeeds(cmdLine string) (needHostOut, needHostLong, needSvcOut, needSvcLong bool) {
	if !strings.ContainsRune(cmdLine, '$') {
		return false, false, false, false
	}
	upper := strings.ToUpper(cmdLine)
	if !strings.Contains(upper, "OUTPUT") {
		return false, false, false, false
	}
	needHostOut = strings.Contains(upper, "$HOSTOUTPUT$") || strings.Contains(upper, "$HOSTOUTPUT:")
	needHostLong = strings.Contains(upper, "$LONGHOSTOUTPUT$") || strings.Contains(upper, "$LONGHOSTOUTPUT:")
	needSvcOut = strings.Contains(upper, "$SERVICEOUTPUT$") || strings.Contains(upper, "$SERVICEOUTPUT:")
	needSvcLong = strings.Contains(upper, "$LONGSERVICEOUTPUT$") || strings.Contains(upper, "$LONGSERVICEOUTPUT:")
	if !needHostOut && !needHostLong && !needSvcOut && !needSvcLong {
		// Unknown macro containing OUTPUT: materialize conservatively.
		return true, true, true, true
	}
	return needHostOut, needHostLong, needSvcOut, needSvcLong
}

// commandEnvironment returns the macros given to a command as environment variables. $USERn$
// macros and the custom variables whose name looks like a secret are left out: every child
// process could read them.
func commandEnvironment(mctx macro.Context) map[string]string {
	env := macro.BuildEnvMacros(mctx, "NAGIOS_")
	for name := range env {
		if strings.HasPrefix(name, "NAGIOS__") && isSensitiveEnvKey(name) {
			delete(env, name)
		}
	}
	return env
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
