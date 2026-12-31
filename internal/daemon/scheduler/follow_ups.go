// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"cmp"
	"strings"
	"time"
	"uuid"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// Timeouts of Nagios for the commands that follow a check.
const (
	defaultObsessTimeout   = 15 * time.Second
	defaultPerfdataTimeout = 5 * time.Second
	followUpWarningEvery   = time.Minute
)

// followUps are the commands that follow each check: OCSP, OCHP and performance data. Nobody is
// told anything by them, and there can be as many as checks. So, unlike alerts, they are neither
// recorded nor reported on: each is handed over once, and dropped when Reactionners cannot
// follow. Guarded by Daemon.mu.
type followUps struct {
	queue   alertQueue
	dropped int
	warned  time.Time
}

// followUpLocked queues a command that follows the check of an object.
func (d *Daemon) followUpLocked(key checkKey, cfg *objectConfig, spec string, timeout time.Duration, fx *effects) {
	subject := d.commandSubjectLocked(key, fx.now)
	cmd, found, err := d.resolveCommandLocked(spec, &subject, nil, &message{}, fx.now)
	if !found || err != nil {
		fx.warn("cannot run a command after a check", "object", key.String(), "command", cmd.name, "found", found, "err", err)
		return
	}
	req := domain.NotificationRequest{
		ID:          uuid.New().String(),
		Kind:        domain.NotificationKindFollowUp,
		ObjectType:  key.objectType,
		HostName:    key.hostName,
		ServiceDesc: key.svcDesc,
		CommandName: cmd.name,
		Command:     spec,
		CommandLine: cmd.line,
		CommandArgs: cmd.args,
		Env:         cmd.env,
		Timeout:     timeout,
		CreatedAt:   fx.now,
		Realm:       cfg.realm,
		Scheduler:   d.opts.Name,
		Attempt:     1,
	}
	a := &queuedAlert{entry: domain.OutboxEntry{ID: req.ID, Request: req}, route: d.alertRouteLocked(&req)}
	if _, ok := d.follow.queue.push(a); ok {
		d.notifyActionWaitersLocked()
		return
	}
	d.statDroppedActions.Add(1)
	d.follow.dropped++
	if fx.now.Sub(d.follow.warned) >= followUpWarningEvery {
		fx.warn("the reactionners do not run the commands that follow checks fast enough, dropping some", "dropped", d.follow.dropped)
		d.follow.warned, d.follow.dropped = fx.now, 0
	}
}

func (d *Daemon) leaseFollowUpsLocked(req *rpc.LeaseActionsRequest, limit int, now time.Time) []domain.NotificationRequest {
	if limit <= 0 {
		return nil
	}
	var out []domain.NotificationRequest
	for _, a := range d.follow.queue.popWithTags(req.Realm, req.Tags, limit, now) {
		out = append(out, a.entry.Request)
	}
	return out
}

// obsessLocked has the OCSP or OCHP command run after a check, for the objects that want it.
func (d *Daemon) obsessLocked(key checkKey, cfg *objectConfig, fx *effects) {
	on, command, timeout := d.program.ObsessOverServices, d.globalSettings.OCSPCommand, d.globalSettings.OCSPTimeout
	if key.isHost() {
		on, command, timeout = d.program.ObsessOverHosts, d.globalSettings.OCHPCommand, d.globalSettings.OCHPTimeout
	}
	if on && cfg.obsess && command != "" {
		d.followUpLocked(key, cfg, command, cmp.Or(max(timeout, 0), defaultObsessTimeout), fx)
	}
}

// exportPerfdataLocked gives the performance data of a check to the command and to the file that
// the configuration names.
func (d *Daemon) exportPerfdataLocked(key checkKey, cfg *objectConfig, raw string, fx *effects) {
	export := &d.globalSettings.ServicePerfdata
	if key.isHost() {
		export = &d.globalSettings.HostPerfdata
	}
	if raw == "" && export.SkipEmpty {
		return
	}
	if export.Command != "" {
		d.followUpLocked(key, cfg, export.Command, cmp.Or(max(d.globalSettings.PerfdataTimeout, 0), defaultPerfdataTimeout), fx)
	}
	if export.File == "" || !d.globalSettings.Files.InUse {
		return
	}
	subject := d.commandSubjectLocked(key, fx.now)
	subject.hostStatus = d.materializedHostCopyLocked(subject.hostStatus, true, true)
	subject.serviceStatus = d.materializedSvcCopyLocked(subject.serviceStatus, true, true)
	line := macro.Resolve(export.Template, d.macroContextLocked(&subject, nil, &message{}, fx.now))
	fx.publish(domain.BrokPerfdataLine, domain.PerfdataLine{
		ObjectType: key.objectType,
		HostName:   key.hostName,
		Line:       strings.ReplaceAll(line, "\n", " "),
	})
}
