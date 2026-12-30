// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"

	"github.com/cepalle/shinken-go/internal/domain"
)

// BrokTarget is the minimal persistence surface needed to apply a decoded domain.Brok.
// Both postgres.Store, memory.Store, and transaction-scoped wrappers implement it.
type BrokTarget interface {
	UpsertHostStatus(ctx context.Context, h domain.HostStatus) error
	UpsertServiceStatus(ctx context.Context, s domain.ServiceStatus) error
	SyncSchedulerState(ctx context.Context, schedulerName string, hosts []domain.HostStatus, services []domain.ServiceStatus) error
	AppendStateHistory(ctx context.Context, entry domain.StateHistoryEntry) error
	InsertPerfdata(ctx context.Context, points []domain.PerfdataPoint) error
	UpsertDowntime(ctx context.Context, d domain.Downtime) error
	UpsertAcknowledgement(ctx context.Context, a domain.Acknowledgement) error
	UpsertComment(ctx context.Context, c domain.Comment) error
	DeleteComment(ctx context.Context, id string) error
	AppendNotification(ctx context.Context, entry NotificationLogEntry) error
	UpsertDaemon(ctx context.Context, d domain.DaemonInfo) error
	SaveConfigSnapshot(ctx context.Context, snap domain.ConfigSnapshot) error
	UpsertContactDowntime(ctx context.Context, d domain.ContactDowntime) error
	UpsertRuntimeOverride(ctx context.Context, o domain.RuntimeOverride) error
}

// InitialSyncApplier is an optional extension implemented by stores that apply a
// full BrokInitialSync atomically inside a single transaction or lock acquisition.
type InitialSyncApplier interface {
	ApplyInitialSync(ctx context.Context, p domain.InitialSyncPayload) error
}

// ApplyBrokTo decodes a single domain.Brok payload and dispatches it to target.
// Shared across postgres.Store and memory.Store to keep decoding semantics identical.
func ApplyBrokTo(ctx context.Context, target BrokTarget, b domain.Brok) error {
	switch b.Type {
	case domain.BrokInitialSync:
		var p domain.InitialSyncPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		if isa, ok := target.(InitialSyncApplier); ok {
			return isa.ApplyInitialSync(ctx, p)
		}
		if err := target.SyncSchedulerState(ctx, p.SchedulerName, p.Hosts, p.Services); err != nil {
			return err
		}
		for _, d := range p.Downtimes {
			if err := target.UpsertDowntime(ctx, d); err != nil {
				return err
			}
		}
		for _, a := range p.Acknowledgements {
			if err := target.UpsertAcknowledgement(ctx, a); err != nil {
				return err
			}
		}
		for _, c := range p.Comments {
			if err := target.UpsertComment(ctx, c); err != nil {
				return err
			}
		}
		for _, cd := range p.ContactDowntimes {
			if err := target.UpsertContactDowntime(ctx, cd); err != nil {
				return err
			}
		}
		for _, o := range p.Overrides {
			if err := target.UpsertRuntimeOverride(ctx, o); err != nil {
				return err
			}
		}
		return nil
	case domain.BrokContactDowntime:
		var cd domain.ContactDowntime
		if err := json.Unmarshal(b.Payload, &cd); err != nil {
			return err
		}
		return target.UpsertContactDowntime(ctx, cd)
	case domain.BrokRuntimeOverride:
		var o domain.RuntimeOverride
		if err := json.Unmarshal(b.Payload, &o); err != nil {
			return err
		}
		return target.UpsertRuntimeOverride(ctx, o)
	case domain.BrokHostStatus:
		var h domain.HostStatus
		if err := json.Unmarshal(b.Payload, &h); err != nil {
			return err
		}
		return target.UpsertHostStatus(ctx, h)
	case domain.BrokServiceStatus:
		var svc domain.ServiceStatus
		if err := json.Unmarshal(b.Payload, &svc); err != nil {
			return err
		}
		return target.UpsertServiceStatus(ctx, svc)
	case domain.BrokStateHistory:
		var e domain.StateHistoryEntry
		if err := json.Unmarshal(b.Payload, &e); err != nil {
			return err
		}
		return target.AppendStateHistory(ctx, e)
	case domain.BrokPerfdata:
		var p domain.PerfdataBatchPayload
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		return target.InsertPerfdata(ctx, p.Points)
	case domain.BrokDowntime:
		var d domain.Downtime
		if err := json.Unmarshal(b.Payload, &d); err != nil {
			return err
		}
		return target.UpsertDowntime(ctx, d)
	case domain.BrokAcknowledgement:
		var a domain.Acknowledgement
		if err := json.Unmarshal(b.Payload, &a); err != nil {
			return err
		}
		return target.UpsertAcknowledgement(ctx, a)
	case domain.BrokComment:
		var c domain.Comment
		if err := json.Unmarshal(b.Payload, &c); err != nil {
			return err
		}
		return target.UpsertComment(ctx, c)
	case domain.BrokCommentDelete:
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(b.Payload, &p); err != nil {
			return err
		}
		return target.DeleteComment(ctx, p.ID)
	case domain.BrokNotification:
		var n NotificationLogEntry
		if err := json.Unmarshal(b.Payload, &n); err != nil {
			return err
		}
		return target.AppendNotification(ctx, n)
	case domain.BrokDaemonStatus:
		var d domain.DaemonInfo
		if err := json.Unmarshal(b.Payload, &d); err != nil {
			return err
		}
		return target.UpsertDaemon(ctx, d)
	case domain.BrokConfigSnapshot:
		var snap domain.ConfigSnapshot
		if err := json.Unmarshal(b.Payload, &snap); err != nil {
			return err
		}
		return target.SaveConfigSnapshot(ctx, snap)
	default:
		return nil
	}
}
