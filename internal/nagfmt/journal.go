// SPDX-License-Identifier: AGPL-3.0-or-later

package nagfmt

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// Topic sorts the entries of the event log the way the log_* directives do.
type Topic int

// The topics of the event log.
const (
	TopicAlert Topic = iota
	TopicRetry       // a soft state
	TopicNotification
	TopicEventHandler
	TopicFlapping
	TopicDowntime
	TopicPassiveCheck
	TopicExternalCommand
)

// Entry is a line of the event log.
type Entry struct {
	At         time.Time
	Topic      Topic
	ObjectType domain.ObjectType // empty for a command
	// State is the state the entry is about, if it is about one.
	State string
	Text  string
}

// String returns the entry as nagios.log holds it.
func (e *Entry) String() string { return Stamped(e.At, e.Text) }

// Stamped puts its time before a line of nagios.log.
func Stamped(at time.Time, text string) string { return fmt.Sprintf("[%d] %s", at.Unix(), text) }

// Wanted reports whether the configuration asks for the entry. As in Shinken, what is not
// refused is logged.
func (e *Entry) Wanted(gs *domain.GlobalSettings) bool {
	refused := func(p *bool) bool { return p != nil && !*p }
	switch e.Topic {
	case TopicRetry:
		if e.ObjectType == domain.ObjectService {
			return !refused(gs.LogServiceRetries)
		}
		return !refused(gs.LogHostRetries)
	case TopicNotification:
		return !refused(gs.LogNotifications)
	case TopicEventHandler:
		return !refused(gs.LogEventHandlers)
	case TopicPassiveCheck:
		return !refused(gs.LogPassiveChecks)
	case TopicExternalCommand:
		return !refused(gs.LogExternalCommands)
	default:
		return true
	}
}

// Journal turns the events of Schedulers into log entries. It remembers what the previous events
// said, to notice what changed. It is not safe for concurrent use.
type Journal struct {
	objects  map[domain.ServiceKey]memory
	commands [rememberedCommands]commandCopy
	next     int
}

// memory is what the last event told about a host, or a service.
type memory struct {
	checked   int64 // when it was last checked
	stateType domain.StateType
	attempt   int32
	flapping  bool
}

// rememberedCommands is far more than the commands that can cross on their way here.
const rememberedCommands = 64

// commandCopy identifies a command: those for the whole installation reach every Scheduler, and
// each reports it.
type commandCopy struct {
	at     int64
	line   string
	source string
}

// Entries returns what the event adds to the log.
func (j *Journal) Entries(b *domain.Brok) []Entry {
	switch b.Type {
	case domain.BrokInitialSync:
		if p, ok := decode[domain.InitialSyncPayload](b); ok {
			for i := range p.Hosts {
				j.remember(p.Hosts[i].AsService())
			}
			for i := range p.Services {
				j.remember(&p.Services[i])
			}
		}
	case domain.BrokHostStatus:
		if h, ok := decode[domain.HostStatus](b); ok && h.Name != "" {
			return j.status(b, domain.ObjectHost, h.AsService(), h.State.String())
		}
	case domain.BrokServiceStatus:
		if s, ok := decode[domain.ServiceStatus](b); ok && s.HostName != "" && s.Description != "" {
			return j.status(b, domain.ObjectService, s, s.State.String())
		}
	case domain.BrokStateHistory:
		if e, ok := decode[domain.StateHistoryEntry](b); ok {
			topic := TopicAlert
			if e.StateType == domain.StateSoft {
				topic = TopicRetry
			}
			return entry(b, e.OccurredAt, topic, e.ObjectType, e.ServiceDesc, e.State, StateAlert(e))
		}
	case domain.BrokNotification:
		if n, ok := decode[domain.NotificationLogEntry](b); ok {
			if n.NotificationType == domain.NotificationEventHandler {
				return entry(b, n.OccurredAt, TopicEventHandler, n.ObjectType, n.ServiceDesc, n.State, j.eventHandler(n))
			}
			return entry(b, n.OccurredAt, TopicNotification, n.ObjectType, n.ServiceDesc, n.State, Notification(n))
		}
	case domain.BrokDowntime:
		if d, ok := decode[domain.Downtime](b); ok {
			if text, _ := DowntimeAlert(d); text != "" {
				return entry(b, b.Timestamp, TopicDowntime, d.ObjectType, d.ServiceDesc, "", text)
			}
		}
	case domain.BrokExternalCommand:
		if c, ok := decode[domain.ExternalCommandLog](b); ok && !j.alreadyReported(c, b.Source) {
			e := entry(b, c.OccurredAt, TopicExternalCommand, "", "", "", "EXTERNAL COMMAND: "+oneLine(c.Line))
			e[0].ObjectType = ""
			return e
		}
	default:
	}
	return nil
}

func decode[T any](b *domain.Brok) (*T, bool) {
	var v T
	if err := json.Unmarshal(b.Payload, &v); err != nil {
		return nil, false
	}
	return &v, true
}

func entry(b *domain.Brok, at time.Time, topic Topic, objType domain.ObjectType, desc, state, text string) []Entry {
	if at.IsZero() {
		at = b.Timestamp
	}
	if isService(objType, desc) {
		objType = domain.ObjectService
	} else {
		objType = domain.ObjectHost
	}
	return []Entry{{At: at, Topic: topic, ObjectType: objType, State: strings.ToUpper(state), Text: text}}
}

// remember stores what st says and returns what the previous event said.
func (j *Journal) remember(st *domain.ServiceStatus) (was memory, known bool) {
	if j.objects == nil {
		j.objects = make(map[domain.ServiceKey]memory)
	}
	key := st.Key()
	was, known = j.objects[key]
	now := memory{stateType: st.StateType, attempt: int32(min(max(st.Attempt, 0), 1<<20)), flapping: st.Flapping}
	if st.LastCheck != nil {
		now.checked = st.LastCheck.UnixNano()
	}
	j.objects[key] = now
	return was, known
}

// status notices the passive results and the changes of flapping in a status.
func (j *Journal) status(b *domain.Brok, objType domain.ObjectType, st *domain.ServiceStatus, state string) []Entry {
	was, known := j.remember(st)
	var out []Entry
	const passive = 1
	if st.CheckType == passive && st.LastCheck != nil && !st.LastCheck.IsZero() && was.checked != st.LastCheck.UnixNano() {
		text := line(objType, st.Description, "CHECK",
			about(st.HostName, st.Description, fmt.Sprint(stateCode(st.State)), st.Output)...)
		out = entry(b, *st.LastCheck, TopicPassiveCheck, objType, st.Description, state, "PASSIVE "+text)
	}
	if known && was.flapping != st.Flapping {
		what := "STOPPED; %s appears to have stopped flapping (%.1f%% change)"
		if st.Flapping {
			what = "STARTED; %s appears to have started flapping (%.1f%% change)"
		}
		kind := "Host"
		if objType == domain.ObjectService {
			kind = "Service"
		}
		text := line(objType, st.Description, "FLAPPING ALERT",
			about(st.HostName, st.Description, fmt.Sprintf(what, kind, st.PercentStateChange))...)
		out = append(out, entry(b, b.Timestamp, TopicFlapping, objType, st.Description, state, text)...)
	}
	return out
}

func (j *Journal) eventHandler(n *domain.NotificationLogEntry) string {
	st := j.objects[domain.ServiceKey{HostName: n.HostName, Description: n.ServiceDesc}]
	return EventHandler(n, st.stateType, int(st.attempt))
}

// alreadyReported reports whether another Scheduler told about the same command.
func (j *Journal) alreadyReported(c *domain.ExternalCommandLog, source string) bool {
	at := c.OccurredAt.UnixNano()
	for i := range j.commands {
		if k := &j.commands[i]; k.at == at && k.line == c.Line && k.source != source {
			return true
		}
	}
	j.commands[j.next] = commandCopy{at: at, line: c.Line, source: source}
	j.next = (j.next + 1) % rememberedCommands
	return false
}
