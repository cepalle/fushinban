// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"hash/fnv"
	"time"
)

const (
	idNodes        = 64
	idTicksPerMsec = 16
)

// idSequence numbers events, problems and downtimes. Numbers only grow, even when another
// Scheduler or another process takes over, and two Schedulers do not give the same ones: they
// are made of the time followed by a number of the Scheduler. They stay below 2^53, which
// JavaScript clients read exactly.
type idSequence struct {
	node uint64
	tick uint64
}

func newIDSequence(schedulerName string) idSequence {
	h := fnv.New32a()
	h.Write([]byte(schedulerName))
	return idSequence{node: uint64(h.Sum32()) % idNodes}
}

func (s *idSequence) next(now time.Time) uint64 {
	s.tick = max(s.tick+1, uint64(max(now.UnixMilli(), 0))*idTicksPerMsec)
	return s.tick*idNodes + s.node
}
