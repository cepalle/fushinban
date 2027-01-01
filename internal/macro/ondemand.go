// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
)

// maxOnDemandGroupBytes caps total expanded byte length of on-demand group macros
// ($HOSTADDRESS:group:sep$, $SERVICEOUTPUT:group:sep$, etc.) to prevent memory bombs
// on large groups.
const maxOnDemandGroupBytes = 64 * 1024

// expandOnDemand expands $PREFIX:target$: the macro $PREFIX$ of the object that target names. The
// target is "host", "host:service", ":service" for a service of the host of the context, "contact",
// or the name of a group. With "group:delimiter" the macro has the values of all the members of
// the group.
func expandOnDemand(prefix, target string, ctx *Context) (string, bool) {
	if target == "" {
		return "", false
	}
	var upperBuf [64]byte
	upper := toUpperStack(prefix, &upperBuf)

	switch upper {
	case "ISVALIDTIME", "NEXTVALIDTIME":
		return expandValidTime(upper, target, ctx)
	case "LONGDATETIME", "SHORTDATETIME", "DATE", "TIME", "TIMET":
		return lookupMisc(upper, ctx)
	}
	if ctx.OnDemand == nil {
		return "", false
	}
	switch subjectOf(upper) {
	case subjectHost:
		return expandForHost(prefix, upper, target, ctx)
	case subjectService:
		return expandForService(prefix, upper, target, ctx)
	case subjectContact:
		return expandForContact(prefix, upper, target, ctx)
	case subjectHostGroup:
		if hg := ctx.hostGroup(target); hg != nil {
			on := *ctx
			on.HostGroup = hg
			return lookupStandard(upper, &on)
		}
	case subjectServiceGroup:
		if sg := ctx.serviceGroup(target); sg != nil {
			on := *ctx
			on.ServiceGroup = sg
			return lookupStandard(upper, &on)
		}
	case subjectContactGroup:
		if cg := ctx.contactGroup(target); cg != nil {
			on := *ctx
			on.ContactGroup = cg
			return lookupStandard(upper, &on)
		}
	case subjectNone:
	}
	return "", false
}

func expandValidTime(upper, target string, ctx *Context) (string, bool) {
	if ctx.TimePeriods == nil {
		return "", false
	}
	period, stamp, _ := strings.Cut(target, ":")
	period = strings.TrimSpace(period)
	if period == "" || ctx.Now.IsZero() {
		return "", false
	}
	at := ctx.Now
	if sec, err := strconv.ParseInt(strings.TrimSpace(stamp), 10, 64); err == nil && sec > 0 {
		at = time.Unix(sec, 0).UTC()
	}
	loc := effectiveLocation(ctx)
	if upper == "ISVALIDTIME" {
		if ctx.TimePeriods.IsActiveInLocation(period, at, loc) {
			return "1", true
		}
		return "0", true
	}
	if at.Before(ctx.Now) {
		at = ctx.Now
	}
	if ctx.TimePeriods.IsActiveInLocation(period, at, loc) {
		return strconv.FormatInt(at.Unix(), 10), true
	}
	next, ok := ctx.TimePeriods.NextValidTimeInLocation(period, at, loc)
	if !ok {
		return "0", true
	}
	return strconv.FormatInt(next.Unix(), 10), true
}

// memberValues joins the values of a macro for the members of a group, those without any left out,
// bounded to maxOnDemandGroupBytes.
type memberValues struct {
	delimiter string
	text      strings.Builder
	some      bool
}

func (m *memberValues) add(value string, ok bool) bool {
	if !ok {
		return true
	}
	need := len(value)
	if m.some {
		need += len(m.delimiter)
	}
	if m.text.Len()+need > maxOnDemandGroupBytes {
		if !m.some && len(value) > maxOnDemandGroupBytes {
			cut := maxOnDemandGroupBytes
			for cut > 0 && !utf8.RuneStart(value[cut]) {
				cut--
			}
			m.text.WriteString(value[:cut])
			m.some = true
		}
		return false
	}
	if m.some {
		m.text.WriteString(m.delimiter)
	}
	m.some = true
	m.text.WriteString(value)
	return true
}

func expandForHost(prefix, upper, target string, ctx *Context) (string, bool) {
	if h, st := ctx.OnDemand.LookupHost(target); h != nil || st != nil {
		return onHost(prefix, upper, h, st, ctx)
	}
	if name, delimiter, ok := strings.Cut(target, ":"); ok {
		if hg := ctx.hostGroup(name); hg != nil {
			all := memberValues{delimiter: delimiter}
			for _, member := range hg.Members {
				if h, st := ctx.OnDemand.LookupHost(member); h != nil || st != nil {
					if !all.add(onHost(prefix, upper, h, st, ctx)) {
						break
					}
				}
			}
			return all.text.String(), true
		}
	}
	// The state of a group is the worst one of its members.
	if upper == "HOSTSTATE" || upper == "HOSTSTATEID" {
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if _, members := gl.LookupHostGroup(target); len(members) > 0 {
				return onHost(prefix, upper, nil, &domain.HostStatus{State: worstHostState(members)}, ctx)
			}
		}
	}
	if upper == "HOSTSTATEID" {
		return "2", true // as Nagios answers about a host it does not know
	}
	return "", false
}

func expandForService(prefix, upper, target string, ctx *Context) (string, bool) {
	name, rest, ok := strings.Cut(target, ":")
	if !ok || rest == "" {
		return "", false
	}
	host := name
	if host == "" {
		if host = hostName(ctx.Host, ctx.HostStatus); host == "" {
			return "", false
		}
	}
	if s, st := ctx.OnDemand.LookupService(host, rest); s != nil || st != nil {
		return onService(prefix, upper, s, st, ctx)
	}
	if sg := ctx.serviceGroup(name); sg != nil {
		all := memberValues{delimiter: rest}
		for _, member := range sg.Members {
			if s, st := ctx.OnDemand.LookupService(member.HostName, member.Description); s != nil || st != nil {
				if !all.add(onService(prefix, upper, s, st, ctx)) {
					break
				}
			}
		}
		return all.text.String(), true
	}
	if upper == "SERVICESTATE" || upper == "SERVICESTATEID" {
		if state, found := worstServiceState(ctx.hostGroup(name), rest, ctx.OnDemand); found {
			return onService(prefix, upper, nil, &domain.ServiceStatus{State: state}, ctx)
		}
	}
	if upper == "SERVICESTATEID" {
		return "3", true // as Nagios answers about a service it does not know
	}
	return "", false
}

func expandForContact(prefix, upper, target string, ctx *Context) (string, bool) {
	if c := ctx.contact(target); c != nil {
		return onContact(prefix, upper, c, ctx)
	}
	name, delimiter, ok := strings.Cut(target, ":")
	if !ok {
		return "", false
	}
	cg := ctx.contactGroup(name)
	if cg == nil {
		return "", false
	}
	all := memberValues{delimiter: delimiter}
	for _, member := range cg.Members {
		if c := ctx.contact(member); c != nil {
			if !all.add(onContact(prefix, upper, c, ctx)) {
				break
			}
		}
	}
	return all.text.String(), true
}

// forOther returns a copy of ctx without what is about its own objects only.
func (ctx *Context) forOther() Context {
	on := *ctx
	on.AckAuthorName, on.AckAuthorAlias = "", ""
	return on
}

func onHost(prefix, upper string, h *domain.Host, st *domain.HostStatus, ctx *Context) (string, bool) {
	on := ctx.forOther()
	on.Host, on.HostStatus = h, st
	on.Service, on.ServiceStatus, on.HostGroup, on.ServiceGroup = nil, nil, nil, nil
	return lookupObject(prefix, upper, &on)
}

func onService(prefix, upper string, s *domain.Service, st *domain.ServiceStatus, ctx *Context) (string, bool) {
	on := ctx.forOther()
	on.Service, on.ServiceStatus, on.HostGroup, on.ServiceGroup = s, st, nil, nil
	if s != nil && (strings.HasPrefix(upper, "SERVICENOTES") || upper == "SERVICEACTIONURL") {
		// These may contain the macros of the host of the service.
		on.Host, on.HostStatus = ctx.OnDemand.LookupHost(s.HostName)
	}
	return lookupObject(prefix, upper, &on)
}

func onContact(prefix, upper string, c *domain.Contact, ctx *Context) (string, bool) {
	on := ctx.forOther()
	on.Contact, on.ContactGroup, on.ContactGroups = c, nil, nil
	return lookupObject(prefix, upper, &on)
}

func lookupObject(prefix, upper string, ctx *Context) (string, bool) {
	if upper[0] == '_' {
		return lookupCustom(prefix, upper, ctx)
	}
	return lookupStandard(upper, ctx)
}

func worstHostState(members []*domain.HostStatus) domain.HostState {
	worst := domain.HostUp
	for _, st := range members {
		if st == nil {
			continue
		}
		switch st.State {
		case domain.HostDown:
			return domain.HostDown
		case domain.HostUnreachable:
			worst = domain.HostUnreachable
		case domain.HostPending:
			if worst == domain.HostUp {
				worst = domain.HostPending
			}
		case domain.HostUp:
		}
	}
	return worst
}

// worstServiceState returns the worst state of the service of this description on the hosts of a
// group, and whether one of them has it.
func worstServiceState(hg *domain.HostGroup, desc string, lookup OnDemandLookup) (worst domain.ServiceState, found bool) {
	if hg == nil {
		return worst, false
	}
	for _, host := range hg.Members {
		_, st := lookup.LookupService(host, desc)
		if st != nil && (!found || st.State.Severity() > worst.Severity()) {
			worst, found = st.State, true
		}
	}
	return worst, found
}
