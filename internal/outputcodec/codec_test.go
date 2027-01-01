// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/dict"
	"github.com/klauspost/compress/zstd"
)

var customCheckComponents = []string{
	"systemd-journald-audit-gateway", "postgresql-wal-archive-shipper", "kafka-consumer-lag-reconciler",
	"nginx-upstream-tls-handshake", "redis-sentinel-quorum-watcher", "kubernetes-kubelet-volume-mount",
	"prometheus-scrape-target-sync", "vault-dynamic-lease-renewer", "consul-catalog-health-projector",
	"ceph-osd-pg-scrubbing-monitor", "haproxy-backend-drain-controller", "coredns-forward-zone-resolver",
	"elasticsearch-shard-relocator", "rabbitmq-mirror-queue-verifier", "iptables-conntrack-table-guard",
	"docker-overlay2-inode-watchdog", "chrony-stratum-offset-checker", "sshd-certificate-authority-sync",
	"nfs-v4-delegation-lease-tracker", "openssl-ocsp-stapling-validator", "fluentbit-buffer-backpressure",
	"bind9-dnssec-key-rollover-check", "postfix-deferred-queue-inspector", "squid-icp-sibling-cache-probe",
}

var customCheckDescriptions = []string{
	"configuration checksum matches signed baseline manifest in /etc/opt/platform/policy",
	"socket listener bound to internal interface with expected backlog and SO_REUSEPORT flag",
	"worker goroutine pool operational with no stalled transaction locks detected in window",
	"certificate chain verified against corporate root bundle with OCSP response cached",
	"persistent spool directory mounted read-write with inode headroom above safety floor",
	"replication checkpoint advancing monotonically across peer quorum without divergence",
	"telemetry exporter emitting structured counters without dropped scrape intervals",
	"audit trail rotation completed cleanly with immutable archive signature intact",
}

func makeSyntheticCustomOutput(host string, hostIdx int) string {
	var b strings.Builder
	b.Grow(32 << 10)
	fmt.Fprintf(&b, "CRITICAL - inventory drift detected on %s (cluster=eu-west-1a, node=%s.internal)\n", host, host)
	for i := range 180 {
		comp := customCheckComponents[i%len(customCheckComponents)]
		desc := customCheckDescriptions[i%len(customCheckDescriptions)]
		status := "healthy"
		if i == hostIdx%180 {
			status = "degraded"
		}
		fmt.Fprintf(&b,
			"[2026-12-29T14:%02d:%02dZ] host=%s unit=%s/profile-%03d/slot-%c status=%s desc=%q latency=%.2fms mem=%dMB\n",
			i%60, (hostIdx+i)%60,
			host,
			comp,
			i,
			'a'+rune(i%26),
			status,
			desc+" ["+comp+"-section-"+fmt.Sprintf("%03d", i)+"]",
			1.25+float64((hostIdx+i)%300)*0.37,
			512+(hostIdx*13+i*29)%4096,
		)
	}
	return b.String()
}

func makeLarge100KiBOutput(hostIdx int) string {
	var b strings.Builder
	b.Grow(105 << 10)
	for i := range 520 {
		comp := customCheckComponents[i%len(customCheckComponents)]
		desc := customCheckDescriptions[i%len(customCheckDescriptions)]
		// Make every line structurally distinct within a single host output (like a real
		// package/firewall/inventory dump) while staying shared across hosts.
		fmt.Fprintf(&b,
			"entry=%04d component=%s artifact=/opt/platform/releases/v2/%s/module_%03d_%s.so owner=svc_%02d policy=%q peer=172.16.%d.%d lag=%.3fms queue=%d\n",
			i,
			comp,
			comp,
			i,
			fmt.Sprintf("sub%c_rev%d", 'a'+rune(i%26), (i*7)%97),
			i%32,
			desc+"#rule-"+fmt.Sprintf("%04d-%s", i, comp),
			hostIdx%200,
			i%250,
			0.45+float64((hostIdx+i)%90)*0.11,
			(hostIdx+i)%50,
		)
	}
	return b.String()
}

func TestCompactTextEdgeCases(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		c := Compact("", "web-01")
		if !c.IsEmpty() || c.IsCompacted() || c.Len() != 0 || c.PrivateBytes() != 0 || c.String() != "" || !c.EqualString("") {
			t.Fatalf("unexpected empty CompactText: empty=%v compacted=%v len=%d priv=%d", c.IsEmpty(), c.IsCompacted(), c.Len(), c.PrivateBytes())
		}
	})

	t.Run("below min stays raw", func(t *testing.T) {
		s := strings.Repeat("ok=123 ", 50)
		c := Compact(s, "web-01")
		if c.IsCompacted() {
			t.Fatalf("expected raw storage below MinCompactBytes")
		}
		if c.PrivateBytes() != len(s) || !c.EqualString(s) || c.String() != s {
			t.Fatalf("round-trip mismatch for short string")
		}
	})

	t.Run("crlf trailing newline and sentinels", func(t *testing.T) {
		var b strings.Builder
		for i := range 25 {
			fmt.Fprintf(&b, "line %d\x01\x00\x01\x01\x01\x02\x00 trailing \x01 end\r\n", i)
		}
		// Include a final line with no newline and a trailing sentinel byte.
		b.WriteString("final\x01\x02\x01")
		s := b.String()
		c := CompactWithMin(s, "host-01", 0)
		if !c.EqualString(s) {
			t.Fatalf("EqualString returned false")
		}
		if got := c.String(); got != s {
			t.Fatalf("round-trip mismatch: got len=%d want len=%d", len(got), len(s))
		}
	})

	t.Run("invalid utf8", func(t *testing.T) {
		var b strings.Builder
		for i := range 30 {
			b.WriteString("payload \xff\xfe\x80\x01\x00\xc0\xaf metric=")
			fmt.Fprintf(&b, "%dms host=node-01\n", i*17)
		}
		s := b.String()
		c := CompactWithMin(s, "node-01", 0)
		if got := c.String(); got != s {
			t.Fatalf("invalid utf8 round-trip mismatch")
		}
		if !c.EqualString(s) {
			t.Fatalf("EqualString failed for invalid utf8")
		}
	})

	t.Run("trailing newline preserved", func(t *testing.T) {
		sWith := strings.Repeat("status=OK service=alpha latency=12.5ms count=42\n", 20)
		sWithout := strings.TrimSuffix(sWith, "\n")
		cWith := Compact(sWith, "")
		cWithout := Compact(sWithout, "")
		if cWith.String() != sWith || cWith.EqualString(sWithout) {
			t.Fatalf("trailing newline not preserved for sWith")
		}
		if cWithout.String() != sWithout || cWithout.EqualString(sWith) {
			t.Fatalf("missing trailing newline not preserved for sWithout")
		}
	})

	t.Run("hostHint boundary", func(t *testing.T) {
		var b strings.Builder
		for range 12 {
			b.WriteString("exact=web-01 prefix=web-010 suffix=myweb-01 under=web-01_a dash=web-01-b fqdn=web-01.prod.local\n")
		}
		s := b.String()
		c := CompactWithMin(s, "web-01", 0)
		if !c.IsCompacted() {
			t.Fatalf("expected compacted text")
		}
		if c.String() != s || !c.EqualString(s) {
			t.Fatalf("hostHint round-trip mismatch")
		}
		tpl := c.chunks[0].Value()
		wantEsc := string([]byte{escSentinel, escHost})
		if got := strings.Count(tpl, wantEsc); got != 2 {
			t.Fatalf("expected exactly 2 hostHint escapes (exact and fqdn), got %d in %q", got, tpl)
		}
	})

	t.Run("giant single-line json", func(t *testing.T) {
		var b strings.Builder
		b.WriteByte('[')
		for i := range 220 {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"id":%d,"host":"db-01","ip":"10.0.1.%d","ts":"2026-12-29T14:00:00Z","ms":%.2f,"msg":"replication lag nominal"}`, i, i%250, float64(i)*0.5)
		}
		b.WriteByte(']')
		s := b.String()
		if len(s) <= giantLineThreshold {
			t.Fatalf("expected test JSON > %d bytes, got %d", giantLineThreshold, len(s))
		}
		c := Compact(s, "db-01")
		if !c.IsCompacted() {
			t.Fatalf("expected giant JSON to be compacted")
		}
		if len(c.chunks) < 2 {
			t.Fatalf("expected giant JSON to be split into multiple chunks, got %d", len(c.chunks))
		}
		if c.String() != s || !c.EqualString(s) {
			t.Fatalf("giant JSON round-trip mismatch")
		}
	})

	t.Run("tiny line coalescing", func(t *testing.T) {
		var b strings.Builder
		for range 600 {
			b.WriteString("a\n")
		}
		s := b.String()
		c := Compact(s, "")
		if !c.IsCompacted() {
			t.Fatalf("expected coalesced tiny lines to compact")
		}
		// Without coalescing, 600 chunks * 8 bytes = 4800 > len(s)=1200.
		if len(c.chunks) >= 20 {
			t.Fatalf("expected tiny lines to coalesce into < 20 chunks, got %d", len(c.chunks))
		}
		if c.String() != s || !c.EqualString(s) {
			t.Fatalf("tiny line coalescing round-trip mismatch")
		}
	})

	t.Run("incompressible short-token fallback keeps raw", func(t *testing.T) {
		var b strings.Builder
		for i := range 200 {
			fmt.Fprintf(&b, "%d ", i)
		}
		s := b.String()
		c := CompactWithMin(s, "", 0)
		if c.IsCompacted() {
			t.Fatalf("expected fallback to raw when metadata >= raw length")
		}
		if c.String() != s {
			t.Fatalf("raw fallback mismatch")
		}
	})

	t.Run("tokenizer unit suffix and french decimal and csv", func(t *testing.T) {
		var b strings.Builder
		for i := range 10 {
			fmt.Fprintf(&b, "lat=123ms temp=42,5C pct=99.1%% csv=1,2,3 date=2026/12/29 14:09:11+02:00 uuid=550e8400-e29b-41d4-a716-44665544000%d hex=0xdeadbeef%d\n", i, i)
		}
		s := b.String()
		c := CompactWithMin(s, "", 0)
		if !c.IsCompacted() {
			t.Fatalf("expected compacted output")
		}
		if c.String() != s || !c.EqualString(s) {
			t.Fatalf("round-trip mismatch")
		}
		tpl := c.chunks[0].Value()
		for _, keep := range []string{"ms ", "C ", "% ", "csv=", "date=", "uuid=", "hex="} {
			if !strings.Contains(tpl, keep) {
				t.Fatalf("expected template %q to preserve %q", tpl, keep)
			}
		}
		if strings.Contains(tpl, "1,2,3") {
			t.Fatalf("expected CSV numbers to be tokenized, got %q", tpl)
		}
	})

	t.Run("equalString rejects mismatch", func(t *testing.T) {
		s := makeSyntheticCustomOutput("web-01", 1)
		c := Compact(s, "web-01")
		if c.EqualString(s[:len(s)-1]) {
			t.Fatalf("EqualString accepted shorter string")
		}
		mut := []byte(s)
		mut[len(mut)/2] ^= 0x01
		if c.EqualString(string(mut)) {
			t.Fatalf("EqualString accepted mutated string")
		}
	})
}

func TestCompactTextMutualization500Hosts(t *testing.T) {
	const hosts = 500
	items := make([]CompactText, hosts)
	var rawTotal, privTotal int
	for i := range hosts {
		host := fmt.Sprintf("web-%04d", i)
		out := makeSyntheticCustomOutput(host, i)
		rawTotal += len(out)
		c := Compact(out, host)
		if !c.IsCompacted() {
			t.Fatalf("host %s output was not compacted", host)
		}
		if !c.EqualString(out) || c.String() != out {
			t.Fatalf("host %s round-trip failed", host)
		}
		privTotal += c.PrivateBytes()
		items[i] = c
	}
	ratio := float64(privTotal) / float64(rawTotal)
	t.Logf("500 hosts raw=%d private=%d ratio=%.3f", rawTotal, privTotal, ratio)
	if ratio >= 0.45 {
		t.Fatalf("expected significant private-byte reduction (<0.45), got %.3f", ratio)
	}

	// Concurrent reads under -race.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := id; i < len(items); i += 4 {
				host := fmt.Sprintf("web-%04d", i)
				want := makeSyntheticCustomOutput(host, i)
				if !items[i].EqualString(want) || items[i].String() != want {
					t.Errorf("concurrent mismatch for host %s", host)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestFamilyKeyNormalization(t *testing.T) {
	tests := []struct {
		obj, cmd, desc, want string
	}{
		{"service", "/usr/lib/nagios/plugins/check_http!-H example.com", "HTTP", "cmd:check_http"},
		{"service", `C:\Plugins\CHECK_DISK.EXE!-w 20%`, "Disk", "cmd:check_disk.exe"},
		{"service", "/usr/lib/nagios/plugins/check_nrpe!check_mem", "Memory Usage ", "svc:check_nrpe:memory usage"},
		{"host", "check_by_ssh!check_ping", "PING", "host:check_by_ssh"},
		{"service", "check_ncpa!-t tok", "CPU", "svc:check_ncpa:cpu"},
		{"service", "", "Custom Script", "svc::custom script"},
		{"service", "check_nrpe!foo", strings.Repeat("a", 200), "svc:check_nrpe:" + strings.Repeat("a", 128-len("svc:check_nrpe:"))},
	}
	for _, tc := range tests {
		got := FamilyKey(tc.obj, tc.cmd, tc.desc)
		if got != tc.want {
			t.Errorf("FamilyKey(%q, %q, %q) = %q, want %q", tc.obj, tc.cmd, tc.desc, got, tc.want)
		}
		if len(got) > 128 {
			t.Errorf("FamilyKey exceeded 128 bytes: %d", len(got))
		}
	}
}

func TestTrainDictionaryAndCodec(t *testing.T) {
	t.Run("trained zstd dict beats standalone on 30KiB outputs", func(t *testing.T) {
		samples := make([][]byte, 24)
		for i := range samples {
			samples[i] = []byte(makeSyntheticCustomOutput(fmt.Sprintf("app-%03d", i), i))
		}
		fk := FamilyKey("service", "check_custom_drift", "Drift")
		d, err := TrainDictionary(fk, samples)
		if err != nil {
			t.Fatalf("TrainDictionary failed: %v", err)
		}
		if d.ID < minDictID || d.ID > maxDictID {
			t.Fatalf("dict ID %d out of RFC 8878 range", d.ID)
		}
		if d.FamilyKey != fk || len(d.Bytes) == 0 || d.ContentSHA256 == "" {
			t.Fatalf("unexpected dictionary metadata: %+v", d)
		}
		t.Logf("trained dict kind=%s id=%d bytes=%d samples=%d", d.Kind, d.ID, len(d.Bytes), d.SampleCount)

		codec, err := NewCodec(CodecOptions{})
		if err != nil {
			t.Fatalf("NewCodec failed: %v", err)
		}
		defer codec.Close()

		testPayload := makeSyntheticCustomOutput("app-999", 999)
		_, standaloneBlob, ok := codec.Encode(fk, testPayload)
		if !ok {
			t.Fatalf("standalone encode failed")
		}

		if err := codec.RegisterDictionary(d); err != nil {
			t.Fatalf("RegisterDictionary failed: %v", err)
		}
		if got := codec.ActiveDictID(fk); got != d.ID {
			t.Fatalf("ActiveDictID = %d, want %d", got, d.ID)
		}
		dictID, dictBlob, ok := codec.Encode(fk, testPayload)
		if !ok || dictID != d.ID {
			t.Fatalf("dict encode failed: ok=%v dictID=%d want=%d", ok, dictID, d.ID)
		}
		t.Logf("payload=%d standalone=%d dict=%d (%.1f%% smaller)",
			len(testPayload), len(standaloneBlob), len(dictBlob),
			100*(1-float64(len(dictBlob))/float64(len(standaloneBlob))))
		if len(dictBlob) >= len(standaloneBlob) {
			t.Fatalf("expected dict blob (%d) < standalone (%d)", len(dictBlob), len(standaloneBlob))
		}

		got, err := codec.Decode(context.Background(), dictID, dictBlob)
		if err != nil {
			t.Fatalf("Decode with dict failed: %v", err)
		}
		if got != testPayload {
			t.Fatalf("Decode mismatch")
		}
	})

	t.Run("raw baseline dict on 100KiB outputs", func(t *testing.T) {
		samples := make([][]byte, 8)
		for i := range samples {
			samples[i] = []byte(makeLarge100KiBOutput(i))
		}
		fk := FamilyKey("service", "check_repl_large", "Repl")
		d, err := TrainDictionary(fk, samples)
		if err != nil {
			t.Fatalf("TrainDictionary(100KiB) failed: %v", err)
		}
		if d.Kind != DictKindRaw {
			t.Fatalf("expected raw baseline dict for >64KiB median sample, got %q", d.Kind)
		}

		codec, err := NewCodec(CodecOptions{})
		if err != nil {
			t.Fatalf("NewCodec failed: %v", err)
		}
		defer codec.Close()

		testPayload := makeLarge100KiBOutput(42)
		_, standaloneBlob, ok := codec.Encode(fk, testPayload)
		if !ok {
			t.Fatalf("standalone encode failed")
		}
		if err := codec.RegisterDictionary(d); err != nil {
			t.Fatalf("RegisterDictionary failed: %v", err)
		}
		dictID, dictBlob, ok := codec.Encode(fk, testPayload)
		if !ok || dictID != d.ID {
			t.Fatalf("dict encode failed: ok=%v dictID=%d", ok, dictID)
		}
		t.Logf("100KiB payload=%d standalone=%d raw-dict=%d", len(testPayload), len(standaloneBlob), len(dictBlob))
		if len(dictBlob) >= len(standaloneBlob) {
			t.Fatalf("expected raw dict (%d) < standalone (%d)", len(dictBlob), len(standaloneBlob))
		}
		decoded, err := codec.Decode(context.Background(), dictID, dictBlob)
		if err != nil || decoded != testPayload {
			t.Fatalf("raw dict decode failed: err=%v eq=%v", err, decoded == testPayload)
		}
	})

	t.Run("explicit BuildZstdDict integrates with WithEncoderDict and WithDecoderDicts", func(t *testing.T) {
		samples := make([][]byte, 20)
		for i := range samples {
			var b strings.Builder
			// Each sample contains a distinct overlapping slice of lines so a trained zstd dict
			// aggregates shared vocabulary across samples rather than copying one sample verbatim.
			for j := range 24 {
				idx := (i*7 + j*3) % 48
				comp := customCheckComponents[idx%len(customCheckComponents)]
				desc := customCheckDescriptions[idx%len(customCheckDescriptions)]
				fmt.Fprintf(&b, "idx=%02d comp=%s host=node-%03d state=ok desc=%q lat=%.2fms\n",
					idx, comp, i, desc, float64((i+idx)%100)*0.25)
			}
			samples[i] = []byte(b.String())
		}
		fk := FamilyKey("service", "check_zstd_explicit", "Explicit")
		dictID := DeterministicDictID(fk, sha256Samples(samples))
		zBytes, err := dict.BuildZstdDict(samples, dict.Options{
			HashBytes:   6,
			MaxDictSize: DefaultMaxDictBytes,
			ZstdLevel:   zstd.SpeedDefault,
			ZstdDictID:  uint32(dictID),
		})
		if err != nil {
			t.Fatalf("dict.BuildZstdDict failed: %v", err)
		}
		if len(zBytes) == 0 {
			t.Fatalf("dict.BuildZstdDict returned empty bytes")
		}
		d := Dictionary{
			ID:          dictID,
			FamilyKey:   fk,
			Kind:        DictKindZstd,
			Bytes:       zBytes,
			SampleCount: len(samples),
		}

		codec, err := NewCodec(CodecOptions{})
		if err != nil {
			t.Fatalf("NewCodec failed: %v", err)
		}
		defer codec.Close()

		testPayload := string(samples[0])
		_, standaloneBlob, ok := codec.Encode(fk, testPayload)
		if !ok {
			t.Fatalf("standalone encode failed")
		}
		if err := codec.RegisterDictionary(d); err != nil {
			t.Fatalf("RegisterDictionary(zstd) failed: %v", err)
		}
		gotID, zBlob, ok := codec.Encode(fk, testPayload)
		if !ok || gotID != dictID {
			t.Fatalf("zstd dict encode failed: ok=%v gotID=%d want=%d", ok, gotID, dictID)
		}
		t.Logf("explicit BuildZstdDict bytes=%d payload=%d standalone=%d zstd-dict=%d",
			len(zBytes), len(testPayload), len(standaloneBlob), len(zBlob))
		if len(zBlob) >= len(standaloneBlob) {
			t.Fatalf("expected zstd dict (%d) < standalone (%d)", len(zBlob), len(standaloneBlob))
		}
		decoded, err := codec.Decode(context.Background(), gotID, zBlob)
		if err != nil || decoded != testPayload {
			t.Fatalf("zstd dict decode failed: err=%v eq=%v", err, decoded == testPayload)
		}
	})

	t.Run("incompressible random data returns ok=false and fails training", func(t *testing.T) {
		samples := make([][]byte, 8)
		for i := range samples {
			buf := make([]byte, 4096)
			if _, err := rand.Read(buf); err != nil {
				t.Fatalf("rand.Read: %v", err)
			}
			samples[i] = buf
		}
		if _, err := TrainDictionary("cmd:random", samples); !errors.Is(err, ErrDictNoImprovement) {
			t.Fatalf("expected ErrDictNoImprovement, got %v", err)
		}

		codec, err := NewCodec(CodecOptions{})
		if err != nil {
			t.Fatalf("NewCodec failed: %v", err)
		}
		defer codec.Close()
		if _, _, ok := codec.Encode("cmd:random", string(samples[0])); ok {
			t.Fatalf("expected Encode to return ok=false for incompressible data")
		}
		if _, _, ok := codec.Encode("cmd:short", strings.Repeat("a", MinCompressBytes-1)); ok {
			t.Fatalf("expected Encode to return ok=false below MinCompressBytes")
		}
	})
}

func TestCodecLazyLoaderSingleflightAndLRU(t *testing.T) {
	samples := make([][]byte, 12)
	for i := range samples {
		samples[i] = []byte(makeSyntheticCustomOutput(fmt.Sprintf("sf-%02d", i), i))
	}
	d1, err := TrainDictionary("cmd:sf1", samples)
	if err != nil {
		t.Fatalf("TrainDictionary d1: %v", err)
	}
	d2, err := TrainDictionary("cmd:sf2", samples)
	if err != nil {
		t.Fatalf("TrainDictionary d2: %v", err)
	}
	d3, err := TrainDictionary("cmd:sf3", samples)
	if err != nil {
		t.Fatalf("TrainDictionary d3: %v", err)
	}

	// Produce valid blob for d1 using a writer codec.
	writer, err := NewCodec(CodecOptions{})
	if err != nil {
		t.Fatalf("NewCodec writer: %v", err)
	}
	defer writer.Close()
	if err := writer.RegisterDictionary(d1); err != nil {
		t.Fatalf("RegisterDictionary d1: %v", err)
	}
	payload := makeSyntheticCustomOutput("sf-target", 7)
	dictID, blob, ok := writer.Encode("cmd:sf1", payload)
	if !ok || dictID != d1.ID {
		t.Fatalf("encode d1 failed")
	}

	// Reader codec with MaxCachedDicts=2 and singleflight loader.
	reader, err := NewCodec(CodecOptions{MaxCachedDicts: 2})
	if err != nil {
		t.Fatalf("NewCodec reader: %v", err)
	}
	defer reader.Close()

	var loadCalls atomic.Int32
	gate := make(chan struct{})
	reader.SetLoader(func(ctx context.Context, id int32) (*Dictionary, error) {
		loadCalls.Add(1)
		<-gate
		if id == d1.ID {
			cp := d1
			return &cp, nil
		}
		return nil, nil
	})

	// Launch 8 concurrent Decode calls on cold cache -> singleflight must invoke loader once.
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Go(func() {
			got, err := reader.Decode(context.Background(), d1.ID, blob)
			if err != nil {
				errs <- err
				return
			}
			if got != payload {
				errs <- errors.New("decoded payload mismatch")
			}
		})
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent decode error: %v", err)
	}
	if got := loadCalls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight loader call, got %d", got)
	}

	// Register d2 and d3 to evict d1 (MaxCachedDicts=2).
	if err := reader.RegisterDictionary(d2); err != nil {
		t.Fatalf("RegisterDictionary d2: %v", err)
	}
	if err := reader.RegisterDictionary(d3); err != nil {
		t.Fatalf("RegisterDictionary d3: %v", err)
	}
	cached := reader.ListDictionaries()
	if len(cached) != 2 {
		t.Fatalf("expected 2 cached dicts after LRU eviction, got %d", len(cached))
	}
	for _, cd := range cached {
		if cd.ID == d1.ID {
			t.Fatalf("expected d1 to be evicted from LRU cache")
		}
	}

	// Decoding with evicted d1 reloads via loader.
	got, err := reader.Decode(context.Background(), d1.ID, blob)
	if err != nil || got != payload {
		t.Fatalf("reload decode failed: err=%v eq=%v", err, got == payload)
	}
	if got := loadCalls.Load(); got != 2 {
		t.Fatalf("expected loader call count 2 after eviction reload, got %d", got)
	}

	// Missing dictionary returns clear ErrUnknownDictionary.
	if _, err := reader.Decode(context.Background(), 999999, blob); !errors.Is(err, zstd.ErrUnknownDictionary) {
		t.Fatalf("expected ErrUnknownDictionary for missing dict, got %v", err)
	}
}

func TestCodecDecompressionBombLimit(t *testing.T) {
	codec, err := NewCodec(CodecOptions{})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	zeros := make([]byte, MaxDecompressedBytes+64*1024)

	t.Run("default streaming bomb rejected", func(t *testing.T) {
		var buf bytes.Buffer
		enc, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if err != nil {
			t.Fatalf("zstd.NewWriter: %v", err)
		}
		if _, err := enc.Write(zeros); err != nil {
			t.Fatalf("enc.Write: %v", err)
		}
		if err := enc.Close(); err != nil {
			t.Fatalf("enc.Close: %v", err)
		}
		t.Logf("default bomb raw=%d compressed=%d", len(zeros), buf.Len())

		if _, err := codec.Decode(context.Background(), 0, buf.Bytes()); !errors.Is(err, zstd.ErrDecoderSizeExceeded) && !errors.Is(err, zstd.ErrWindowSizeExceeded) {
			t.Fatalf("expected size/window limit error for bomb payload, got %v", err)
		}
	})

	t.Run("small-window streaming bomb hits ErrDecoderSizeExceeded", func(t *testing.T) {
		var buf bytes.Buffer
		enc, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithWindowSize(64<<10))
		if err != nil {
			t.Fatalf("zstd.NewWriter: %v", err)
		}
		if _, err := enc.Write(zeros); err != nil {
			t.Fatalf("enc.Write: %v", err)
		}
		if err := enc.Close(); err != nil {
			t.Fatalf("enc.Close: %v", err)
		}
		t.Logf("small-window bomb raw=%d compressed=%d", len(zeros), buf.Len())

		if _, err := codec.Decode(context.Background(), 0, buf.Bytes()); !errors.Is(err, zstd.ErrDecoderSizeExceeded) {
			t.Fatalf("expected ErrDecoderSizeExceeded for small-window bomb, got %v", err)
		}
	})
}

func TestCodecRecordSampleCooldownAndBounds(t *testing.T) {
	fk := "cmd:sampletest"
	codec, err := NewCodec(CodecOptions{
		TrainMinSamples:      3,
		MaxSampleBufferBytes: 3600,
		RetrainCooldown:      60 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	s1 := strings.Repeat("A", 1200)
	s2 := strings.Repeat("B", 1200)
	s3 := strings.Repeat("C", 1200)
	s4 := strings.Repeat("D", 1500)

	// Duplicate sample must not trigger count increment.
	if _, train := codec.RecordSample(fk, s1); train {
		t.Fatalf("unexpected train on 1st sample")
	}
	if _, train := codec.RecordSample(fk, s1); train {
		t.Fatalf("unexpected train on duplicate sample")
	}
	if _, train := codec.RecordSample(fk, s2); train {
		t.Fatalf("unexpected train on 2nd sample")
	}
	// Global buffer limit (3600) rejects a 1500-byte sample on another family (2400+1500 > 3600).
	if _, train := codec.RecordSample("cmd:other", s4); train {
		t.Fatalf("unexpected train on bounded buffer overflow")
	}
	// 1200-byte sample still fits exactly (2400+1200 == 3600) and triggers training.
	samples, train := codec.RecordSample(fk, s3)
	if !train || len(samples) != 3 {
		t.Fatalf("expected train=true with 3 samples, got train=%v len=%d", train, len(samples))
	}

	// While in-flight, RecordSample must skip.
	if _, train := codec.RecordSample(fk, s4); train {
		t.Fatalf("unexpected train while in-flight")
	}

	// Mark failed -> cooldown blocks immediate retry.
	codec.MarkTrainingDone(fk, false)
	if _, train := codec.RecordSample(fk, s1); train {
		t.Fatalf("unexpected train during cooldown")
	}
	time.Sleep(80 * time.Millisecond)

	// After cooldown expires, samples can be collected again.
	codec.RecordSample(fk, s1)
	codec.RecordSample(fk, s2)
	if got, train := codec.RecordSample(fk, s3); !train || len(got) != 3 {
		t.Fatalf("expected retraining after cooldown, got train=%v len=%d", train, len(got))
	}
	codec.MarkTrainingDone(fk, true)
}

func TestCodecConcurrentCloseAndEncodeDecode(t *testing.T) {
	samples := make([][]byte, 8)
	for i := range samples {
		samples[i] = []byte(makeSyntheticCustomOutput(fmt.Sprintf("race-%02d", i), i))
	}
	d, err := TrainDictionary("cmd:race", samples)
	if err != nil {
		t.Fatalf("TrainDictionary: %v", err)
	}
	codec, err := NewCodec(CodecOptions{})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	if err := codec.RegisterDictionary(d); err != nil {
		t.Fatalf("RegisterDictionary: %v", err)
	}
	payload := makeSyntheticCustomOutput("race-target", 5)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				id, blob, ok := codec.Encode("cmd:race", payload)
				if !ok {
					return
				}
				got, err := codec.Decode(context.Background(), id, blob)
				if err != nil {
					return
				}
				if got != payload {
					t.Errorf("concurrent decode mismatch")
				}
			}
		})
	}
	time.Sleep(5 * time.Millisecond)
	codec.Close()
	codec.Close() // Idempotent.
	wg.Wait()
}

func TestCodecEncoderMemoryBounded(t *testing.T) {
	codec, err := NewCodec(CodecOptions{MaxCachedDicts: 64})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	// 1. Oversized payloads > MaxDecompressedBytes must be rejected.
	oversized := strings.Repeat("A", MaxDecompressedBytes+1)
	if _, _, ok := codec.Encode("cmd:big", oversized); ok {
		t.Fatal("expected Encode to reject payload > MaxDecompressedBytes")
	}

	// 2. Output slices are cloned independently of pooled scratch buffers (>= 8 KiB).
	sample := makeSyntheticCustomOutput("clip-01", 1)
	_, blob, ok := codec.Encode("cmd:clip", sample)
	if !ok {
		t.Fatal("expected standalone Encode success")
	}
	// bytes.Clone rounds up to Go's malloc size class (e.g. 4913 -> 5376), never retaining the pooled scratch buffer.
	if maxCap := len(blob) + len(blob)/4 + 64; cap(blob) > maxCap {
		t.Fatalf("expected cloned standalone blob not to retain scratch buffer: cap=%d len=%d maxCap=%d", cap(blob), len(blob), maxCap)
	}

	// 3. Caching 64 dictionaries encodes clipped blobs and keeps encoder pool bounded.
	for i := range 64 {
		fk := fmt.Sprintf("cmd:bounded_%02d", i)
		raw := []byte(makeSyntheticCustomOutput(fmt.Sprintf("bnd-%02d", i), i))
		d := Dictionary{
			ID:            DeterministicDictID(fk, raw),
			FamilyKey:     fk,
			Kind:          DictKindRaw,
			ContentSHA256: SHA256Hex(string(raw)),
			Bytes:         raw,
			SampleCount:   8,
		}
		if err := codec.RegisterDictionary(d); err != nil {
			t.Fatalf("RegisterDictionary %d: %v", i, err)
		}
		id, dBlob, ok := codec.Encode(fk, string(raw))
		if !ok || id != d.ID {
			t.Fatalf("Encode %d failed: ok=%v id=%d want=%d", i, ok, id, d.ID)
		}
		if maxCap := len(dBlob) + len(dBlob)/4 + 64; cap(dBlob) > maxCap {
			t.Fatalf("expected cloned dict blob not to retain scratch buffer for dict %d: cap=%d len=%d maxCap=%d", i, cap(dBlob), len(dBlob), maxCap)
		}
	}
	stats := codec.Stats()
	if stats.DictCount != 64 || stats.EncodeDictHits != 64 {
		t.Fatalf("unexpected codec stats: %+v", stats)
	}
}

func TestTrainDictionaryRedactsSecrets(t *testing.T) {
	secrets := []string{
		"SuperSecretPassword123!",
		"eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signaturepart123456",
		"AKIAIOSFODNN7EXAMPLE",
		"ghp_1234567890abcdefghijklmnopqrstuvwx",
		"userpass987654",
		"bearer-secret-token-xyz",
		"MIIEowIBAAKCAQEAsecretkeymaterial",
	}
	samples := make([][]byte, 20)
	for i := range samples {
		var b strings.Builder
		b.WriteString(makeSyntheticCustomOutput(fmt.Sprintf("sec-%02d", i), i))
		fmt.Fprintf(&b, "\npassword=%s\n", secrets[0])
		fmt.Fprintf(&b, "Authorization: Bearer %s\n", secrets[5])
		fmt.Fprintf(&b, "dsn=postgres://appuser:%s@db.internal:5432/prod\n", secrets[4])
		fmt.Fprintf(&b, "jwt=%s\n", secrets[1])
		fmt.Fprintf(&b, "aws_key=%s\n", secrets[2])
		fmt.Fprintf(&b, "gh_token=%s\n", secrets[3])
		fmt.Fprintf(&b, "-----BEGIN RSA PRIVATE KEY-----\n%s\n-----END RSA PRIVATE KEY-----\n", secrets[6])
		samples[i] = []byte(b.String())
	}

	fk := FamilyKey("service", "check_secrets", "Secrets")
	d, err := TrainDictionary(fk, samples)
	if err != nil {
		t.Fatalf("TrainDictionary: %v", err)
	}
	rawDictStr := string(d.Bytes)
	for _, sec := range secrets {
		if strings.Contains(rawDictStr, sec) {
			t.Fatalf("trained dictionary (%s) leaked secret %q", d.Kind, sec)
		}
	}
}

func TestFamilyKeyRealmIsolationAndEdgeCases(t *testing.T) {
	tests := []struct {
		realm, obj, cmd, desc, want string
	}{
		{"", "service", "/usr/lib/nagios/plugins/check_http -H web", "HTTP", "cmd:check_http"},
		{"All", "service", "/usr/lib/nagios/plugins/check_http -H web", "HTTP", "cmd:check_http"},
		{"all", "host", "check_ping!100,20%", "PING", "cmd:check_ping"},
		{"EU-West", "service", "check_http!-H web", "HTTP", "r:eu-west:cmd:check_http"},
		{"US", "host", "check_nrpe!check_load", "LOAD", "r:us:host:check_nrpe"},
		{"EU", "service", "python3 /opt/checks/app.py --flag", "App Health", "r:eu:svc:python3:app health"},
		{"", "service", "sudo /usr/bin/env bash /opt/checks/run.sh", "Disk Check", "svc:sudo:disk check"},
	}
	for _, tc := range tests {
		got := FamilyKeyForRealm(tc.realm, tc.obj, tc.cmd, tc.desc)
		if got != tc.want {
			t.Errorf("FamilyKeyForRealm(%q, %q, %q, %q) = %q, want %q", tc.realm, tc.obj, tc.cmd, tc.desc, got, tc.want)
		}
	}

	// Ensure 128-byte truncation never splits a multi-byte UTF-8 rune.
	longUTF8Desc := strings.Repeat("é", 120)
	fk := FamilyKeyForRealm("eu", "service", "check_nrpe!x", longUTF8Desc)
	if len(fk) > maxFamilyKeyBytes {
		t.Fatalf("FamilyKeyForRealm exceeded %d bytes: %d", maxFamilyKeyBytes, len(fk))
	}
	if !strings.HasPrefix(fk, "r:eu:svc:check_nrpe:") {
		t.Fatalf("unexpected prefix: %q", fk)
	}
	for i := 0; i < len(fk); {
		r, sz := []rune(fk[i:])[0], len(string([]rune(fk[i:])[0]))
		if r == '\uFFFD' || sz == 0 {
			t.Fatalf("invalid UTF-8 after truncation in %q", fk)
		}
		i += sz
	}
}

func TestCodecLoadDictContextCancellationNoPoison(t *testing.T) {
	raw := []byte(makeSyntheticCustomOutput("sf-01", 1))
	dictID := DeterministicDictID("cmd:sf", raw)
	expectedDict := Dictionary{
		ID:            dictID,
		FamilyKey:     "cmd:sf",
		Kind:          DictKindRaw,
		ContentSHA256: SHA256Hex(string(raw)),
		Bytes:         raw,
		SampleCount:   8,
	}

	encCodec, err := NewCodec(CodecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer encCodec.Close()
	if err := encCodec.RegisterDictionary(expectedDict); err != nil {
		t.Fatal(err)
	}
	_, blob, ok := encCodec.Encode("cmd:sf", string(raw))
	if !ok {
		t.Fatal("encode failed")
	}

	decCodec, err := NewCodec(CodecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer decCodec.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	var loads atomic.Int32
	decCodec.SetLoader(func(ctx context.Context, id int32) (*Dictionary, error) {
		if loads.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			cp := expectedDict
			return &cp, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	ctx1, cancel1 := context.WithCancel(context.Background())
	err1Ch := make(chan error, 1)
	go func() {
		_, err := decCodec.Decode(ctx1, dictID, blob)
		err1Ch <- err
	}()
	<-started

	err2Ch := make(chan error, 1)
	val2Ch := make(chan string, 1)
	go func() {
		got, err := decCodec.Decode(context.Background(), dictID, blob)
		val2Ch <- got
		err2Ch <- err
	}()

	// Cancel the first caller while loader is in flight; sibling MUST still succeed.
	cancel1()
	if err := <-err1Ch; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected caller 1 context.Canceled, got %v", err)
	}
	close(release)
	if err := <-err2Ch; err != nil {
		t.Fatalf("expected caller 2 to succeed despite caller 1 cancellation, got %v", err)
	}
	if got := <-val2Ch; got != string(raw) {
		t.Fatalf("caller 2 decoded mismatch")
	}
	if loads.Load() != 1 {
		t.Fatalf("expected singleflight loader call count 1, got %d", loads.Load())
	}
}

func TestCodecDriftDetectionAndBackoff(t *testing.T) {
	fk := FamilyKey("service", "check_drift_probe", "Drift")
	samples := make([][]byte, 20)
	for i := range samples {
		samples[i] = []byte(makeSyntheticCustomOutput(fmt.Sprintf("drift-%02d", i), i))
	}
	d, err := TrainDictionary(fk, samples)
	if err != nil {
		t.Fatalf("TrainDictionary: %v", err)
	}

	codec, err := NewCodec(CodecOptions{
		TrainMinSamples: 2,
		RetrainCooldown: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer codec.Close()
	if err := codec.RegisterDictionary(d); err != nil {
		t.Fatal(err)
	}
	if codec.NeedsSample(fk) {
		t.Fatal("freshly registered dict should not need samples")
	}

	// Encode completely unrelated repeating data: dict offers no >=5% win over standalone,
	// so after driftFailThreshold probes (driftProbeInterval * driftFailThreshold encodes)
	// NeedsSample flips back to true.
	drifted := strings.Repeat("ZZZZ-UNRELATED-DRIFT-LINE-9876543210\n", 80)
	for range driftProbeInterval * driftFailThreshold {
		codec.Encode(fk, drifted)
	}
	if !codec.NeedsSample(fk) {
		t.Fatal("expected NeedsSample=true after consecutive drift probe failures")
	}

	// Verify exponential backoff grows on repeated MarkTrainingDone(false).
	codec.MarkTrainingDone(fk, false)
	codec.mu.Lock()
	c1 := time.Until(codec.samples[fk].cooldownUntil)
	codec.mu.Unlock()
	codec.MarkTrainingDone(fk, false)
	codec.mu.Lock()
	c2 := time.Until(codec.samples[fk].cooldownUntil)
	codec.mu.Unlock()
	if c2 <= c1 {
		t.Fatalf("expected exponential backoff cooldown growth: first=%v second=%v", c1, c2)
	}
}

func TestTokenizerEdgeCases(t *testing.T) {
	cases := []struct {
		name  string
		input string
		host  string
	}{
		{
			name:  "bytes suffix and scientific notation not swallowed as hex",
			input: strings.Repeat("size=12345678B delta=1234567e-3 steady_state=ok ", 25),
			host:  "srv-01",
		},
		{
			name:  "CSV and JSON arrays preserve punctuation",
			input: strings.Repeat("csv=1,2,3 json=[10,20] fr=42,5ms ", 25),
			host:  "srv-01",
		},
		{
			name:  "IPv6 and MAC addresses",
			input: strings.Repeat("peer=fe80::1ff:fe23:4567:890a mac=aa:bb:cc:dd:ee:ff ok ", 25),
			host:  "srv-01",
		},
		{
			name:  "generic hostHint ignored without corrupting output",
			input: strings.Repeat("status=ok app=ok host=ok state=ok ", 30),
			host:  "ok",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Compact(tc.input, tc.host)
			if got := c.String(); got != tc.input || !c.EqualString(tc.input) {
				t.Fatalf("round-trip mismatch for %s", tc.name)
			}
			if tc.name == "bytes suffix and scientific notation not swallowed as hex" {
				tpl := strings.Join(func() []string {
					out := make([]string, len(c.chunks))
					for i, ch := range c.chunks {
						out[i] = ch.Value()
					}
					return out
				}(), "|")
				if !strings.Contains(tpl, "B ") || !strings.Contains(tpl, "delta=") {
					t.Fatalf("expected unit B and label preserved, got template %q", tpl)
				}
			}
			if tc.name == "CSV and JSON arrays preserve punctuation" {
				tpl := c.chunks[0].Value()
				if !strings.Contains(tpl, "csv=") || !strings.Contains(tpl, "[") || !strings.Contains(tpl, "]") || !strings.Contains(tpl, ",") {
					t.Fatalf("expected CSV/JSON punctuation preserved, got template %q", tpl)
				}
			}
		})
	}
}

func TestReconcileDictionariesPinnedKeptForDecode(t *testing.T) {
	fk := FamilyKey("service", "check_pin", "Pin")
	raw1 := []byte(makeSyntheticCustomOutput("pin-v1", 1))
	raw2 := []byte(makeSyntheticCustomOutput("pin-v2", 2))
	t1 := time.Now().UTC().Add(-time.Hour)
	t2 := time.Now().UTC()
	d1 := Dictionary{ID: DeterministicDictID(fk, raw1), FamilyKey: fk, Kind: DictKindRaw, ContentSHA256: SHA256Hex(string(raw1)), Bytes: raw1, CreatedAt: t1, LastUsedAt: t1}
	d2 := Dictionary{ID: DeterministicDictID(fk, raw2), FamilyKey: fk, Kind: DictKindRaw, ContentSHA256: SHA256Hex(string(raw2)), Bytes: raw2, CreatedAt: t2, LastUsedAt: t2}

	codec, err := NewCodec(CodecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer codec.Close()
	if err := codec.RegisterDictionary(d1); err != nil {
		t.Fatal(err)
	}
	encID, blob1, ok := codec.Encode(fk, string(raw1))
	if !ok || encID != d1.ID {
		t.Fatalf("encode with d1 failed: ok=%v id=%d", ok, encID)
	}

	// Reconcile active_only with d2 while d1 is pinned by live blobs:
	// ActiveDictID switches to d2, yet d1 remains cached & decodable.
	codec.ReconcileDictionaries([]Dictionary{d2}, map[int32]struct{}{d1.ID: {}})
	if got := codec.ActiveDictID(fk); got != d2.ID {
		t.Fatalf("expected ActiveDictID=%d, got %d", d2.ID, got)
	}
	if !codec.HasDict(d1.ID) {
		t.Fatal("expected pinned dict d1 to remain cached for decoding")
	}
	dec1, err := codec.Decode(context.Background(), d1.ID, blob1)
	if err != nil || dec1 != string(raw1) {
		t.Fatalf("decode with pinned d1 failed: err=%v", err)
	}

	// Reconcile with empty desired and no pins: clears ActiveDictID and evicts d1 & d2.
	codec.ReconcileDictionaries(nil, nil)
	if got := codec.ActiveDictID(fk); got != 0 {
		t.Fatalf("expected ActiveDictID=0 after empty reconcile, got %d", got)
	}
	if codec.HasDict(d1.ID) || codec.HasDict(d2.ID) {
		t.Fatal("expected unpinned dicts evicted after empty reconcile")
	}
}

func TestCodecBoundedEncoderLRU(t *testing.T) {
	codec, err := NewCodec(CodecOptions{
		MaxCachedDicts:    16,
		MaxCachedEncoders: 4,
	})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	const dictCount = 12
	fks := make([]string, dictCount)
	payloads := make([]string, dictCount)
	dictIDs := make([]int32, dictCount)
	for i := range dictCount {
		fk := fmt.Sprintf("cmd:enclru_%02d", i)
		payload := makeSyntheticCustomOutput(fmt.Sprintf("enclru-%02d", i), i)
		raw := []byte(payload)
		d := Dictionary{
			ID:            DeterministicDictID(fk, raw),
			FamilyKey:     fk,
			Kind:          DictKindRaw,
			ContentSHA256: SHA256Hex(payload),
			Bytes:         raw,
			SampleCount:   8,
		}
		if err := codec.RegisterDictionary(d); err != nil {
			t.Fatalf("RegisterDictionary %d: %v", i, err)
		}
		fks[i] = fk
		payloads[i] = payload
		dictIDs[i] = d.ID
	}

	// Encoders are lazily allocated on first Encode.
	if got := codec.activeEncoderCount(); got != 0 {
		t.Fatalf("expected 0 active encoders before Encode, got %d", got)
	}

	ctx := context.Background()
	for i := range dictCount {
		id, blob, ok := codec.Encode(fks[i], payloads[i])
		if !ok || id != dictIDs[i] {
			t.Fatalf("Encode %d failed: ok=%v id=%d want=%d", i, ok, id, dictIDs[i])
		}
		if got := codec.activeEncoderCount(); got > 4 {
			t.Fatalf("active encoders exceeded MaxCachedEncoders=4 at step %d: got %d", i, got)
		}
		dec, err := codec.Decode(ctx, id, blob)
		if err != nil || dec != payloads[i] {
			t.Fatalf("Decode %d failed: err=%v eq=%v", i, err, dec == payloads[i])
		}
	}
	if got := codec.activeEncoderCount(); got != 4 {
		t.Fatalf("expected exactly 4 active encoders after 12 encodes, got %d", got)
	}
	if stats := codec.Stats(); stats.DictCount != dictCount {
		t.Fatalf("expected all %d dicts still cached for decode, got %d", dictCount, stats.DictCount)
	}

	// Concurrent encodes across all 12 dicts under -race must keep active encoders <= 4 and decode cleanly.
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 24 {
				i := (worker + iter) % dictCount
				id, blob, ok := codec.Encode(fks[i], payloads[i])
				if !ok || id != dictIDs[i] {
					errCh <- fmt.Errorf("worker %d iter %d encode failed: ok=%v id=%d", worker, iter, ok, id)
					return
				}
				dec, err := codec.Decode(ctx, id, blob)
				if err != nil {
					errCh <- fmt.Errorf("worker %d iter %d decode failed: %w", worker, iter, err)
					return
				}
				if dec != payloads[i] {
					errCh <- fmt.Errorf("worker %d iter %d decode payload mismatch", worker, iter)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := codec.activeEncoderCount(); got > 4 {
		t.Fatalf("active encoders exceeded cap after concurrent load: got %d", got)
	}
}

func TestCodecSamplesEvictionAndNoStarvation(t *testing.T) {
	t.Run("samples map bounded by MaxFamilies and lazy seen on failure", func(t *testing.T) {
		codec, err := NewCodec(CodecOptions{
			MaxCachedDicts:  4,
			MaxFamilies:     10, // must clamp to MaxCachedDicts=4
			TrainMinSamples: 3,
			RetrainCooldown: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewCodec: %v", err)
		}
		defer codec.Close()

		if codec.opts.MaxFamilies != 4 {
			t.Fatalf("expected MaxFamilies clamped to MaxCachedDicts=4, got %d", codec.opts.MaxFamilies)
		}

		for i := range 10 {
			fk := fmt.Sprintf("cmd:cap_fam_%02d", i)
			sample := strings.Repeat(fmt.Sprintf("X%02d", i), 500)
			codec.RecordSample(fk, sample)
			codec.mu.RLock()
			n := len(codec.samples)
			codec.mu.RUnlock()
			if n > 4 {
				t.Fatalf("len(samples)=%d exceeded MaxFamilies=4 at step %d", n, i)
			}
		}

		// MarkTrainingDone(false) must not eagerly allocate st.seen.
		codec.MarkTrainingDone("cmd:lazy_fail", false)
		codec.mu.RLock()
		st := codec.samples["cmd:lazy_fail"]
		seenIsNil := st != nil && st.seen == nil
		sampleCount := len(codec.samples)
		codec.mu.RUnlock()
		if !seenIsNil {
			t.Fatalf("expected MarkTrainingDone(false) to leave st.seen nil, got %+v", st)
		}
		if sampleCount > 4 {
			t.Fatalf("len(samples)=%d exceeded MaxFamilies=4 after MarkTrainingDone", sampleCount)
		}
	})

	t.Run("stale partial reservoirs evicted without permanent starvation", func(t *testing.T) {
		codec, err := NewCodec(CodecOptions{
			TrainMinSamples:      3,
			MaxSampleBufferBytes: 3600,
			RetrainCooldown:      25 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewCodec: %v", err)
		}
		defer codec.Close()

		// Fill the entire 3600-byte sample buffer with 3 partial reservoirs (1200 B each).
		for i := range 3 {
			fk := fmt.Sprintf("cmd:stale_%d", i)
			s := strings.Repeat(string(rune('A'+i)), 1200)
			if _, train := codec.RecordSample(fk, s); train {
				t.Fatalf("unexpected train on 1st sample for %s", fk)
			}
		}
		codec.mu.RLock()
		bufBytes := codec.sampleBufferBytes
		codec.mu.RUnlock()
		if bufBytes != 3600 {
			t.Fatalf("expected sampleBufferBytes=3600, got %d", bufBytes)
		}

		// Wait past stale threshold so partial reservoirs become evictable.
		time.Sleep(40 * time.Millisecond)

		if !codec.NeedsSample("cmd:fresh") {
			t.Fatal("expected NeedsSample=true once partial reservoirs are stale (no permanent starvation)")
		}
		s1 := strings.Repeat("W", 1200)
		s2 := strings.Repeat("X", 1200)
		s3 := strings.Repeat("Y", 1200)
		if _, train := codec.RecordSample("cmd:fresh", s1); train {
			t.Fatal("unexpected train on 1st fresh sample")
		}
		if _, train := codec.RecordSample("cmd:fresh", s2); train {
			t.Fatal("unexpected train on 2nd fresh sample")
		}
		got, train := codec.RecordSample("cmd:fresh", s3)
		if !train || len(got) != 3 {
			t.Fatalf("expected cmd:fresh to collect 3 samples and train after evicting stale reservoirs, got train=%v len=%d", train, len(got))
		}
		codec.MarkTrainingDone("cmd:fresh", true)
	})
}

func TestCodecFamilyRetrainCleanupOnEviction(t *testing.T) {
	codec, err := NewCodec(CodecOptions{
		MaxCachedDicts:  3,
		RetrainCooldown: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	makeDict := func(fk string, idx int) Dictionary {
		raw := []byte(makeSyntheticCustomOutput(fmt.Sprintf("ret-%02d", idx), idx))
		return Dictionary{
			ID:            DeterministicDictID(fk, raw),
			FamilyKey:     fk,
			Kind:          DictKindRaw,
			ContentSHA256: SHA256Hex(string(raw)),
			Bytes:         raw,
			SampleCount:   8,
		}
	}

	d1 := makeDict("cmd:ret1", 1)
	d2 := makeDict("cmd:ret2", 2)
	d3 := makeDict("cmd:ret3", 3)
	for _, d := range []Dictionary{d1, d2, d3} {
		if err := codec.RegisterDictionary(d); err != nil {
			t.Fatalf("RegisterDictionary %s: %v", d.FamilyKey, err)
		}
		codec.markFamilyRetrain(d.FamilyKey)
	}

	// 1. Explicit EvictDictionary cleans up familyRetrain.
	codec.EvictDictionary(d1.ID)
	codec.mu.RLock()
	hasRet1 := codec.familyRetrain[d1.FamilyKey]
	codec.mu.RUnlock()
	if hasRet1 {
		t.Fatal("expected EvictDictionary to delete familyRetrain entry")
	}

	// 2. ReconcileDictionaries cleans up familyRetrain for removed families.
	codec.ReconcileDictionaries([]Dictionary{d3}, nil)
	codec.mu.RLock()
	hasRet2 := codec.familyRetrain[d2.FamilyKey]
	codec.mu.RUnlock()
	if hasRet2 {
		t.Fatal("expected ReconcileDictionaries to delete familyRetrain entry")
	}

	// 3. LRU eviction in register cleans up familyRetrain and applies eviction cooldown.
	for i := 4; i <= 6; i++ {
		if err := codec.RegisterDictionary(makeDict(fmt.Sprintf("cmd:ret%d", i), i)); err != nil {
			t.Fatalf("RegisterDictionary %d: %v", i, err)
		}
	}
	codec.mu.RLock()
	hasRet3 := codec.familyRetrain[d3.FamilyKey]
	codec.mu.RUnlock()
	if hasRet3 {
		t.Fatal("expected LRU eviction to delete familyRetrain entry")
	}
	if codec.NeedsSample(d3.FamilyKey) {
		t.Fatal("expected LRU-evicted active family to respect cooldown / family cap without immediate retrain thrash")
	}
}

func TestRecordSample_TruncatesOnValidUTF8Boundary(t *testing.T) {
	codec, err := NewCodec(CodecOptions{
		TrainMinSamples:      1,
		MaxSampleBufferBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	defer codec.Close()

	// Place a 3-byte UTF-8 rune ("€" = E2 82 AC) straddling DefaultMaxRawDictBytes.
	prefix := strings.Repeat("a", DefaultMaxRawDictBytes-1)
	payload := prefix + strings.Repeat("€", 100)
	samples, shouldTrain := codec.RecordSample("cmd:utf8", payload)
	if !shouldTrain || len(samples) != 1 {
		t.Fatalf("expected 1 sample ready to train, got train=%v len=%d", shouldTrain, len(samples))
	}
	if len(samples[0]) > DefaultMaxRawDictBytes {
		t.Fatalf("sample exceeded DefaultMaxRawDictBytes: %d > %d", len(samples[0]), DefaultMaxRawDictBytes)
	}
	if !utf8.Valid(samples[0]) {
		t.Fatalf("truncated sample is not valid UTF-8 (last bytes=%x)", samples[0][len(samples[0])-4:])
	}
	if len(samples[0]) != DefaultMaxRawDictBytes-1 {
		t.Fatalf("expected truncation at rune boundary %d, got %d", DefaultMaxRawDictBytes-1, len(samples[0]))
	}
}

func TestCompact_ConcurrentSafeWithoutUnsafeStringAliasing(t *testing.T) {
	const workers = 8
	const iters = 30
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range iters {
				s := makeSyntheticCustomOutput(fmt.Sprintf("host-%d-%d", w, i), w*100+i)
				ct := Compact(s, fmt.Sprintf("host-%d-%d", w, i))
				if !ct.IsCompacted() {
					t.Errorf("expected compacted output for w=%d i=%d", w, i)
					return
				}
				if got := ct.String(); got != s {
					t.Errorf("round-trip mismatch for w=%d i=%d (got len=%d want len=%d)", w, i, len(got), len(s))
					return
				}
			}
		})
	}
	wg.Wait()
}
