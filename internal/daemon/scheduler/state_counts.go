// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/macro"
)

// standing is what the $TOTAL...$ macros count about an object.
type standing struct {
	objectType domain.ObjectType
	code       int
	handled    bool // somebody knows about the problem, or chose not to
}

// stateCounts keeps the totals up to date, so that a macro does not walk through every object.
// It only remembers the objects that are not fine. Guarded by Daemon.mu.
type stateCounts struct {
	standings map[checkKey]standing
	totals    map[standing]int
}

func newStateCounts() stateCounts {
	return stateCounts{standings: make(map[checkKey]standing), totals: make(map[standing]int)}
}

func (c *stateCounts) set(key checkKey, now standing, fine bool) {
	before, counted := c.standings[key]
	if counted && !fine && before == now {
		return
	}
	if counted {
		c.totals[before]--
		delete(c.standings, key)
	}
	if !fine {
		c.totals[now]++
		c.standings[key] = now
	}
}

// count returns how many objects are in a state, and how many of them nobody handles.
func (c *stateCounts) count(obj domain.ObjectType, code int) (all, unhandled int) {
	unhandled = c.totals[standing{objectType: obj, code: code}]
	return unhandled + c.totals[standing{objectType: obj, code: code, handled: true}], unhandled
}

func (d *Daemon) countStateLocked(key checkKey, st *liveStatus) {
	fine := st.code == int(domain.ServiceOK)
	if key.isHost() {
		fine = st.code == int(domain.HostUp)
	}
	d.counts.set(key, standing{
		objectType: key.objectType,
		code:       st.code,
		handled:    st.problem && (*st.acknowledged || *st.inDowntime || !*st.activeChecks),
	}, fine)
}

func (d *Daemon) recountStatesLocked() {
	d.counts = newStateCounts()
	for _, key := range d.objectsLocked() {
		st, _ := d.statusLocked(key)
		d.countStateLocked(key, &st)
	}
}

func (d *Daemon) summaryStatsLocked() *macro.SummaryStats {
	var ss macro.SummaryStats
	c := &d.counts
	ss.TotalHostsDown, ss.TotalHostsDownUnhandled = c.count(domain.ObjectHost, int(domain.HostDown))
	ss.TotalHostsUnreachable, ss.TotalHostsUnreachableUnhandled = c.count(domain.ObjectHost, int(domain.HostUnreachable))
	ss.TotalHostProblems = ss.TotalHostsDown + ss.TotalHostsUnreachable
	ss.TotalHostProblemsUnhandled = ss.TotalHostsDownUnhandled + ss.TotalHostsUnreachableUnhandled
	pending, _ := c.count(domain.ObjectHost, int(domain.HostPending))
	ss.TotalHostsUp = len(d.hosts) - ss.TotalHostProblems - pending

	ss.TotalServicesWarning, ss.TotalServicesWarningUnhandled = c.count(domain.ObjectService, int(domain.ServiceWarning))
	ss.TotalServicesCritical, ss.TotalServicesCriticalUnhandled = c.count(domain.ObjectService, int(domain.ServiceCritical))
	ss.TotalServicesUnknown, ss.TotalServicesUnknownUnhandled = c.count(domain.ObjectService, int(domain.ServiceUnknown))
	ss.TotalServiceProblems = ss.TotalServicesWarning + ss.TotalServicesCritical + ss.TotalServicesUnknown
	ss.TotalServiceProblemsUnhandled = ss.TotalServicesWarningUnhandled + ss.TotalServicesCriticalUnhandled + ss.TotalServicesUnknownUnhandled
	pending, _ = c.count(domain.ObjectService, int(domain.ServicePending))
	ss.TotalServicesOK = len(d.svcs) - ss.TotalServiceProblems - pending
	return &ss
}
