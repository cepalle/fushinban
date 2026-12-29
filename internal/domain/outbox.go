// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

import "time"

// Outbox entry lifecycle. An alert is handed to a Reactionner only after its entry
// moved from OutboxPending to OutboxDispatched, and a dispatched entry is never sent
// again unless the Reactionner proved that nothing left. That is what makes delivery
// at-most-once: a crash can lose track of an alert, it can never repeat one.
const (
	// OutboxPending marks an alert that has not been handed to any Reactionner yet.
	OutboxPending = "pending"
	// OutboxDispatched marks an alert handed to a Reactionner whose outcome is not known yet.
	OutboxDispatched = "dispatched"
	// OutboxDelivered marks an alert confirmed as sent.
	OutboxDelivered = "delivered"
	// OutboxDeadLetter marks an alert that failed and will not be retried.
	OutboxDeadLetter = "dead_letter"
	// OutboxUnconfirmed marks an alert whose outcome was lost (for example a Reactionner
	// that died while sending). It may have been sent, so it is reported and never resent.
	OutboxUnconfirmed = "unconfirmed"
)

// OutboxEntry is the durable record of one alert (or event handler run).
type OutboxEntry struct {
	ID             string              `json:"id"`
	IdempotencyKey string              `json:"idempotency_key"`
	SchedulerName  string              `json:"scheduler_name"`
	Request        NotificationRequest `json:"request"`
	// Attempts counts how many times the alert was handed to a Reactionner.
	Attempts      int       `json:"attempts"`
	MaxAttempts   int       `json:"max_attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
	Status        string    `json:"status"`
	LastError     string    `json:"last_error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`

	// HostStatus or ServiceStatus is the state of the monitored object right after the
	// alert was decided. A Scheduler taking over the host restores it when it is newer than
	// the regularly persisted state, so it knows the alert exists and does not raise it again.
	HostStatus    *HostStatus    `json:"host_status,omitempty"`
	ServiceStatus *ServiceStatus `json:"service_status,omitempty"`

	// HostTerm is the term of the host during which the alert was decided (see AlertTakeover).
	// The register refuses the alert once the host changed hands. It is not stored. Zero means
	// that the entry reports what already happened, which ownership has no say in.
	HostTerm int64 `json:"host_term,omitempty"`
}

// Clone returns a deep copy of e.
func (e OutboxEntry) Clone() OutboxEntry {
	out := e
	out.Request.CommandArgs = CloneStrings(e.Request.CommandArgs)
	if e.HostStatus != nil {
		out.HostStatus = e.HostStatus.Clone()
	}
	if e.ServiceStatus != nil {
		out.ServiceStatus = e.ServiceStatus.Clone()
	}
	return out
}

// OutboxClaims is the answer to a request to hand alerts over to a Reactionner. An alert listed
// in neither field was already handed over or closed, and must be forgotten.
type OutboxClaims struct {
	// Granted lists the alerts that may be sent now.
	Granted []string `json:"granted,omitempty"`
	// NotOwned lists the alerts of hosts that belong to another process.
	NotOwned []string `json:"not_owned,omitempty"`
}

// AlertOwner identifies the only Scheduler process allowed to send alerts for a host.
type AlertOwner struct {
	// ID is unique per process: a restarted Scheduler never shares it with its predecessor.
	ID             string `json:"id"`
	LeaderEpoch    int64  `json:"leader_epoch"`
	SchedulerEpoch int64  `json:"scheduler_epoch"`
}

// AlertTakeover is the answer to a process that becomes the owner of hosts.
type AlertTakeover struct {
	// Terms gives the term of each host, a number that grows every time the host changes hands.
	// A process that finds another term than the one it remembers missed something.
	Terms map[string]int64 `json:"terms"`
	// Pending and Latest describe the hosts whose term is not the one the caller remembered:
	// the alerts still to be sent, and the last alert of each host and service that carries the
	// state of the object. Nobody else can add to them any more.
	Pending []OutboxEntry `json:"pending,omitempty"`
	Latest  []OutboxEntry `json:"latest,omitempty"`
}

// Supersedes reports whether o was assigned at the same time as or later than other.
func (o AlertOwner) Supersedes(other AlertOwner) bool {
	if o.LeaderEpoch != other.LeaderEpoch {
		return o.LeaderEpoch > other.LeaderEpoch
	}
	return o.SchedulerEpoch >= other.SchedulerEpoch
}
