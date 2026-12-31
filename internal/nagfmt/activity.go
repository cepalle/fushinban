// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"fmt"
	"hash/maphash"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Activity counts what happened lately, which only status.dat tells. It is not safe for
// concurrent use.
type Activity struct {
	minutes  [activityMinutes]minute
	seed     maphash.Seed
	checks   map[uint64]int64 // when each object, by hash, was last checked
	contacts map[string]contactTimes
}

const activityMinutes = 15

type minute struct {
	at     int64 // in minutes since 1970
	counts activityCounts
}

type activityCounts struct {
	activeHosts, passiveHosts, activeServices, passiveServices, commands int
}

// contactTimes is when a contact was last told of a host, and of a service.
type contactTimes struct{ host, service time.Time }

func (a *Activity) minute(at time.Time) *activityCounts {
	n := at.Unix() / 60
	m := &a.minutes[n%activityMinutes]
	if m.at != n {
		*m = minute{at: n}
	}
	return &m.counts
}

// Note takes the commands and the notifications in.
func (a *Activity) Note(b *domain.Brok) {
	switch b.Type {
	case domain.BrokExternalCommand:
		a.minute(b.Timestamp).commands++
	case domain.BrokNotification:
		n, ok := decode[domain.NotificationLogEntry](b)
		if !ok || n.ContactName == "" {
			return
		}
		if a.contacts == nil {
			a.contacts = make(map[string]contactTimes)
		}
		t := a.contacts[n.ContactName]
		if isService(n.ObjectType, n.ServiceDesc) {
			t.service = b.Timestamp
		} else {
			t.host = b.Timestamp
		}
		a.contacts[n.ContactName] = t
	default:
	}
}

// Observe counts the checks made since the last time it was called: at most one an object.
func (a *Activity) Observe(s *State) {
	const passive = 1
	if a.checks == nil {
		a.seed, a.checks = maphash.MakeSeed(), make(map[uint64]int64, len(s.Hosts)+len(s.Services))
	}
	made := func(host, desc string, last *time.Time) *activityCounts {
		if last == nil {
			return nil
		}
		key, at := maphash.Comparable(a.seed, domain.ServiceKey{HostName: host, Description: desc}), last.UnixNano()
		if a.checks[key] == at {
			return nil
		}
		a.checks[key] = at
		if last.Before(s.StartedAt) || last.After(s.Now) || s.Now.Sub(*last) >= activityMinutes*time.Minute {
			return nil
		}
		return a.minute(*last)
	}
	for i := range s.Hosts {
		h := &s.Hosts[i]
		if c := made(h.Name, "", h.LastCheck); c != nil && h.CheckType == passive {
			c.passiveHosts++
		} else if c != nil {
			c.activeHosts++
		}
	}
	for i := range s.Services {
		svc := &s.Services[i]
		if c := made(svc.HostName, svc.Description, svc.LastCheck); c != nil && svc.CheckType == passive {
			c.passiveServices++
		} else if c != nil {
			c.activeServices++
		}
	}
}

// write tells how much was done in the last 1, 5 and 15 minutes. All the checks of this program
// are scheduled, and run at the same time as others.
func (a *Activity) write(b *blocks, now time.Time) {
	var last [3]activityCounts
	for i := range a.minutes {
		m := &a.minutes[i]
		age := now.Unix()/60 - m.at
		for j, minutes := range []int64{1, 5, 15} {
			if m.at > 0 && age >= 0 && age <= minutes {
				last[j].activeHosts += m.counts.activeHosts
				last[j].passiveHosts += m.counts.passiveHosts
				last[j].activeServices += m.counts.activeServices
				last[j].passiveServices += m.counts.passiveServices
				last[j].commands += m.counts.commands
			}
		}
	}
	stats := func(name string, value func(*activityCounts) int) {
		b.raw(name+"_stats", fmt.Sprintf("%d,%d,%d", value(&last[0]), value(&last[1]), value(&last[2])))
	}
	none := func(*activityCounts) int { return 0 }
	stats("active_scheduled_host_check", func(c *activityCounts) int { return c.activeHosts })
	stats("active_ondemand_host_check", none)
	stats("passive_host_check", func(c *activityCounts) int { return c.passiveHosts })
	stats("active_scheduled_service_check", func(c *activityCounts) int { return c.activeServices })
	stats("active_ondemand_service_check", none)
	stats("passive_service_check", func(c *activityCounts) int { return c.passiveServices })
	stats("cached_host_check", none)
	stats("cached_service_check", none)
	stats("external_command", func(c *activityCounts) int { return c.commands })
	stats("parallel_host_check", func(c *activityCounts) int { return c.activeHosts })
	stats("serial_host_check", none)
}
