// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/memlimit"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	whisperHeaderBytes  = 16
	whisperArchiveBytes = 12
	whisperPointBytes   = 12
	maxWhisperArchives  = 64
	maxWhisperPoints    = 5_000_000
	maxRRDXMLFileBytes  = 64 << 20 // 64 MiB cap per RRD XML dump
)

type whisperArchive struct {
	offset          uint32
	secondsPerPoint uint32
	points          uint32
}

// ImportWhisperFiles imports Graphite Whisper (.wsp) binary time-series files
// idempotently into st using only the Go standard library.
func ImportWhisperFiles(
	ctx context.Context,
	st store.Store,
	paths []string,
	dryRun bool,
	seen *recentHashes,
	report *LegacyDataImportReport,
) error {
	if seen == nil {
		seen = newRecentHashes()
	}
	if report == nil {
		report = &LegacyDataImportReport{DryRun: dryRun}
	}
	batch := newPerfdataImporter(ctx, st, dryRun, report)
	for _, p := range paths {
		if err := importSingleWhisperFile(p, seen, batch, report); err != nil {
			return err
		}
	}
	return batch.flush()
}

func importSingleWhisperFile(
	path string,
	seen *recentHashes,
	batch *perfdataImporter,
	report *LegacyDataImportReport,
) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open whisper file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat whisper file %s: %w", path, err)
	}
	fileSize := stat.Size()
	if fileSize < whisperHeaderBytes {
		return fmt.Errorf("whisper file %s too small (%d bytes)", path, fileSize)
	}

	var hdr [whisperHeaderBytes]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return fmt.Errorf("read whisper header %s: %w", path, err)
	}
	archiveCount := binary.BigEndian.Uint32(hdr[12:16])
	if archiveCount == 0 || archiveCount > maxWhisperArchives {
		return fmt.Errorf("whisper file %s has invalid archiveCount %d", path, archiveCount)
	}
	headerEnd := int64(whisperHeaderBytes) + int64(archiveCount)*int64(whisperArchiveBytes)
	if headerEnd > fileSize {
		return fmt.Errorf("whisper file %s truncated archive table", path)
	}

	archives := make([]whisperArchive, archiveCount)
	var abuf [whisperArchiveBytes]byte
	for i := range archiveCount {
		if _, err := io.ReadFull(f, abuf[:]); err != nil {
			return fmt.Errorf("read whisper archive %d in %s: %w", i, path, err)
		}
		archives[i] = whisperArchive{
			offset:          binary.BigEndian.Uint32(abuf[0:4]),
			secondsPerPoint: binary.BigEndian.Uint32(abuf[4:8]),
			points:          binary.BigEndian.Uint32(abuf[8:12]),
		}
	}

	host, svc, metric := deriveTSDBTarget(path, "")
	var pbuf [whisperPointBytes]byte
	for idx, arch := range archives {
		if arch.points == 0 {
			continue
		}
		if int(arch.points) > memlimit.Scale(maxWhisperPoints) {
			return fmt.Errorf("whisper archive %d in %s exceeds max points (%d)", idx, path, arch.points)
		}
		archStart := int64(arch.offset)
		archLen := int64(arch.points) * int64(whisperPointBytes)
		if archStart < headerEnd || archStart+archLen > fileSize {
			return fmt.Errorf("whisper archive %d in %s out of file bounds", idx, path)
		}
		if _, err := f.Seek(archStart, io.SeekStart); err != nil {
			return fmt.Errorf("seek whisper archive %d in %s: %w", idx, path, err)
		}
		for range arch.points {
			if _, err := io.ReadFull(f, pbuf[:]); err != nil {
				return fmt.Errorf("read whisper point in %s: %w", path, err)
			}
			tsSec := binary.BigEndian.Uint32(pbuf[0:4])
			if tsSec == 0 {
				continue
			}
			val := math.Float64frombits(binary.BigEndian.Uint64(pbuf[4:12]))
			if math.IsNaN(val) || math.IsInf(val, 0) {
				continue
			}
			ts := time.Unix(int64(tsSec), 0).UTC()
			if err := batch.emit(seen, ts, strconv.FormatInt(int64(tsSec), 10), host, svc, metric, val); err != nil {
				return err
			}
		}
	}
	return nil
}

// ImportRRDXMLFiles imports `rrdtool dump` XML files idempotently into st using
// only the Go standard library (`encoding/xml`).
func ImportRRDXMLFiles(
	ctx context.Context,
	st store.Store,
	paths []string,
	dryRun bool,
	seen *recentHashes,
	report *LegacyDataImportReport,
) error {
	if seen == nil {
		seen = newRecentHashes()
	}
	if report == nil {
		report = &LegacyDataImportReport{DryRun: dryRun}
	}
	batch := newPerfdataImporter(ctx, st, dryRun, report)
	for _, p := range paths {
		if err := importSingleRRDXMLFile(p, seen, batch, report); err != nil {
			return err
		}
	}
	return batch.flush()
}

type rrdDumpDoc struct {
	Step       int64        `xml:"step"`
	LastUpdate int64        `xml:"lastupdate"`
	DS         []rrdDumpDS  `xml:"ds"`
	RRAs       []rrdDumpRRA `xml:"rra"`
}

type rrdDumpDS struct {
	Name string `xml:"name"`
}

type rrdDumpRRA struct {
	PDPPerRow int64        `xml:"pdp_per_row"`
	Rows      []rrdDumpRow `xml:"database>row"`
}

type rrdDumpRow struct {
	Values []string `xml:"v"`
}

func importSingleRRDXMLFile(
	path string,
	seen *recentHashes,
	batch *perfdataImporter,
	report *LegacyDataImportReport,
) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open rrd xml file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	limit := memlimit.Scale[int64](maxRRDXMLFileBytes)
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return fmt.Errorf("read rrd xml file %s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("rrd xml file %s exceeds maximum size of %d bytes", path, limit)
	}

	var doc rrdDumpDoc
	if err := xml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parse rrd xml file %s: %w", path, err)
	}
	if doc.Step <= 0 {
		return fmt.Errorf("rrd xml file %s has invalid step %d", path, doc.Step)
	}
	if doc.LastUpdate <= 0 {
		return fmt.Errorf("rrd xml file %s has invalid lastupdate %d", path, doc.LastUpdate)
	}

	baseHost, baseSvc, baseMetric := deriveTSDBTarget(path, "")
	for rraIdx, rra := range doc.RRAs {
		pdp := rra.PDPPerRow
		if pdp <= 0 {
			pdp = 1
		}
		intervalSec := doc.Step * pdp
		if intervalSec <= 0 {
			report.addWarning(fmt.Sprintf("%s: skipped RRA %d with non-positive interval", filepath.Base(path), rraIdx))
			continue
		}
		// Align last row to the bucket boundary <= lastupdate (rrdtool convention),
		// falling back directly to lastupdate when evenly divisible.
		endTS := doc.LastUpdate - (doc.LastUpdate % intervalSec)
		nRows := len(rra.Rows)
		for i, row := range rra.Rows {
			rowTS := endTS - int64(nRows-1-i)*intervalSec
			if rowTS <= 0 {
				continue
			}
			ts := time.Unix(rowTS, 0).UTC()
			tsKey := strconv.FormatInt(rowTS, 10)
			for dsIdx, rawVal := range row.Values {
				s := strings.TrimSpace(rawVal)
				if s == "" || strings.EqualFold(s, "nan") {
					continue
				}
				val, err := strconv.ParseFloat(s, 64)
				if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
					continue
				}
				metric := baseMetric
				if dsIdx < len(doc.DS) {
					if dsName := strings.TrimSpace(doc.DS[dsIdx].Name); dsName != "" {
						metric = dsName
					}
				} else if len(row.Values) > 1 {
					metric = fmt.Sprintf("%s_ds%d", baseMetric, dsIdx)
				}
				if err := batch.emit(seen, ts, tsKey, baseHost, baseSvc, metric, val); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// deriveTSDBTarget extracts (hostName, serviceDesc, metric) from a Whisper (.wsp)
// or RRD XML (.xml) path:
//   - .../host/service/metric.wsp -> (host, service, metric)
//   - .../host/metric.wsp         -> (host, "", metric)
//   - host__service__metric.wsp   -> (host, service, metric)
//   - metric.wsp                  -> ("unknown", "", metric)
func deriveTSDBTarget(path, fallbackMetric string) (host, service, metric string) {
	clean := filepath.Clean(path)
	base := filepath.Base(clean)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = fallbackMetric
	}
	if stem == "" {
		stem = "value"
	}

	if parts := strings.Split(stem, "__"); len(parts) >= 3 {
		return sanitizeTSDBToken(parts[0], "unknown"),
			sanitizeTSDBToken(parts[1], ""),
			sanitizeTSDBToken(strings.Join(parts[2:], "_"), stem)
	}
	if parts := strings.Split(stem, "__"); len(parts) == 2 {
		return sanitizeTSDBToken(parts[0], "unknown"),
			"",
			sanitizeTSDBToken(parts[1], stem)
	}

	dir := filepath.Dir(clean)
	parent := filepath.Base(dir)
	grand := filepath.Base(filepath.Dir(dir))
	if parent == "." || parent == string(filepath.Separator) || parent == "" {
		return "unknown", "", stem
	}
	if grand == "." || grand == string(filepath.Separator) || grand == "" || grand == parent {
		return sanitizeTSDBToken(parent, "unknown"), "", stem
	}
	// Avoid turning temp root names like "whisper" or "rrd" into fake service names
	// when a caller places host/metric.wsp inside a flat directory.
	lowerGrand := strings.ToLower(grand)
	if strings.HasPrefix(lowerGrand, "tmp") || strings.Contains(lowerGrand, "test") || lowerGrand == "whisper" || lowerGrand == "rrd" {
		return sanitizeTSDBToken(parent, "unknown"), "", stem
	}
	return sanitizeTSDBToken(grand, "unknown"), sanitizeTSDBToken(parent, ""), stem
}

func sanitizeTSDBToken(s, fallback string) string {
	t := strings.TrimSpace(s)
	if t == "" || t == "." || t == string(filepath.Separator) {
		return fallback
	}
	return t
}

type perfdataImporter struct {
	ctx      context.Context
	st       store.Store
	dryRun   bool
	report   *LegacyDataImportReport
	hasBatch bool
	batchSt  store.BrokBatchStore
	broks    []domain.Brok
	rawPts   []domain.PerfdataPoint
}

func newPerfdataImporter(ctx context.Context, st store.Store, dryRun bool, report *LegacyDataImportReport) *perfdataImporter {
	bs, hasBatch := st.(store.BrokBatchStore)
	return &perfdataImporter{
		ctx:      ctx,
		st:       st,
		dryRun:   dryRun,
		report:   report,
		hasBatch: hasBatch,
		batchSt:  bs,
	}
}

func (p *perfdataImporter) emit(seen *recentHashes, ts time.Time, tsKey, host, svc, metric string, val float64) error {
	seq := deterministicBrokSeq("perf", tsKey, host, svc, metric)
	if seen.seenOrAdd(seq) {
		return nil
	}
	pt := domain.PerfdataPoint{
		Time:        ts,
		HostName:    host,
		ServiceDesc: svc,
		Metric:      metric,
		Value:       val,
	}
	if p.hasBatch {
		payload, err := json.Marshal(domain.PerfdataBatchPayload{Points: []domain.PerfdataPoint{pt}})
		if err != nil {
			return err
		}
		p.broks = append(p.broks, domain.Brok{
			Seq:       seq,
			Type:      domain.BrokPerfdata,
			Source:    legacyImportBrokSrc,
			Timestamp: ts,
			Payload:   payload,
		})
		if len(p.broks) >= legacyImportBatchSize {
			return p.flush()
		}
		return nil
	}
	p.rawPts = append(p.rawPts, pt)
	if len(p.rawPts) >= legacyImportBatchSize {
		return p.flush()
	}
	return nil
}

func (p *perfdataImporter) flush() error {
	if p.hasBatch {
		if len(p.broks) == 0 {
			return nil
		}
		if !p.dryRun {
			if err := p.batchSt.ApplyBroksBatch(p.ctx, p.broks); err != nil {
				return fmt.Errorf("apply legacy tsdb perfdata brok batch: %w", err)
			}
		}
		p.report.PerfdataPoints += len(p.broks)
		p.broks = p.broks[:0]
		return nil
	}
	if len(p.rawPts) == 0 {
		return nil
	}
	if !p.dryRun {
		if err := p.st.InsertPerfdata(p.ctx, p.rawPts); err != nil {
			return fmt.Errorf("insert legacy tsdb perfdata batch: %w", err)
		}
	}
	p.report.PerfdataPoints += len(p.rawPts)
	p.rawPts = p.rawPts[:0]
	return nil
}
