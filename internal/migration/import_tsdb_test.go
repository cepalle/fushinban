// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func buildSyntheticWhisper(points []struct {
	ts  uint32
	val float64
}) []byte {
	hdr := make([]byte, whisperHeaderBytes+whisperArchiveBytes)
	binary.BigEndian.PutUint32(hdr[0:4], 1)     // average
	binary.BigEndian.PutUint32(hdr[4:8], 86400) // maxRetention
	binary.BigEndian.PutUint32(hdr[8:12], math.Float32bits(0.5))
	binary.BigEndian.PutUint32(hdr[12:16], 1) // archiveCount

	offset := uint32(len(hdr))
	binary.BigEndian.PutUint32(hdr[16:20], offset)
	binary.BigEndian.PutUint32(hdr[20:24], 60)
	binary.BigEndian.PutUint32(hdr[24:28], uint32(len(points)))

	out := make([]byte, len(hdr)+len(points)*whisperPointBytes)
	copy(out, hdr)
	pos := len(hdr)
	for _, pt := range points {
		binary.BigEndian.PutUint32(out[pos:pos+4], pt.ts)
		binary.BigEndian.PutUint64(out[pos+4:pos+12], math.Float64bits(pt.val))
		pos += whisperPointBytes
	}
	return out
}

func TestWave5_ImportWhisperAndRRDXML_IdempotentAndSkipsInvalid(t *testing.T) {
	dir := t.TempDir()
	wspPath := filepath.Join(dir, "web-01__HTTP__rt_ms.wsp")
	wspBytes := buildSyntheticWhisper([]struct {
		ts  uint32
		val float64
	}{
		{ts: 1700000000, val: 12.5},
		{ts: 0, val: 99.0},                 // empty slot -> skipped
		{ts: 1700000060, val: math.NaN()},  // NaN -> skipped
		{ts: 1700000120, val: math.Inf(1)}, // Inf -> skipped
		{ts: 1700000180, val: 18.25},
	})
	if err := os.WriteFile(wspPath, wspBytes, 0o600); err != nil {
		t.Fatalf("write wsp: %v", err)
	}

	rrdPath := filepath.Join(dir, "db-01__PostgreSQL__conns.xml")
	rrdXML := `<?xml version="1.0" encoding="utf-8"?>
<rrd>
  <step>60</step>
  <lastupdate>1700000300</lastupdate>
  <ds><name>active_conns</name></ds>
  <rra>
    <pdp_per_row>1</pdp_per_row>
    <database>
      <row><v>NaN</v></row>
      <row><v>1.5000000000e+01</v></row>
      <row><v>2.2500000000e+01</v></row>
    </database>
  </rra>
</rrd>`
	if err := os.WriteFile(rrdPath, []byte(rrdXML), 0o600); err != nil {
		t.Fatalf("write xml: %v", err)
	}

	ctx := context.Background()
	st := memory.New()
	opts := LegacyDataImportOptions{
		WhisperFiles: []string{wspPath},
		RRDXMLFiles:  []string{rrdPath},
	}

	rep1, err := ImportLegacyDataWithTime(ctx, st, opts, time.Unix(1700000500, 0).UTC())
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if rep1.PerfdataPoints != 4 {
		t.Fatalf("expected 4 valid points (2 whisper + 2 rrd xml), got %d (warnings=%v)", rep1.PerfdataPoints, rep1.Warnings)
	}

	// Verify idempotency on second import.
	rep2, err := ImportLegacyDataWithTime(ctx, st, opts, time.Unix(1700000500, 0).UTC())
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if rep2.PerfdataPoints != 4 {
		t.Fatalf("expected 4 reported points in fresh run LRU, got %d", rep2.PerfdataPoints)
	}

	wspSeries, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		Metric:      "rt_ms",
		From:        time.Unix(1699999900, 0).UTC(),
		To:          time.Unix(1700000600, 0).UTC(),
	})
	if err != nil {
		t.Fatalf("QueryPerfdata whisper: %v", err)
	}
	if len(wspSeries) != 2 || wspSeries[0].Value != 12.5 || wspSeries[1].Value != 18.25 {
		t.Fatalf("unexpected whisper series: %+v", wspSeries)
	}

	rrdSeries, err := st.QueryPerfdata(ctx, store.PerfdataQuery{
		HostName:    "db-01",
		ServiceDesc: "PostgreSQL",
		Metric:      "active_conns",
		From:        time.Unix(1699999900, 0).UTC(),
		To:          time.Unix(1700000600, 0).UTC(),
	})
	if err != nil {
		t.Fatalf("QueryPerfdata rrd: %v", err)
	}
	if len(rrdSeries) != 2 || rrdSeries[0].Value != 15 || rrdSeries[1].Value != 22.5 {
		t.Fatalf("unexpected rrd series: %+v", rrdSeries)
	}
	// lastupdate=1700000300, step=60 -> endTS=1700000300-(1700000300%60)=1700000280
	if rrdSeries[1].Time.Unix() != 1700000280 || rrdSeries[0].Time.Unix() != 1700000220 {
		t.Fatalf("unexpected rrd timestamps: %v, %v", rrdSeries[0].Time.Unix(), rrdSeries[1].Time.Unix())
	}
}
