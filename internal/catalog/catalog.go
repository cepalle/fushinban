// SPDX-License-Identifier: AGPL-3.0-or-later

// Package catalog is the read-only view that Brokers and the API keep of the compiled
// configuration: the tables monitoring tools ask for, and what each contact may see and command.
package catalog

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/cepalle/fushinban/internal/domain"
)

// Objects is the compiled configuration as the Arbiter publishes it, with every object.
type Objects struct {
	Hash                string                     `json:"hash"`
	Settings            domain.GlobalSettings      `json:"settings"`
	IntervalLength      int                        `json:"interval_length"` // seconds
	Hosts               []domain.Host              `json:"hosts"`
	Services            []domain.Service           `json:"services"`
	Commands            []domain.Command           `json:"commands"`
	Contacts            []domain.Contact           `json:"contacts"`
	ContactGroups       []domain.ContactGroup      `json:"contact_groups"`
	HostGroups          []domain.HostGroup         `json:"host_groups"`
	ServiceGroups       []domain.ServiceGroup      `json:"service_groups"`
	TimePeriods         []domain.TimePeriod        `json:"time_periods"`
	HostDependencies    []domain.HostDependency    `json:"host_dependencies"`
	ServiceDependencies []domain.ServiceDependency `json:"service_dependencies"`
	HostEscalations     []domain.HostEscalation    `json:"host_escalations"`
	ServiceEscalations  []domain.ServiceEscalation `json:"service_escalations"`
}

// ParseObjects decodes everything the Arbiter publishes. Prefer Parse, which keeps much less in
// memory, unless the hosts and services themselves are needed.
func ParseObjects(raw []byte) (*Objects, error) { return ReadObjects(bytes.NewReader(raw)) }

// ReadObjects is ParseObjects for a configuration too large to hold as text.
func ReadObjects(r io.Reader) (*Objects, error) {
	var o Objects
	if err := decode(r, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

func decode(r io.Reader, dst any) error {
	opts := jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false))
	if err := jsonv2.UnmarshalRead(r, dst, opts); err != nil {
		return fmt.Errorf("decode configuration objects: %w", err)
	}
	return nil
}

// Audience names who looks after an object.
type Audience struct {
	Contacts      []string `json:"contacts"`
	ContactGroups []string `json:"contact_groups"`
}

// Catalog is safe for concurrent use. Callers must not modify what it returns. The nil Catalog
// stands for a configuration not known yet: its tables are empty and nobody sees anything.
type Catalog struct {
	hash           string
	settings       domain.GlobalSettings
	intervalLength int // seconds
	tables         tables

	contacts  map[string]*domain.Contact // by exact name
	byFold    map[string]string          // lower-cased name to exact name; "" when ambiguous
	memberOf  map[string]map[string]bool // contact to its groups
	members   map[string][]string        // group to its contacts, sorted
	hosts     map[string]Audience
	services  map[domain.ServiceKey]Audience
	realms    map[string]string // host to its realm
	escalated []target

	mu           sync.Mutex
	scopes       map[string]*Scope
	allFilters   *FilterValues
	scopeFilters map[*Scope]FilterValues
}

type tables struct {
	Contacts      []domain.Contact      `json:"contacts"`
	ContactGroups []domain.ContactGroup `json:"contact_groups"`
	HostGroups    []domain.HostGroup    `json:"host_groups"`
	ServiceGroups []domain.ServiceGroup `json:"service_groups"`
	Commands      []domain.Command      `json:"commands"`
	TimePeriods   []domain.TimePeriod   `json:"time_periods"`
}

// target is a host, or a service when service is set, with the contacts it reaches.
type target struct {
	host, service string
	Audience
}

// Parse reads the configuration published by the Arbiter.
func Parse(raw []byte) (*Catalog, error) { return Read(bytes.NewReader(raw)) }

// Read is Parse for a configuration too large to hold as text.
func Read(r io.Reader) (*Catalog, error) {
	var doc struct {
		Hash           string                `json:"hash"`
		Settings       domain.GlobalSettings `json:"settings"`
		IntervalLength int                   `json:"interval_length"`
		tables
		Hosts []struct {
			Name  string `json:"name"`
			Realm string `json:"realm"`
			Audience
		} `json:"hosts"`
		Services []struct {
			HostName    string `json:"host_name"`
			Description string `json:"description"`
			Audience
		} `json:"services"`
		HostEscalations []struct {
			HostName string `json:"host_name"`
			Audience
		} `json:"host_escalations"`
		ServiceEscalations []struct {
			HostName    string `json:"host_name"`
			Description string `json:"service_description"`
			Audience
		} `json:"service_escalations"`
	}
	if err := decode(r, &doc); err != nil {
		return nil, err
	}
	c := &Catalog{
		hash:     doc.Hash,
		settings: doc.Settings,
		tables:   doc.tables,

		intervalLength: doc.IntervalLength,

		contacts:     make(map[string]*domain.Contact, len(doc.Contacts)),
		byFold:       make(map[string]string, len(doc.Contacts)),
		memberOf:     make(map[string]map[string]bool, len(doc.Contacts)),
		members:      make(map[string][]string, len(doc.ContactGroups)),
		hosts:        make(map[string]Audience, len(doc.Hosts)),
		services:     make(map[domain.ServiceKey]Audience, len(doc.Services)),
		realms:       make(map[string]string, len(doc.Hosts)),
		escalated:    make([]target, 0, len(doc.HostEscalations)+len(doc.ServiceEscalations)),
		scopes:       make(map[string]*Scope),
		scopeFilters: make(map[*Scope]FilterValues),
	}
	for i := range c.tables.Contacts {
		ct := &c.tables.Contacts[i]
		c.contacts[ct.Name] = ct
		fold := strings.ToLower(ct.Name)
		if other, taken := c.byFold[fold]; taken && other != ct.Name {
			c.byFold[fold] = ""
		} else {
			c.byFold[fold] = ct.Name
		}
		for _, g := range ct.ContactGroups {
			c.addMember(g, ct.Name)
		}
	}
	for i := range c.tables.ContactGroups {
		for _, m := range c.tables.ContactGroups[i].Members {
			c.addMember(c.tables.ContactGroups[i].Name, m)
		}
	}
	for contact, groups := range c.memberOf {
		for g := range groups {
			c.members[g] = append(c.members[g], contact)
		}
	}
	for _, contacts := range c.members {
		slices.Sort(contacts)
	}
	shared := make(map[string]string) // hosts of a realm share its name in memory
	for i := range doc.Hosts {
		h := &doc.Hosts[i]
		c.hosts[h.Name] = h.Audience
		if _, known := shared[h.Realm]; !known {
			shared[h.Realm] = h.Realm
		}
		c.realms[h.Name] = shared[h.Realm]
	}
	for i := range doc.Services {
		s := &doc.Services[i]
		c.services[domain.ServiceKey{HostName: s.HostName, Description: s.Description}] = s.Audience
	}
	for i := range doc.HostEscalations {
		e := &doc.HostEscalations[i]
		c.escalated = append(c.escalated, target{host: e.HostName, Audience: e.Audience})
	}
	for i := range doc.ServiceEscalations {
		e := &doc.ServiceEscalations[i]
		c.escalated = append(c.escalated, target{host: e.HostName, service: e.Description, Audience: e.Audience})
	}
	return c, nil
}

func (c *Catalog) addMember(group, contact string) {
	if c.memberOf[contact] == nil {
		c.memberOf[contact] = make(map[string]bool)
	}
	c.memberOf[contact][group] = true
}

// Hash identifies the configuration.
func (c *Catalog) Hash() string {
	if c == nil {
		return ""
	}
	return c.hash
}

// ProgramSettings combines the configured settings with those operators changed since.
func (c *Catalog) ProgramSettings(overrides []domain.RuntimeOverride) domain.ProgramSettings {
	if c == nil {
		return domain.NewProgramSettings(&domain.GlobalSettings{}, overrides)
	}
	return domain.NewProgramSettings(&c.settings, overrides)
}

// Settings returns the program-wide directives.
func (c *Catalog) Settings() domain.GlobalSettings {
	if c == nil {
		return domain.GlobalSettings{}
	}
	return c.settings
}

// IntervalLength returns the length in seconds of a time unit in the configuration.
func (c *Catalog) IntervalLength() int {
	if c == nil || c.intervalLength < 1 {
		return 1
	}
	return c.intervalLength
}

// Contacts returns the configured contacts.
func (c *Catalog) Contacts() []domain.Contact {
	if c == nil {
		return nil
	}
	return c.tables.Contacts
}

// ContactGroups returns the configured contact groups.
func (c *Catalog) ContactGroups() []domain.ContactGroup {
	if c == nil {
		return nil
	}
	return c.tables.ContactGroups
}

// HostGroups returns the configured host groups.
func (c *Catalog) HostGroups() []domain.HostGroup {
	if c == nil {
		return nil
	}
	return c.tables.HostGroups
}

// ServiceGroups returns the configured service groups.
func (c *Catalog) ServiceGroups() []domain.ServiceGroup {
	if c == nil {
		return nil
	}
	return c.tables.ServiceGroups
}

// Commands returns the configured commands. Their lines may hold secrets.
func (c *Catalog) Commands() []domain.Command {
	if c == nil {
		return nil
	}
	return c.tables.Commands
}

// TimePeriods returns the configured time periods.
func (c *Catalog) TimePeriods() []domain.TimePeriod {
	if c == nil {
		return nil
	}
	return c.tables.TimePeriods
}

// HostAudience returns the contacts of a host.
func (c *Catalog) HostAudience(host string) Audience {
	if c == nil {
		return Audience{}
	}
	return c.hosts[host]
}

// ServiceAudience returns the contacts of a service.
func (c *Catalog) ServiceAudience(host, description string) Audience {
	if c == nil {
		return Audience{}
	}
	return c.services[domain.ServiceKey{HostName: host, Description: description}]
}

// Contact finds a contact by name. Contact names are case-sensitive, but a login typed in
// another case is accepted as long as it can only mean one contact.
func (c *Catalog) Contact(name string) (*domain.Contact, bool) {
	name = strings.TrimSpace(name)
	if c == nil || name == "" {
		return nil, false
	}
	if ct, ok := c.contacts[name]; ok {
		return ct, true
	}
	ct, ok := c.contacts[c.byFold[strings.ToLower(name)]]
	return ct, ok
}

// InGroup reports whether a contact, named exactly, belongs to a contact group.
func (c *Catalog) InGroup(contact, group string) bool {
	return c != nil && c.memberOf[contact][group]
}

// Members returns the contacts of a contact group.
func (c *Catalog) Members(group string) []string {
	if c == nil {
		return nil
	}
	return c.members[group]
}

// People returns the contacts of an audience, those of its groups included.
func (c *Catalog) People(a Audience) []string {
	if len(a.ContactGroups) == 0 {
		return a.Contacts
	}
	people := slices.Clone(a.Contacts)
	for _, g := range a.ContactGroups {
		people = append(people, c.Members(g)...)
	}
	slices.Sort(people)
	return slices.Compact(people)
}

// Concerns reports whether a contact, named exactly, is part of the audience.
func (c *Catalog) Concerns(contact string, a *Audience) bool {
	if c == nil {
		return false
	}
	if slices.Contains(a.Contacts, contact) {
		return true
	}
	for _, g := range a.ContactGroups {
		if c.memberOf[contact][g] {
			return true
		}
	}
	return false
}
