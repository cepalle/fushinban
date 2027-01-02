// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

const (
	actionAcknowledge = "acknowledge"
	actionDowntime    = "downtime"
	actionForceCheck  = "force_check"
	// maxProblemTargets bounds one command: past it, the group is to be narrowed down.
	maxProblemTargets      = 5000
	defaultDowntimeMinutes = 120
)

// ProblemCommandRequest sends one command about every root problem a search finds: the same
// failure on three hundred hosts is answered once.
type ProblemCommandRequest struct {
	Action string `json:"action"`

	Realm        string `json:"realm,omitempty"`
	HostGroup    string `json:"hostgroup,omitempty"`
	ServiceGroup string `json:"servicegroup,omitempty"`
	Host         string `json:"host,omitempty"`
	Check        string `json:"check,omitempty"`
	Impact       string `json:"business_impact,omitempty"`
	Symptom      string `json:"symptom,omitempty"`
	State        string `json:"state,omitempty"`
	Search       string `json:"q,omitempty"`
	Unhandled    bool   `json:"unhandled,omitempty"`
	Handled      bool   `json:"handled,omitempty"`

	Comment string `json:"comment"`
	// Sticky, Persistent, Notify and IncludeAcknowledged are about acknowledgements.
	Sticky              bool `json:"sticky"`
	Persistent          bool `json:"persistent"`
	Notify              bool `json:"notify"`
	IncludeAcknowledged bool `json:"include_acknowledged"`
	// StartTime and EndTime are those of a downtime: from now on, for two hours, by default.
	StartTime *time.Time `json:"start_time,omitempty"`
	EndTime   *time.Time `json:"end_time,omitempty"`
}

// ProblemCommandResponse tells what became of a command about many problems.
type ProblemCommandResponse struct {
	Matched   int `json:"matched"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	// Skipped counts those that were already acknowledged, and left as they were.
	Skipped int      `json:"skipped"`
	Errors  []string `json:"errors"`
}

func (r *ProblemCommandRequest) query(redact func(string) string) problemQuery {
	return problemQuery{
		objectFilter: objectFilter{
			Realm: r.Realm, HostGroup: r.HostGroup, ServiceGroup: r.ServiceGroup,
			Host: r.Host, Check: r.Check, Impact: r.Impact,
		},
		Symptom: r.Symptom, State: r.State, Search: r.Search, Unhandled: r.Unhandled, Handled: r.Handled, Redact: redact,
	}
}

// validate refuses what would act on more than meant, or cannot be carried out.
func (r *ProblemCommandRequest) validate(now time.Time) error {
	if r.Action != actionAcknowledge && r.Action != actionDowntime && r.Action != actionForceCheck {
		return fmt.Errorf("%w: action must be acknowledge, downtime, or force_check", domain.ErrValidation)
	}
	q := r.query(nil)
	if !q.beyondStore() && q.Realm == "" && strings.TrimSpace(q.Search) == "" {
		return fmt.Errorf("%w: say which problems: a symptom, a group, a host, a check, a realm or a search", domain.ErrValidation)
	}
	if r.Action == actionDowntime {
		if start, end := r.window(now); !end.After(start) {
			return fmt.Errorf("%w: end_time must be after start_time", domain.ErrValidation)
		}
	}
	return nil
}

func (r *ProblemCommandRequest) window(now time.Time) (start, end time.Time) {
	start = now
	if r.StartTime != nil {
		start = r.StartTime.UTC()
	}
	end = start.Add(defaultDowntimeMinutes * time.Minute)
	if r.EndTime != nil {
		end = r.EndTime.UTC()
	}
	return start, end
}

// commands returns what to send for the problems found, and how many are left alone.
func (r *ProblemCommandRequest) commands(found []foundProblem, now time.Time) (out []domain.ExternalCommand, skipped int) {
	start, end := r.window(now)
	out = make([]domain.ExternalCommand, 0, len(found))
	for i := range found {
		p := &found[i]
		cmd := domain.ExternalCommand{
			ObjectType: p.ObjectType, HostName: p.HostName, ServiceDesc: p.ServiceDesc,
			Comment: r.Comment, Timestamp: now,
		}
		switch r.Action {
		case actionDowntime:
			cmd.Kind, cmd.StartTime, cmd.EndTime = domain.CmdScheduleDowntime, &start, &end
		case actionForceCheck:
			cmd.Kind = domain.CmdForceCheck
		default:
			if p.Acknowledged && !r.IncludeAcknowledged {
				skipped++
				continue
			}
			cmd.Kind, cmd.Sticky, cmd.Persistent, cmd.Notify = domain.CmdAcknowledge, r.Sticky, r.Persistent, r.Notify
		}
		out = append(out, cmd)
	}
	return out, skipped
}

// maxAuditedTargets bounds the objects an audit entry names.
const maxAuditedTargets = 200

func commandTargets(commands []domain.ExternalCommand) []string {
	out := make([]string, 0, min(len(commands), maxAuditedTargets))
	for i := range commands[:min(len(commands), maxAuditedTargets)] {
		c := &commands[i]
		out = append(out, targetLabel(c.ObjectType, c.HostName, c.ServiceDesc))
	}
	return out
}
