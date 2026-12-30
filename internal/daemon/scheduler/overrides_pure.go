// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import "github.com/cepalle/shinken-go/internal/domain"

// flagBits returns the bits of the on/off flags that differ from the configuration.
func flagBits(cfg *objectConfig, st *liveStatus) uint64 {
	var bits uint64
	for _, f := range objectFlags(cfg, st) {
		if *f.live != f.configured {
			bits |= f.bit
		}
	}
	return bits
}

// objectFlag is an on/off flag that commands change in the status of an object.
type objectFlag struct {
	bit        uint64
	configured bool
	live       *bool
}

func objectFlags(cfg *objectConfig, st *liveStatus) [4]objectFlag {
	return [4]objectFlag{
		{domain.ModNotifications, cfg.notifications, st.notifications},
		{domain.ModActiveChecks, cfg.activeChecks, st.activeChecks},
		{domain.ModPassiveChecks, cfg.passiveChecks, st.passiveChecks},
		{domain.ModEventHandlerEnabled, cfg.eventHandler, st.eventHandler},
	}
}
