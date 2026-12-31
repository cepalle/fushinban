// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
)

// State is what status.dat and retention.dat describe.
type State struct {
	Version   string
	Now       time.Time
	StartedAt time.Time
	PID       int
	Catalog   *catalog.Catalog
	Settings  Settings  // for status.dat only
	Activity  *Activity // for status.dat only
	domain.RetentionSnapshot

	changes map[domain.ServiceKey][]*domain.RuntimeOverride // by host or service, once needed
}

// Status renders status.dat, the state of everything at this moment.
func Status(s *State) []byte {
	b := &blocks{layout: statusLayout}
	b.open("info")
	num(b, "created", s.Now.Unix())
	b.text("version", s.Version)
	b.raw("last_update_check", "0")
	b.flag("update_available", false)
	b.raw("last_version", "")
	b.raw("new_version", "")
	b.close()

	b.open("programstatus")
	s.modifiedProgramAttributes(b)
	num(b, "nagios_pid", s.PID)
	b.flag("daemon_mode", true)
	b.at("program_start", &s.StartedAt)
	b.at("last_alive", &s.Now)
	b.flag("is_currently_running", true)
	s.programSettings(b)
	if s.Activity != nil {
		s.Activity.write(b, s.Now)
	}
	b.close()

	acks := s.activeAcks()
	changes := s.objectChanges()
	for i := range s.Hosts {
		h := &s.Hosts[i]
		b.open("hoststatus")
		b.text("host_name", h.Name)
		key := domain.ServiceKey{HostName: h.Name}
		s.liveStatus(b, h.AsService(), key, acks[key], changes[key], hostStateNames[:])
		b.close()
	}
	for i := range s.Services {
		svc := &s.Services[i]
		b.open("servicestatus")
		b.text("host_name", svc.HostName)
		b.text("service_description", svc.Description)
		b.text("display_name", svc.DisplayName)
		s.liveStatus(b, svc, svc.Key(), acks[svc.Key()], changes[svc.Key()], serviceStateNames[:])
		b.close()
	}
	s.contacts(b, "contactstatus")
	s.comments(b)
	s.downtimes(b)
	return b.buf.Bytes()
}

// Retention renders retention.dat, what Nagios reads when it starts. A few fields that Nagios
// ignores let another installation of this program import everything.
func Retention(s *State) []byte {
	b := &blocks{layout: retentionLayout}
	b.buf.WriteString("########################################\n" +
		"#      NAGIOS STATE RETENTION FILE     #\n" +
		"########################################\n")
	b.open("info")
	num(b, "created", s.Now.Unix())
	b.text("version", s.Version)
	b.close()

	b.open("program")
	s.modifiedProgramAttributes(b)
	s.programSettings(b)
	b.close()

	acks := s.activeAcks()
	for i := range s.Hosts {
		h := &s.Hosts[i]
		b.open("host")
		b.text("host_name", h.Name)
		b.text("alias", h.Alias)
		b.text("address", h.Address)
		retained(b, h.AsService(), acks[domain.ServiceKey{HostName: h.Name}])
		b.close()
	}
	for i := range s.Services {
		svc := &s.Services[i]
		b.open("service")
		b.text("host_name", svc.HostName)
		b.text("service_description", svc.Description)
		b.text("display_name", svc.DisplayName)
		retained(b, svc, acks[svc.Key()])
		b.close()
	}
	s.contacts(b, "contact")
	s.comments(b)
	s.downtimes(b)
	for i := range s.ContactDowntimes {
		cd := &s.ContactDowntimes[i]
		if cd.Cancelled || !cd.EndTime.After(s.Now) {
			continue
		}
		b.open("contactdowntime")
		b.text("contact_name", cd.ContactName)
		num(b, "downtime_id", cd.Number())
		b.at("entry_time", &cd.CreatedAt)
		b.at("start_time", &cd.StartTime)
		b.at("end_time", &cd.EndTime)
		b.text("author", cd.Author)
		b.text("comment", cd.Comment)
		b.close()
	}
	return b.buf.Bytes()
}

func (s *State) activeAcks() map[domain.ServiceKey]*domain.Acknowledgement {
	acks := make(map[domain.ServiceKey]*domain.Acknowledgement, len(s.Acknowledgements))
	for i := range s.Acknowledgements {
		if a := &s.Acknowledgements[i]; a.Active {
			acks[domain.ServiceKey{HostName: a.HostName, Description: a.ServiceDesc}] = a
		}
	}
	return acks
}

// modifiedProgramAttributes writes the bits of what operators changed for the whole program.
func (s *State) modifiedProgramAttributes(b *blocks) {
	isProgram := func(o *domain.RuntimeOverride) bool { return o.Scope == domain.ScopeProgram }
	num(b, "modified_host_attributes", s.modifiedBits(domain.ObjectHost, isProgram))
	num(b, "modified_service_attributes", s.modifiedBits(domain.ObjectService, isProgram))
}

func (s *State) modifiedBits(objType domain.ObjectType, match func(*domain.RuntimeOverride) bool) (bits uint64) {
	for i := range s.Overrides {
		o := &s.Overrides[i]
		if _, isVar := o.Attribute.CustomVar(); !o.Removed && !isVar && match(o) && o.Attribute.ConcernsObject(objType) {
			bits |= o.Attribute.ModifiedBit()
		}
	}
	return bits
}

func (s *State) programSettings(b *blocks) {
	ps := s.Catalog.ProgramSettings(s.Overrides)
	b.flag("enable_notifications", ps.Notifications)
	b.flag("active_service_checks_enabled", ps.ExecuteServiceChecks)
	b.flag("passive_service_checks_enabled", ps.AcceptPassiveServiceChecks)
	b.flag("active_host_checks_enabled", ps.ExecuteHostChecks)
	b.flag("passive_host_checks_enabled", ps.AcceptPassiveHostChecks)
	b.flag("enable_event_handlers", ps.EventHandlers)
	b.flag("obsess_over_services", ps.ObsessOverServices)
	b.flag("obsess_over_hosts", ps.ObsessOverHosts)
	b.flag("check_service_freshness", ps.CheckServiceFreshness)
	b.flag("check_host_freshness", ps.CheckHostFreshness)
	b.flag("enable_flap_detection", ps.FlapDetection)
	b.flag("process_performance_data", ps.PerformanceData)
	b.text("global_host_event_handler", ps.GlobalHostEventHandler)
	b.text("global_service_event_handler", ps.GlobalServiceEventHandler)
}

// stateCode returns the number of a state. Nagios has none for an object not checked yet: it
// says OK, and has_been_checked tells the difference.
func stateCode(s domain.ServiceState) int {
	if s == domain.ServicePending {
		return 0
	}
	return int(s)
}

// ackType returns the kind of an acknowledgement: 0 none, 1 normal, 2 sticky.
func ackType(st *domain.ServiceStatus, ack *domain.Acknowledgement) int {
	switch {
	case ack != nil && ack.Sticky:
		return 2
	case st.AckType == 0 && (ack != nil || st.Acknowledged):
		return 1
	default:
		return st.AckType
	}
}

// checkState writes the fields that both files give for hosts and services.
func checkState(b *blocks, st *domain.ServiceStatus, ack *domain.Acknowledgement) {
	num(b, "modified_attributes", st.ModifiedAttributes)
	b.text("check_command", st.CheckCommand)
	b.text("event_handler", st.EventHandler)
	b.flag("has_been_checked", st.LastCheck != nil && !st.LastCheck.IsZero())
	b.decimal("check_execution_time", st.ExecutionTimeMs/1000, 3)
	b.decimal("check_latency", st.LatencyMs/1000, 3)
	num(b, "check_type", st.CheckType)
	num(b, "current_state", stateCode(st.State))
	num(b, "last_hard_state", stateCode(st.LastHardState))
	num(b, "last_event_id", st.LastEventID)
	num(b, "current_event_id", st.EventID)
	num(b, "current_problem_id", st.ProblemID)
	num(b, "last_problem_id", st.LastProblemID)
	b.text("plugin_output", st.Output)
	b.raw("long_plugin_output", escaped(st.LongOutput))
	b.text("performance_data", st.PerfdataRaw)
	b.at("last_check", st.LastCheck)
	b.at("next_check", st.NextCheck)
	num(b, "current_attempt", st.Attempt)
	num(b, "max_attempts", st.MaxAttempts)
	num(b, "state_type", int(st.StateType))
	b.at("last_state_change", st.LastStateChange)
	b.at("last_hard_state_change", st.LastHardStateChange)
	b.at("last_notification", st.LastNotification)
	num(b, "current_notification_number", st.NotificationNumber)
	b.flag("notifications_enabled", st.NotificationsEnabled)
	b.flag("problem_has_been_acknowledged", st.Acknowledged || ack != nil)
	num(b, "acknowledgement_type", ackType(st, ack))
	b.flag("active_checks_enabled", st.ActiveChecksEnabled)
	b.flag("passive_checks_enabled", st.PassiveChecksEnabled)
	b.flag("event_handler_enabled", st.EventHandlerEnabled)
	b.flag("is_flapping", st.Flapping)
	b.decimal("percent_state_change", st.PercentStateChange, 2)
}

// The states of hosts and services, in the order of their codes.
var (
	hostStateNames    = [...]string{"up", "down", "unreachable"}
	serviceStateNames = [...]string{"ok", "warning", "critical", "unknown"}
)

func (s *State) liveStatus(b *blocks, st *domain.ServiceStatus, key domain.ServiceKey, ack *domain.Acknowledgement, changes []*domain.RuntimeOverride, states []string) {
	checkState(b, st, ack)
	b.at("last_update", &s.Now)
	num(b, "scheduled_downtime_depth", st.DowntimeDepth)
	b.flag("should_be_scheduled", st.ActiveChecksEnabled && st.CheckCommand != "")
	num(b, "check_options", 0)
	for code, state := range states {
		num(b, "last_time_"+state, st.StateTimes[code])
	}
	num(b, "current_notification_id", st.NotificationID)

	settings, known := s.Settings[key]
	if !known {
		return
	}
	settings, changedVars := settings.with(changes)
	b.text("check_period", settings.CheckPeriod)
	b.text("notification_period", settings.NotificationPeriod)
	b.text("event_handler_period", settings.EventHandlerPeriod)
	num(b, "importance", settings.Importance)
	unit := time.Duration(max(s.Catalog.IntervalLength(), 1)) * time.Second
	b.decimal("check_interval", float64(settings.CheckInterval)/float64(unit), 6)
	b.decimal("retry_interval", float64(settings.RetryInterval)/float64(unit), 6)
	next, never := settings.NextNotification(st)
	b.at("next_notification", next)
	b.flag("no_more_notifications", never)
	b.flag("flap_detection_enabled", settings.FlapDetection)
	b.flag("process_performance_data", settings.PerfData)
	b.flag("obsess", settings.Obsess)
	b.customVars(settings.CustomVars, changedVars)
}

// objectChanges returns what operators changed on each host and service.
func (s *State) objectChanges() map[domain.ServiceKey][]*domain.RuntimeOverride {
	out := make(map[domain.ServiceKey][]*domain.RuntimeOverride)
	for i := range s.Overrides {
		if o := &s.Overrides[i]; o.Scope == domain.ScopeObject && !o.Removed {
			key := domain.ServiceKey{HostName: o.HostName, Description: o.ServiceDesc}
			out[key] = append(out[key], o)
		}
	}
	return out
}

func retained(b *blocks, st *domain.ServiceStatus, ack *domain.Acknowledgement) {
	checkState(b, st, ack)
	num(b, "last_state", stateCode(st.LastState))
	b.text("realm", st.Realm)
	num(b, "business_impact", int(st.BusinessImpact))
	author, comment := st.AckAuthor, st.AckComment
	if ack != nil {
		author, comment = ack.Author, ack.Comment
	}
	b.text("acknowledgement_author", author)
	b.text("acknowledgement_comment", comment)
}

// contacts writes the contacts with the changes operators made to them.
func (s *State) contacts(b *blocks, kind string) {
	changed := make(map[string][]*domain.RuntimeOverride)
	for i := range s.Overrides {
		if o := &s.Overrides[i]; o.Scope == domain.ScopeContact && !o.Removed {
			changed[o.ContactName] = append(changed[o.ContactName], o)
		}
	}
	for _, c := range s.Catalog.Contacts() { // a copy: the overrides are applied to it
		var bits uint64
		changedVars := make(map[string]bool)
		for _, o := range changed[c.Name] {
			if setting, ok := c.Setting(o.Attribute); ok && setting.Set(o.Value) == nil {
				if name, isVar := o.Attribute.CustomVar(); isVar {
					bits |= o.Attribute.ModifiedBit()
					changedVars[varName(name)] = true
				}
			}
		}
		isContact := func(o *domain.RuntimeOverride) bool {
			return o.Scope == domain.ScopeContact && o.ContactName == c.Name
		}
		b.open(kind)
		b.text("contact_name", c.Name)
		num(b, "modified_attributes", bits)
		if len(changed[c.Name]) > 0 {
			num(b, "modified_host_attributes", s.modifiedBits(domain.ObjectHost, isContact))
			num(b, "modified_service_attributes", s.modifiedBits(domain.ObjectService, isContact))
		} else {
			num(b, "modified_host_attributes", 0)
			num(b, "modified_service_attributes", 0)
		}
		b.text("host_notification_period", c.HostNotificationPeriod)
		b.text("service_notification_period", c.ServiceNotificationPeriod)
		if s.Activity != nil {
			told := s.Activity.contacts[c.Name]
			b.at("last_host_notification", &told.host)
			b.at("last_service_notification", &told.service)
		}
		b.flag("host_notifications_enabled", c.HostNotificationsEnabled)
		b.flag("service_notifications_enabled", c.ServiceNotificationsEnabled)
		b.customVars(c.CustomVars, changedVars)
		b.close()
	}
}

// Comment is what the files and the CGIs of Nagios take for a comment: one a user left, or the
// one that goes with an acknowledgement.
type Comment struct {
	ID          string
	Number      int64
	Entry       CommentEntry
	ObjectType  domain.ObjectType
	HostName    string
	ServiceDesc string
	Author      string
	Text        string
	Persistent  bool
	At          time.Time
	ExpiresAt   *time.Time
}

// CommentEntry tells where a comment comes from.
type CommentEntry int

// The origins of comments, among those of Nagios.
const (
	CommentByUser          CommentEntry = 1
	CommentAcknowledgement CommentEntry = 4
)

// Source is 1 for a comment a user left, and 0 for one that the program wrote.
func (c *Comment) Source() int {
	if c.Entry == CommentByUser {
		return 1
	}
	return 0
}

// CommentsOf returns the comments of users, and those of the acknowledgements in force.
func CommentsOf(snapshot *domain.RetentionSnapshot) []Comment {
	out := make([]Comment, 0, len(snapshot.Acknowledgements)+len(snapshot.Comments))
	for i := range snapshot.Acknowledgements {
		if a := &snapshot.Acknowledgements[i]; a.Active {
			out = append(out, Comment{
				ID: a.ID, Number: domain.NumericRef(a.ID), Entry: CommentAcknowledgement,
				ObjectType: a.ObjectType, HostName: a.HostName, ServiceDesc: a.ServiceDesc,
				Author: a.Author, Text: a.Comment, Persistent: a.Persistent, At: a.CreatedAt, ExpiresAt: a.ExpiresAt,
			})
		}
	}
	for i := range snapshot.Comments {
		c := &snapshot.Comments[i]
		out = append(out, Comment{
			ID: c.ID, Number: c.Number(), Entry: CommentByUser,
			ObjectType: c.ObjectType, HostName: c.HostName, ServiceDesc: c.ServiceDesc,
			Author: c.Author, Text: c.Content, Persistent: c.Persistent, At: c.CreatedAt,
		})
	}
	return out
}

func (s *State) comments(b *blocks) {
	for _, c := range CommentsOf(&s.RetentionSnapshot) {
		openAbout(b, c.ObjectType, c.HostName, c.ServiceDesc, "comment")
		num(b, "entry_type", int(c.Entry))
		num(b, "comment_id", c.Number)
		num(b, "source", c.Source())
		b.flag("persistent", c.Persistent)
		b.at("entry_time", &c.At)
		b.flag("expires", c.ExpiresAt != nil)
		b.at("expire_time", c.ExpiresAt)
		b.text("author", c.Author)
		b.text("comment_data", c.Text)
		b.close()
	}
}

// downtimes writes the downtimes in force and those to come.
func (s *State) downtimes(b *blocks) {
	numbers := make(map[string]int64, len(s.Downtimes))
	for i := range s.Downtimes {
		numbers[s.Downtimes[i].ID] = s.Downtimes[i].Number()
	}
	for i := range s.Downtimes {
		d := &s.Downtimes[i]
		if d.Cancelled || !d.ExpiresAt().After(s.Now) {
			continue
		}
		flexible := d.Flexible()
		var flexStart *time.Time
		length := d.Duration
		if flexible {
			flexStart = d.StartedAt
		} else if length <= 0 {
			length = d.EndTime.Sub(d.StartTime)
		}
		openAbout(b, d.ObjectType, d.HostName, d.ServiceDesc, "downtime")
		num(b, "downtime_id", d.Number())
		b.at("entry_time", &d.CreatedAt)
		b.at("start_time", &d.StartTime)
		b.at("flex_downtime_start", flexStart)
		b.at("end_time", &d.EndTime)
		num(b, "triggered_by", numbers[d.TriggeredBy])
		b.flag("fixed", !flexible)
		num(b, "duration", int64(length/time.Second))
		b.flag("is_in_effect", d.Active)
		b.text("author", d.Author)
		b.text("comment", d.Comment)
		b.close()
	}
}

// openAbout opens a "host<what>" or "service<what>" block.
func openAbout(b *blocks, objType domain.ObjectType, host, desc, what string) {
	if !isService(objType, desc) {
		b.open("host" + what)
		b.text("host_name", host)
		return
	}
	b.open("service" + what)
	b.text("host_name", host)
	b.text("service_description", desc)
}
