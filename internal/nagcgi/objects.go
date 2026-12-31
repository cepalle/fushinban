// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nagfmt"
)

// objectKinds are the values of type for config.cgi, with their titles.
var objectKinds = []choice{
	{Value: "hosts", Text: "Hosts"}, {Value: "hostdependencies", Text: "Host Dependencies"},
	{Value: "hostescalations", Text: "Host Escalations"}, {Value: "hostgroups", Text: "Host Groups"},
	{Value: "services", Text: "Services"}, {Value: "servicegroups", Text: "Service Groups"},
	{Value: "servicedependencies", Text: "Service Dependencies"}, {Value: "serviceescalations", Text: "Service Escalations"},
	{Value: "contacts", Text: "Contacts"}, {Value: "contactgroups", Text: "Contact Groups"},
	{Value: "timeperiods", Text: "Timeperiods"}, {Value: "commands", Text: "Commands"}, {Value: "command", Text: "Command Expansion"},
}

// objectTable is a kind of object of the configuration, one a row.
type objectTable struct {
	Title, Kind, Expand string
	Ask                 string // what the form asks the name of
	Columns             []string
	Rows                []objectRow
	Kinds               []choice
}

// objectRow is a line of the table. Links to its object end with "#" and the ID.
type objectRow struct {
	ID    string
	More  bool // the rest of the object above
	Cells []objectCell
}

type objectCell []link

func plain(text string) objectCell { return objectCell{{Text: text}} }

// about links the names of objects to their definitions.
func about(kind string, names ...string) objectCell {
	out := make(objectCell, 0, len(names))
	for _, name := range names {
		if name != "" {
			out = append(out, link{to("config.cgi", "type", kind, "expand", name), name})
		}
	}
	return out
}

// commandCell links a check command to what it expands to.
func commandCell(command string) objectCell {
	if command == "" {
		return nil
	}
	return about("command", command)
}

// ofService links a service to its definition, among those of its host.
func ofService(host, description string) link {
	return link{to("config.cgi", "type", "services", "expand", host) + "#" + url.PathEscape(host+";"+description), description}
}

func mailbox(address string) objectCell {
	if address == "" {
		return nil
	}
	return objectCell{{"mailto:" + url.PathEscape(address), address}}
}

// coordinates writes numbers separated by commas with two decimals.
func coordinates(raw string) objectCell {
	parts := strings.Split(raw, ",")
	for i, part := range parts {
		n, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil {
			return plain(raw)
		}
		parts[i] = strconv.FormatFloat(n, 'f', 2, 64)
	}
	return plain(strings.Join(parts, ","))
}

func people(contacts, groups []string) objectCell {
	return slices.Concat(about("contacts", contacts...), about("contactgroups", groups...))
}

func boolean(on bool) objectCell {
	if on {
		return plain("Yes")
	}
	return plain("No")
}

func unlessNo(v *bool) objectCell { return boolean(v == nil || *v) }

func interval(d time.Duration) objectCell {
	hours := int(d / time.Hour)
	return plain(fmt.Sprintf("%dh %dm %ds", hours, int(d/time.Minute)%60, int(d/time.Second)%60))
}

func renotification(d time.Duration) objectCell {
	if d <= 0 {
		return plain("No Re-notification")
	}
	return interval(d)
}

func threshold(v float64) objectCell {
	if v <= 0 {
		return plain("Program-wide value")
	}
	return plain(fmt.Sprintf("%.1f%%", v))
}

func freshness(d time.Duration) objectCell {
	if d <= 0 {
		return plain("Auto-determined value")
	}
	return plain(fmt.Sprintf("%d seconds", d/time.Second))
}

// optionNames gives the letters of the options in the order that the pages list them.
type optionNames []struct{ letter, name string }

var (
	hostNotified       = optionNames{{"d", "Down"}, {"u", "Unreachable"}, {"r", "Recovery"}, {"f", "Flapping"}, {"s", "Downtime"}}
	serviceNotified    = optionNames{{"u", "Unknown"}, {"w", "Warning"}, {"c", "Critical"}, {"r", "Recovery"}, {"f", "Flapping"}, {"s", "Downtime"}}
	hostStateNames     = optionNames{{"o", "Up"}, {"d", "Down"}, {"u", "Unreachable"}, {"p", "Pending"}, {"n", "Notification"}}
	serviceStateNames  = optionNames{{"o", "Ok"}, {"w", "Warning"}, {"u", "Unknown"}, {"c", "Critical"}, {"p", "Pending"}, {"n", "Notification"}}
	hostEscalatedNames = optionNames{{"d", "Down"}, {"u", "Unreachable"}, {"r", "Recovery"}}
	serviceEscalated   = optionNames{{"w", "Warning"}, {"u", "Unknown"}, {"c", "Critical"}, {"r", "Recovery"}}
)

// cell names options. Without any, all applies unless it is empty.
func (names optionNames) cell(letters []string, all bool) objectCell {
	none := slices.Contains(letters, "n") && !slices.ContainsFunc(names, func(o struct{ letter, name string }) bool { return o.letter == "n" })
	everything := len(letters) == 0 && all || slices.Contains(letters, "a")
	var out []string
	for _, option := range names {
		if !none && option.name != "Notification" && option.name != "Pending" && everything || slices.Contains(letters, option.letter) {
			out = append(out, option.name)
		}
	}
	if len(out) == 0 {
		return plain("None")
	}
	return plain(strings.Join(out, ", "))
}

func retention(status, other *bool) objectCell {
	var kept []string
	if status == nil || *status {
		kept = append(kept, "Status Information")
	}
	if other == nil || *other {
		kept = append(kept, "Non-Status Information")
	}
	return plain(cmp.Or(strings.Join(kept, ", "), "None"))
}

// Configuration renders config.cgi from the objects that the user may see.
func (s *Site) Configuration(o Options, objects *catalog.Objects) (*Page, error) {
	const title = "Configuration"
	if !s.Rights.ConfigurationSee {
		return s.Refused(o, "config", title, "the configuration information you requested")
	}
	d := objectTable{Kind: o.Get("type"), Expand: o.Get("expand")}
	d.Ask = map[string]string{
		"services": "Show Only Services Named or on Host:", "hostdependencies": "Show Only Dependencies on/of Host:",
		"servicedependencies": "Show Only Dependencies with Host:", "hostescalations": "Show Only Escalations for Host:",
		"serviceescalations": "Show Only Escalations on Host:", "command": "", "": "",
	}[d.Kind]
	if d.Ask == "" && d.Kind != "" && d.Kind != "command" {
		d.Ask = "Show Only:"
	}
	for _, kind := range objectKinds {
		kind.Selected = kind.Value == d.Kind
		if kind.Selected {
			d.Title = kind.Text
		}
		d.Kinds = append(d.Kinds, kind)
	}
	if d.Kind == "all" {
		tables := []objectTable{}
		for _, kind := range objectKinds[:len(objectKinds)-1] {
			t := objectTable{Kind: kind.Value, Title: kind.Text}
			t.fill(objects)
			tables = append(tables, t)
		}
		return s.page("configall", o, frame{Class: "config", Title: title, Data: tables})
	}
	d.fill(objects)
	return s.page("config", o, frame{Class: "config", Title: title, Data: d})
}

// wanted reports whether an object is the one asked for, or any when none is.
func (t *objectTable) wanted(name string) bool { return t.Expand == "" || t.Expand == name }

func (t *objectTable) add(id string, cells ...objectCell) {
	t.Rows = append(t.Rows, objectRow{ID: id, Cells: cells})
}

func (t *objectTable) fill(objects *catalog.Objects) {
	switch t.Kind {
	case "hosts":
		t.hosts(objects)
	case "services":
		t.services(objects)
	case "hostgroups":
		t.hostGroups(objects)
	case "servicegroups":
		t.serviceGroups(objects)
	case "contacts":
		t.contacts(objects)
	case "contactgroups":
		t.Columns = []string{"Group Name", "Description", "Contact Members"}
		for i := range objects.ContactGroups {
			if g := &objects.ContactGroups[i]; t.wanted(g.Name) {
				t.add(g.Name, plain(g.Name), plain(g.Alias), about("contacts", g.Members...))
			}
		}
	case "timeperiods":
		t.timePeriods(objects)
	case "commands":
		t.Columns = []string{"Command Name", "Command Line"}
		for i := range objects.Commands {
			if c := &objects.Commands[i]; t.wanted(c.Name) {
				t.add(c.Name, plain(c.Name), plain(c.CommandLine))
			}
		}
	case "command":
		t.expansion(objects)
	case "hostdependencies", "servicedependencies":
		t.dependencies(objects)
	case "hostescalations", "serviceescalations":
		t.escalations(objects)
	}
}

func (t *objectTable) hosts(objects *catalog.Objects) {
	t.Columns = strings.Split("Host Name|Alias/Description|Address|Importance (Host)|Importance (Host + Services)|Parent Hosts|"+
		"Max. Check Attempts|Check Interval|Retry Interval|Host Check Command|Check Period|Obsess Over|Enable Active Checks|"+
		"Enable Passive Checks|Check Freshness|Freshness Threshold|Default Contacts/Groups|Notification Interval|"+
		"First Notification Delay|Notification Options|Notification Period|Event Handler|Event Handler Period|Enable Event Handler|"+
		"Stalking Options|Enable Flap Detection|Low Flap Threshold|High Flap Threshold|Flap Detection Options|"+
		"Process Performance Data|Notes|Notes URL|Action URL|2-D Coords|3-D Coords|Statusmap Image|VRML Image|Logo Image|Image Alt|"+
		"Retention Options", "|")
	importance := make(map[string]int)
	for i := range objects.Services {
		importance[objects.Services[i].HostName] += objects.Services[i].Importance
	}
	for i := range objects.Hosts {
		h := &objects.Hosts[i]
		if !t.wanted(h.Name) {
			continue
		}
		t.add(h.Name, about("services", h.Name), plain(h.Alias), plain(h.Address), plain(strconv.Itoa(h.Importance)),
			plain(strconv.Itoa(h.Importance+importance[h.Name])), about("hosts", h.Parents...), plain(strconv.Itoa(h.MaxCheckAttempts)),
			interval(h.CheckInterval), interval(h.RetryInterval), commandCell(h.CheckCommand), about("timeperiods", h.CheckPeriod),
			boolean(h.ObsessOver), boolean(h.ActiveChecksEnabled), boolean(h.PassiveChecksEnabled), boolean(h.CheckFreshness),
			freshness(h.FreshnessThreshold), people(h.Contacts, h.ContactGroups), renotification(h.NotificationInterval),
			interval(h.FirstNotifDelay), hostNotified.cell(h.NotificationOptions, true), about("timeperiods", h.NotificationPeriod),
			commandCell(h.EventHandler), about("timeperiods", h.EventHandlerPeriod), boolean(h.EventHandlerEnabled),
			hostStateNames.cell(h.StalkingOptions, false), boolean(h.FlapDetectionEnabled), threshold(h.LowFlapThreshold),
			threshold(h.HighFlapThreshold), hostStateNames.cell(h.FlapDetectionOptions, true), unlessNo(h.ProcessPerformanceData),
			plain(h.Notes), plain(h.NotesURL), plain(h.ActionURL), plain(h.Coords2D), coordinates(h.Coords3D), plain(h.StatusMapImage),
			plain(h.VRMLImage), plain(h.IconImage), plain(h.IconImageAlt), retention(h.RetainStatusInformation, h.RetainNonStatusInformation))
	}
}

func (t *objectTable) services(objects *catalog.Objects) {
	t.Columns = strings.Split("Host|Description|Importance|Max. Check Attempts|Normal Check Interval|Retry Check Interval|Check Command|"+
		"Check Period|Parallelize|Volatile|Obsess Over|Enable Active Checks|Enable Passive Checks|Check Freshness|Freshness Threshold|"+
		"Default Contacts/Groups|Enable Notifications|Notification Interval|First Notification Delay|Notification Options|"+
		"Notification Period|Event Handler|Event Handler Period|Enable Event Handler|Stalking Options|Enable Flap Detection|"+
		"Low Flap Threshold|High Flap Threshold|Flap Detection Options|Process Performance Data|Notes|Notes URL|Action URL|"+
		"Logo Image|Image Alt|Retention Options", "|")
	for i := range objects.Services {
		v := &objects.Services[i]
		if !t.wanted(v.HostName) && !t.wanted(v.Description) {
			continue
		}
		t.add(v.HostName+";"+v.Description, about("hosts", v.HostName), plain(v.Description), plain(strconv.Itoa(v.Importance)), plain(strconv.Itoa(v.MaxCheckAttempts)),
			interval(v.CheckInterval), interval(v.RetryInterval), commandCell(v.CheckCommand), about("timeperiods", v.CheckPeriod),
			boolean(true), boolean(v.IsVolatile), boolean(v.ObsessOver), boolean(v.ActiveChecksEnabled), boolean(v.PassiveChecksEnabled),
			boolean(v.CheckFreshness), freshness(v.FreshnessThreshold), people(v.Contacts, v.ContactGroups), boolean(v.NotificationsEnabled),
			renotification(v.NotificationInterval), interval(v.FirstNotifDelay), serviceNotified.cell(v.NotificationOptions, true),
			about("timeperiods", v.NotificationPeriod), commandCell(v.EventHandler), about("timeperiods", v.EventHandlerPeriod),
			boolean(v.EventHandlerEnabled), serviceStateNames.cell(v.StalkingOptions, false), boolean(v.FlapDetectionEnabled),
			threshold(v.LowFlapThreshold), threshold(v.HighFlapThreshold), serviceStateNames.cell(v.FlapDetectionOptions, true),
			unlessNo(v.ProcessPerformanceData), plain(v.Notes), plain(v.NotesURL), plain(v.ActionURL), plain(v.IconImage),
			plain(v.IconImageAlt), retention(v.RetainStatusInformation, v.RetainNonStatusInformation))
	}
}

func (t *objectTable) hostGroups(objects *catalog.Objects) {
	t.Columns = []string{"Group Name", "Description", "Host Members", "Contacts/Groups", "Notes", "Notes URL", "Action URL"}
	for i := range objects.HostGroups {
		if g := &objects.HostGroups[i]; t.wanted(g.Name) {
			t.add(g.Name, plain(g.Name), plain(g.Alias), about("hosts", g.Members...), people(g.Contacts, g.ContactGroups),
				plain(g.Notes), plain(g.NotesURL), plain(g.ActionURL))
		}
	}
}

func (t *objectTable) serviceGroups(objects *catalog.Objects) {
	t.Columns = []string{"Group Name", "Description", "Service Members", "Contacts/Groups", "Notes", "Notes URL", "Action URL"}
	for i := range objects.ServiceGroups {
		g := &objects.ServiceGroups[i]
		if !t.wanted(g.Name) {
			continue
		}
		members := make(objectCell, 0, len(g.Members))
		for _, key := range g.Members {
			member := ofService(key.HostName, key.Description)
			member.Text = key.HostName + " / " + key.Description
			members = append(members, member)
		}
		t.add(g.Name, plain(g.Name), plain(g.Alias), members, people(g.Contacts, g.ContactGroups), plain(g.Notes), plain(g.NotesURL), plain(g.ActionURL))
	}
}

func (t *objectTable) contacts(objects *catalog.Objects) {
	t.Columns = strings.Split("Contact Name|Alias|Email Address|Pager Address/Number|Minimum Importance|Service Notification Options|"+
		"Host Notification Options|Service Notification Period|Host Notification Period|Service Notification Commands|"+
		"Host Notification Commands|Retention Options", "|")
	for i := range objects.Contacts {
		c := &objects.Contacts[i]
		if !t.wanted(c.Name) {
			continue
		}
		t.add(c.Name, plain(c.Name), plain(c.Alias), mailbox(c.Email), plain(c.Pager), plain(strconv.Itoa(c.MinimumImportance)),
			serviceNotified.cell(c.ServiceNotificationOptions, true), hostNotified.cell(c.HostNotificationOptions, true),
			about("timeperiods", c.ServiceNotificationPeriod), about("timeperiods", c.HostNotificationPeriod),
			about("command", c.ServiceNotificationCommands...), about("command", c.HostNotificationCommands...),
			retention(c.RetainStatusInformation, c.RetainNonStatusInformation))
	}
}

func (t *objectTable) timePeriods(objects *catalog.Objects) {
	t.Columns = []string{"Name", "Alias/Description", "Exclusions", "Days/Dates", "Times"}
	for i := range objects.TimePeriods {
		p := &objects.TimePeriods[i]
		if !t.wanted(p.Name) {
			continue
		}
		row := objectRow{ID: p.Name, Cells: []objectCell{plain(p.Name), plain(p.Alias), about("timeperiods", p.Exclude...)}}
		line := func(days, times string) {
			row.Cells = append(row.Cells, plain(days), plain(times))
			t.Rows = append(t.Rows, row)
			row = objectRow{More: true, Cells: make([]objectCell, 3, 5)}
		}
		for j := range p.Exceptions {
			days, times := nagfmt.SplitException(p.Exceptions[j].Raw)
			line(days, withSeconds(times))
		}
		for day := time.Sunday; day <= time.Saturday; day++ {
			var times []string
			for _, r := range p.Weekdays[day] {
				times = append(times, fmt.Sprintf("%02d:%02d:00 - %02d:%02d:00", r.StartMin/60, r.StartMin%60, r.EndMin/60, r.EndMin%60))
			}
			if len(times) > 0 {
				line(strings.ToLower(day.String()), strings.Join(times, ", "))
			}
		}
		if !row.More {
			line("", "")
		}
	}
}

// withSeconds writes time ranges, "09:00-17:00,20:00-24:00", as the table does.
func withSeconds(ranges string) string {
	list := strings.Split(ranges, ",")
	for i, r := range list {
		if from, until, ok := strings.Cut(strings.TrimSpace(r), "-"); ok {
			list[i] = strings.TrimSpace(from) + ":00 - " + strings.TrimSpace(until) + ":00"
		}
	}
	return strings.Join(list, ", ")
}

// expansion shows what a check command runs, once its arguments are in place.
func (t *objectTable) expansion(objects *catalog.Objects) {
	t.Columns = []string{"Command Name", "Command Line"}
	parts := splitCommand(t.Expand)
	i := slices.IndexFunc(objects.Commands, func(c domain.Command) bool { return c.Name == parts[0] })
	switch {
	case t.Expand == "":
		return
	case i < 0:
		t.add("", plain(parts[0]), plain("This command is not defined."))
		return
	}
	line := objects.Commands[i].CommandLine
	t.add("", plain(parts[0]), plain(line))
	for n, value := range parts[1:] {
		macro := "$ARG" + strconv.Itoa(n+1) + "$"
		if !strings.Contains(line, macro) {
			t.add("", plain(macro), plain(value+" (not used by the command)"))
			continue
		}
		t.add("", plain(macro), plain(value))
		line = strings.ReplaceAll(line, macro, value)
	}
	t.add("", plain("->"), plain(line))
}

// splitCommand separates a command from its arguments: "\!" is not a separator.
func splitCommand(raw string) []string {
	const escaped = "\x00"
	parts := strings.Split(strings.ReplaceAll(raw, `\!`, escaped), "!")
	for i := range parts {
		parts[i] = strings.ReplaceAll(parts[i], escaped, "!")
	}
	return parts
}

func (t *objectTable) dependencies(objects *catalog.Objects) {
	type failure struct {
		kind     string
		criteria []string
	}
	if t.Kind == "hostdependencies" {
		t.Columns = []string{"Dependent Host", "Master Host", "Dependency Type", "Dependency Period", "Dependency Failure Options"}
		for i := range objects.HostDependencies {
			d := &objects.HostDependencies[i]
			if !t.wanted(d.DependentHostName) && !t.wanted(d.HostName) {
				continue
			}
			for _, f := range []failure{{"Notification", d.NotificationFailureCriteria}, {"Check Execution", d.ExecutionFailureCriteria}} {
				if len(f.criteria) > 0 && !slices.Contains(f.criteria, "n") {
					t.add("", about("hosts", d.DependentHostName), about("hosts", d.HostName), plain(f.kind),
						about("timeperiods", d.DependencyPeriod), hostStateNames.cell(f.criteria, false))
				}
			}
		}
		return
	}
	t.Columns = []string{"Dependent Host", "Dependent Service", "Master Host", "Master Service", "Dependency Type", "Dependency Period", "Dependency Failure Options"}
	for i := range objects.ServiceDependencies {
		d := &objects.ServiceDependencies[i]
		if !t.wanted(d.DependentHostName) && !t.wanted(d.HostName) {
			continue
		}
		for _, f := range []failure{{"Notification", d.NotificationFailureCriteria}, {"Check Execution", d.ExecutionFailureCriteria}} {
			if len(f.criteria) > 0 && !slices.Contains(f.criteria, "n") {
				t.add("", about("hosts", d.DependentHostName), objectCell{ofService(d.DependentHostName, d.DependentServiceDescription)}, about("hosts", d.HostName),
					objectCell{ofService(d.HostName, d.ServiceDescription)}, plain(f.kind), about("timeperiods", d.DependencyPeriod), serviceStateNames.cell(f.criteria, false))
			}
		}
	}
}

func (t *objectTable) escalations(objects *catalog.Objects) {
	// An escalation without a period has that of the notifications of its object.
	periods := make(map[domain.ServiceKey]string)
	for i := range objects.Hosts {
		periods[domain.ServiceKey{HostName: objects.Hosts[i].Name}] = objects.Hosts[i].NotificationPeriod
	}
	for i := range objects.Services {
		periods[objects.Services[i].Key()] = objects.Services[i].NotificationPeriod
	}
	period := func(own, host, description string) objectCell {
		return about("timeperiods", cmp.Or(own, periods[domain.ServiceKey{HostName: host, Description: description}]))
	}
	last := func(n int) objectCell {
		if n == 0 {
			return plain("Infinity")
		}
		return plain(strconv.Itoa(n))
	}
	t.Columns = []string{"Host", "Contacts/Groups", "First Notification", "Last Notification", "Notification Interval", "Escalation Period", "Escalation Options"}
	if t.Kind == "hostescalations" {
		for i := range objects.HostEscalations {
			if e := &objects.HostEscalations[i]; t.wanted(e.HostName) {
				t.add("", about("hosts", e.HostName), people(e.Contacts, e.ContactGroups), plain(strconv.Itoa(e.FirstNotification)), last(e.LastNotification),
					renotification(e.NotificationInterval), period(e.EscalationPeriod, e.HostName, ""), hostEscalatedNames.cell(e.EscalationOptions, true))
			}
		}
		return
	}
	t.Columns = slices.Insert(t.Columns, 1, "Description")
	for i := range objects.ServiceEscalations {
		if e := &objects.ServiceEscalations[i]; t.wanted(e.HostName) {
			t.add("", about("hosts", e.HostName), objectCell{ofService(e.HostName, e.ServiceDescription)}, people(e.Contacts, e.ContactGroups), plain(strconv.Itoa(e.FirstNotification)),
				last(e.LastNotification), renotification(e.NotificationInterval), period(e.EscalationPeriod, e.HostName, e.ServiceDescription),
				serviceEscalated.cell(e.EscalationOptions, true))
		}
	}
}
