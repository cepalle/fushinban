// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"context"
	"encoding/json"

	"github.com/cepalle/fushinban/internal/domain"
)

// MaterializeInitialSync expands any Zstd long-output sidecars in p inline onto
// p.Hosts and p.Services and clears the sidecar slices. Returns true if p carried
// sidecars that were cleared/expanded.
func MaterializeInitialSync(ctx context.Context, codec *Codec, p *domain.InitialSyncPayload) bool {
	if p == nil {
		return false
	}
	changed := false
	if len(p.HostLongSidecars) > 0 {
		if codec != nil {
			limit := min(len(p.HostLongSidecars), len(p.Hosts))
			for idx := range limit {
				sc := p.HostLongSidecars[idx]
				if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 {
					if plain, err := codec.Decode(ctx, sc.DictID, sc.Blob); err == nil {
						p.Hosts[idx].LongOutput = plain
					}
				}
			}
		}
		p.HostLongSidecars = nil
		changed = true
	}
	if len(p.ServiceLongSidecars) > 0 {
		if codec != nil {
			limit := min(len(p.ServiceLongSidecars), len(p.Services))
			for idx := range limit {
				sc := p.ServiceLongSidecars[idx]
				if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 {
					if plain, err := codec.Decode(ctx, sc.DictID, sc.Blob); err == nil {
						p.Services[idx].LongOutput = plain
					}
				}
			}
		}
		p.ServiceLongSidecars = nil
		changed = true
	}
	return changed
}

// PatchStatusLongOutput injects plain into a serialized BrokHostStatus or BrokServiceStatus
// JSON payload, reusing decodedHost or decodedSvc when already unmarshaled by the caller.
func PatchStatusLongOutput(
	brokType domain.BrokType,
	payload json.RawMessage,
	decodedHost *domain.HostStatus,
	decodedSvc *domain.ServiceStatus,
	plain string,
) (json.RawMessage, bool) {
	switch brokType {
	case domain.BrokHostStatus:
		h := decodedHost
		if h == nil {
			var parsed domain.HostStatus
			if err := json.Unmarshal(payload, &parsed); err != nil {
				return payload, false
			}
			h = &parsed
		}
		h.LongOutput = plain
		raw, err := json.Marshal(h)
		if err != nil {
			return payload, false
		}
		return raw, true
	case domain.BrokServiceStatus:
		s := decodedSvc
		if s == nil {
			var parsed domain.ServiceStatus
			if err := json.Unmarshal(payload, &parsed); err != nil {
				return payload, false
			}
			s = &parsed
		}
		s.LongOutput = plain
		raw, err := json.Marshal(s)
		if err != nil {
			return payload, false
		}
		return raw, true
	default:
		return payload, false
	}
}
