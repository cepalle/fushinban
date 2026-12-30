//go:build scalebench

// SPDX-License-Identifier: AGPL-3.0-or-later

package cluster

import (
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/daemon/scheduler"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func readHeapLiveBytes() (heapObjects, heapTotal uint64) {
	runtime.GC()
	runtime.GC()
	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/total:bytes"},
	}
	metrics.Read(samples)
	if samples[0].Value.Kind() == metrics.KindUint64 {
		heapObjects = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		heapTotal = samples[1].Value.Uint64()
	}
	return heapObjects, heapTotal
}

func buildScaleRawConfig(numHosts, svcsPerHost int) *config.RawConfig {
	var sb strings.Builder
	sb.Grow(numHosts * 256)
	sb.WriteString(`
define timeperiod {
    timeperiod_name 24x7
    monday 00:00-24:00
    tuesday 00:00-24:00
    wednesday 00:00-24:00
    thursday 00:00-24:00
    friday 00:00-24:00
    saturday 00:00-24:00
    sunday 00:00-24:00
}
define command {
    command_name check_dummy
    command_line builtin://check_dummy $ARG1$ $ARG2$
}
define contact {
    contact_name oncall
    email oncall@example.local
    host_notification_commands check_dummy
    service_notification_commands check_dummy
}
define realm {
    realm_name All
    default 1
}
define host {
    name base-host
    register 0
    check_command check_dummy!0!UP
    check_period 24x7
    contacts oncall
    max_check_attempts 3
}
define host {
    name linux-host
    use base-host
    register 0
    hostgroups +linux-servers
    _ENV prod
}
define service {
    name base-svc
    register 0
    check_period 24x7
    contacts oncall
    max_check_attempts 3
}
`)
	for i := range numHosts {
		parent := ""
		if i > 0 {
			parent = fmt.Sprintf("    parents host-%05d\n", (i-1)/8)
		}
		fmt.Fprintf(&sb, "define host {\n    use linux-host\n    host_name host-%05d\n    address 10.%d.%d.%d\n%s    hostgroups +all-hosts\n}\n",
			i, (i>>16)&0xff, (i>>8)&0xff, i&0xff, parent)
	}
	for s := range svcsPerHost {
		fmt.Fprintf(&sb, "define service {\n    use base-svc\n    host_name linux-host\n    service_description svc-%02d\n    servicegroups all-svcs\n    check_command check_dummy!0!OK\n}\n", s)
	}
	raw, err := config.ParseText("scale.cfg", sb.String())
	if err != nil {
		panic(err)
	}
	return raw
}

func BenchmarkMemoryFootprint_Scheduler(b *testing.B) {
	tiers := []struct {
		name        string
		hosts       int
		svcsPerHost int
	}{
		{"1k_services", 200, 5},
		{"10k_services", 2000, 5},
		{"50k_services", 5000, 10},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	scheds := []domain.SatelliteConfig{{
		Name:    "sched-1",
		Role:    domain.RoleScheduler,
		Realm:   "All",
		Address: "127.0.0.1",
		Port:    7768,
	}}
	for _, tc := range tiers {
		b.Run(tc.name, func(b *testing.B) {
			totalSvcs := tc.hosts * tc.svcsPerHost
			for range b.N {
				baseHeap, _ := readHeapLiveBytes()

				raw := buildScaleRawConfig(tc.hosts, tc.svcsPerHost)
				compiled, res, err := config.Compile(raw)
				if err != nil || !res.Valid {
					b.Fatalf("Compile: err=%v valid=%v", err, res.Valid)
				}
				raw = nil

				plan := compiled.BuildDispatchPlan(scheds)
				slice := plan["sched-1"]
				cfgHash := compiled.Hash
				compiled = nil
				plan = nil

				sched, err := scheduler.New(scheduler.Options{
					Name:   "sched-1",
					Realm:  "All",
					Clock:  clock.NewFake(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)),
					Logger: logger,
				})
				if err != nil {
					b.Fatalf("scheduler.New: %v", err)
				}
				if err := sched.ApplyConfig(rpc.PushConfigRequest{
					Active:         true,
					LeaderEpoch:    1,
					SchedulerEpoch: 1,
					ConfigHash:     cfgHash,
					Slice:          &slice,
				}); err != nil {
					b.Fatalf("ApplyConfig: %v", err)
				}
				slice = domain.RealmConfigSlice{}

				// Submit one realistic check result per service to populate steady-state runtime.
				batch := make([]domain.CheckResult, 0, 256)
				now := time.Date(2026, 12, 30, 12, 1, 0, 0, time.UTC)
				metricsSample, _ := perfdata.Parse("rta=1.23ms;50;100;0;500 pl=0%;5;20;0;100")
				for i := 0; i < tc.hosts; i++ {
					hName := fmt.Sprintf("host-%05d", i)
					for j := 0; j < tc.svcsPerHost; j++ {
						batch = append(batch, domain.CheckResult{
							ObjectType:  domain.ObjectService,
							HostName:    hName,
							ServiceDesc: fmt.Sprintf("svc-%02d", j),
							ExitCode:    0,
							Output:      "OK - service healthy",
							Perfdata:    metricsSample,
							PerfdataRaw: "rta=1.23ms;50;100;0;500 pl=0%;5;20;0;100",
							CheckTime:   now,
						})
						if len(batch) >= 256 {
							sched.SubmitResults(batch)
							batch = batch[:0]
						}
					}
				}
				if len(batch) > 0 {
					sched.SubmitResults(batch)
				}

				afterHeap, afterSys := readHeapLiveBytes()
				var retained uint64
				if afterHeap > baseHeap {
					retained = afterHeap - baseHeap
				}
				b.ReportMetric(float64(retained)/(1024*1024), "retained-heap-MB")
				b.ReportMetric(float64(afterSys)/(1024*1024), "sys-MB")
				b.ReportMetric(float64(retained)/float64(totalSvcs), "bytes/svc")

				runtime.KeepAlive(sched)
				sched.Close()
			}
		})
	}
}

func BenchmarkMemoryFootprint_OutputCodec_256Dicts(b *testing.B) {
	basePayload := strings.Repeat("CHECK_OK interface eth0 rx=123456 tx=654321 errors=0 drops=0 status=up\n", 80) // ~5.6 KiB
	samples := make([][]byte, 24)
	for i := range samples {
		samples[i] = []byte(fmt.Sprintf("host=web-%03d %s", i, basePayload))
	}
	baseDict, err := outputcodec.TrainDictionary("all|service|check_if|if", samples)
	if err != nil {
		b.Fatalf("TrainDictionary: %v", err)
	}

	for range b.N {
		baseHeap, _ := readHeapLiveBytes()
		codec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			b.Fatalf("NewCodec: %v", err)
		}
		for i := 1; i <= 256; i++ {
			d := baseDict
			d.ID = int32(i)
			d.FamilyKey = fmt.Sprintf("all|service|check_%03d|svc", i)
			d.Bytes = append([]byte(nil), baseDict.Bytes...)
			d.ContentSHA256 = fmt.Sprintf("%064x", i)
			if err := codec.RegisterDictionary(d); err != nil {
				b.Fatalf("RegisterDictionary %d: %v", i, err)
			}
			dictID, blob, ok := codec.Encode(d.FamilyKey, fmt.Sprintf("host=node-%03d %s", i, basePayload))
			if !ok || dictID != int32(i) {
				b.Fatalf("Encode dict %d: ok=%v dictID=%d", i, ok, dictID)
			}
			if _, err := codec.DecodeCached(dictID, blob); err != nil {
				b.Fatalf("DecodeCached dict %d: %v", i, err)
			}
		}
		afterHeap, afterSys := readHeapLiveBytes()
		var retained uint64
		if afterHeap > baseHeap {
			retained = afterHeap - baseHeap
		}
		b.ReportMetric(float64(retained)/(1024*1024), "retained-heap-MB")
		b.ReportMetric(float64(afterSys)/(1024*1024), "sys-MB")
		b.ReportMetric(float64(retained)/256.0/1024.0, "KiB/dict")

		runtime.KeepAlive(codec)
		codec.Close()
	}
}
