// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import "github.com/cepalle/shinken-go/internal/domain"

// OnDemandLookup finds the objects that on-demand macros such as $HOSTSTATE:other$ or
// $SERVICESTATE:host:svc$ name. It may implement the other lookups of this file too, for the
// macros that need them.
type OnDemandLookup interface {
	LookupHost(name string) (*domain.Host, *domain.HostStatus)
	LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus)
}

// GroupLookup finds host groups and service groups, with the statuses of their members.
type GroupLookup interface {
	LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus)
	LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus)
}

// ContactLookup finds contacts and contact groups, nil when there is none.
type ContactLookup interface {
	LookupContact(name string) *domain.Contact
	LookupContactGroup(name string) *domain.ContactGroup
	// ContactGroupsOf returns the names of all the groups of a contact, those it is in through
	// another group included.
	ContactGroupsOf(contact string) []string
}

// SummaryProvider gives the values of $TOTALHOSTSUP$, $TOTALSERVICESOK$, etc.
type SummaryProvider interface {
	GetSummary() *SummaryStats
}

// ContactSummaryProvider counts the objects of one contact only: a notification command tells its
// contact about these.
type ContactSummaryProvider interface {
	SummaryOf(contact string) *SummaryStats
}

// HostServicesProvider counts the services of a host.
type HostServicesProvider interface {
	HostServices(host string) HostServices
}

// HostServices is what the $TOTALHOSTSERVICES...$ macros of a host say.
type HostServices struct {
	Total, OK, Warning, Unknown, Critical int
	// Importance is the sum of the importances of the services.
	Importance int
}

// SummaryStats holds aggregate host/service counts for Nagios summary macros.
type SummaryStats struct {
	TotalHostsUp                   int
	TotalHostsDown                 int
	TotalHostsUnreachable          int
	TotalHostProblems              int
	TotalHostProblemsUnhandled     int
	TotalHostsDownUnhandled        int
	TotalHostsUnreachableUnhandled int
	TotalServicesOK                int
	TotalServicesWarning           int
	TotalServicesCritical          int
	TotalServicesUnknown           int
	TotalServiceProblems           int
	TotalServiceProblemsUnhandled  int
	TotalServicesWarningUnhandled  int
	TotalServicesCriticalUnhandled int
	TotalServicesUnknownUnhandled  int
}

func (ctx *Context) hostGroup(name string) *domain.HostGroup {
	if gl, ok := ctx.OnDemand.(GroupLookup); ok && name != "" {
		hg, _ := gl.LookupHostGroup(name)
		return hg
	}
	return nil
}

func (ctx *Context) serviceGroup(name string) *domain.ServiceGroup {
	if gl, ok := ctx.OnDemand.(GroupLookup); ok && name != "" {
		sg, _ := gl.LookupServiceGroup(name)
		return sg
	}
	return nil
}

func (ctx *Context) contact(name string) *domain.Contact {
	if cl, ok := ctx.OnDemand.(ContactLookup); ok && name != "" {
		return cl.LookupContact(name)
	}
	return nil
}

func (ctx *Context) contactGroup(name string) *domain.ContactGroup {
	if cl, ok := ctx.OnDemand.(ContactLookup); ok && name != "" {
		return cl.LookupContactGroup(name)
	}
	return nil
}

// summary returns the totals to show: those of the objects of the contact, when there is one.
func (ctx *Context) summary() *SummaryStats {
	if ctx.Summary != nil {
		return ctx.Summary
	}
	if cp, ok := ctx.OnDemand.(ContactSummaryProvider); ok && ctx.Contact != nil {
		return cp.SummaryOf(ctx.Contact.Name)
	}
	if sp, ok := ctx.OnDemand.(SummaryProvider); ok {
		return sp.GetSummary()
	}
	return nil
}
