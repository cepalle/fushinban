// SPDX-License-Identifier: AGPL-3.0-or-later

package domain

// AsService gives a host the shape of a service, to handle once the fields they share.
func (h *HostStatus) AsService() *ServiceStatus {
	state := func(s HostState) ServiceState {
		if s == HostPending {
			return ServicePending
		}
		return ServiceState(s)
	}
	return &ServiceStatus{
		HostName:             h.Name,
		Realm:                h.Realm,
		State:                state(h.State),
		LastState:            state(h.LastState),
		LastHardState:        state(h.LastHardState),
		StateType:            h.StateType,
		Attempt:              h.Attempt,
		MaxAttempts:          h.MaxAttempts,
		Output:               h.Output,
		LongOutput:           h.LongOutput,
		PerfdataRaw:          h.PerfdataRaw,
		LatencyMs:            h.LatencyMs,
		ExecutionTimeMs:      h.ExecutionTimeMs,
		LastCheck:            h.LastCheck,
		NextCheck:            h.NextCheck,
		LastStateChange:      h.LastStateChange,
		LastHardStateChange:  h.LastHardStateChange,
		StateTimes:           h.StateTimes,
		EventID:              h.EventID,
		LastEventID:          h.LastEventID,
		ProblemID:            h.ProblemID,
		LastProblemID:        h.LastProblemID,
		CheckType:            h.CheckType,
		CheckSource:          h.CheckSource,
		AckType:              h.AckType,
		ModifiedAttributes:   h.ModifiedAttributes,
		LastNotification:     h.LastNotification,
		NotificationNumber:   h.NotificationNumber,
		NotificationID:       h.NotificationID,
		Flapping:             h.Flapping,
		PercentStateChange:   h.PercentStateChange,
		Acknowledged:         h.Acknowledged,
		AckAuthor:            h.AckAuthor,
		AckComment:           h.AckComment,
		DowntimeDepth:        h.DowntimeDepth,
		ActiveChecksEnabled:  h.ActiveChecksEnabled,
		PassiveChecksEnabled: h.PassiveChecksEnabled,
		NotificationsEnabled: h.NotificationsEnabled,
		BusinessImpact:       h.BusinessImpact,
		DisplayName:          h.DisplayName,
		Notes:                h.Notes,
		NotesURL:             h.NotesURL,
		ActionURL:            h.ActionURL,
		IconImage:            h.IconImage,
		IconImageAlt:         h.IconImageAlt,
		Coords2D:             h.Coords2D,
		CheckCommand:         h.CheckCommand,
		EventHandler:         h.EventHandler,
		EventHandlerEnabled:  h.EventHandlerEnabled,
		UpdatedAt:            h.UpdatedAt,
	}
}
