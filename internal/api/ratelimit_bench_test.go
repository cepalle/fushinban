// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func BenchmarkRateLimiter_ParallelShardedHighCardinality(b *testing.B) {
	rl := NewRateLimiter(100, time.Minute)
	ips := make([]string, 16384)
	for i := range ips {
		ips[i] = fmt.Sprintf("10.%d.%d.%d", (i>>16)&0xff, (i>>8)&0xff, i&0xff)
	}
	var idx atomic.Uint64

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n := idx.Add(1)
			rl.Allow(ips[n&16383])
		}
	})
}
