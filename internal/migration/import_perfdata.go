// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/textenc"
)

func importPerfdataLog(ctx context.Context, st store.Store, path string, dryRun bool, seen *recentHashes, report *LegacyDataImportReport) error {
	sc, closer, err := openStreamingScanner(path)
	if err != nil {
		return fmt.Errorf("open perfdata file %s: %w", path, err)
	}
	defer func() { _ = closer.Close() }()

	batchStore, hasBatch := st.(store.BrokBatchStore)
	var (
		broks  []domain.Brok
		rawPts []domain.PerfdataPoint
	)

	flush := func() error {
		if hasBatch {
			if len(broks) == 0 {
				return nil
			}
			if !dryRun {
				if err := batchStore.ApplyBroksBatch(ctx, broks); err != nil {
					return fmt.Errorf("apply legacy perfdata brok batch: %w", err)
				}
			}
			report.PerfdataPoints += len(broks)
			broks = broks[:0]
			return nil
		}
		if len(rawPts) == 0 {
			return nil
		}
		if !dryRun {
			if err := st.InsertPerfdata(ctx, rawPts); err != nil {
				return fmt.Errorf("insert perfdata batch: %w", err)
			}
		}
		report.PerfdataPoints += len(rawPts)
		rawPts = rawPts[:0]
		return nil
	}

	lineNo := 0
	kv := make(map[string]string)
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(textenc.DecodeBytes(sc.Bytes()))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		clear(kv)
		for tok := range strings.SplitSeq(line, "\t") {
			if sep := strings.Index(tok, "::"); sep > 0 {
				kv[strings.ToUpper(strings.TrimSpace(tok[:sep]))] = strings.TrimSpace(tok[sep+2:])
			}
		}
		host := kv["HOSTNAME"]
		if host == "" {
			continue
		}
		tsPtr := parseUnixPtr(kv["TIMET"])
		var ts time.Time
		var timeKey string
		if tsPtr != nil {
			ts = tsPtr.UTC()
			timeKey = strconv.FormatInt(ts.Unix(), 10)
		} else {
			// Use deterministic epoch timestamp alongside a stable file/line hash so
			// re-imports across different wall-clock times deduplicate identically
			// in both memory and time-partitioned PostgreSQL idempotency indexes.
			ts = time.Unix(0, 0).UTC()
			timeKey = "missing-timet:" + stableLegacyID("perfline", filepath.Base(path), strconv.Itoa(lineNo), line)
			report.addWarning(fmt.Sprintf("%s:%d: missing TIMET; using epoch timestamp and stable file/line hash for idempotency", filepath.Base(path), lineNo))
		}
		svc := kv["SERVICEDESC"]
		rawPerf := kv["SERVICEPERFDATA"]
		if rawPerf == "" {
			rawPerf = kv["HOSTPERFDATA"]
		}
		if rawPerf == "" {
			continue
		}
		metrics, parseErr := perfdata.Parse(rawPerf)
		if parseErr != nil {
			report.addWarning(fmt.Sprintf("%s:%d: perfdata parse warning for %s/%s: %v", filepath.Base(path), lineNo, host, svc, parseErr))
		}
		for _, m := range metrics {
			seq := deterministicBrokSeq(
				"perf",
				timeKey,
				host,
				svc,
				m.Label,
			)
			if seen.seenOrAdd(seq) {
				continue
			}
			pt := domain.PerfdataPoint{
				Time:        ts,
				HostName:    host,
				ServiceDesc: svc,
				Metric:      m.Label,
				Value:       m.Value,
				UOM:         m.UOM,
				Warn:        m.Warn,
				Crit:        m.Crit,
				Min:         m.Min,
				Max:         m.Max,
			}
			if hasBatch && !dryRun {
				payload, err := json.Marshal(domain.PerfdataBatchPayload{Points: []domain.PerfdataPoint{pt}})
				if err != nil {
					return err
				}
				broks = append(broks, domain.Brok{
					Seq:       seq,
					Type:      domain.BrokPerfdata,
					Source:    legacyImportBrokSrc,
					Timestamp: ts,
					Payload:   payload,
				})
				if len(broks) >= legacyImportBatchSize {
					if err := flush(); err != nil {
						return err
					}
				}
			} else if hasBatch && dryRun {
				broks = append(broks, domain.Brok{Seq: seq})
				if len(broks) >= legacyImportBatchSize {
					if err := flush(); err != nil {
						return err
					}
				}
			} else {
				rawPts = append(rawPts, pt)
				if len(rawPts) >= legacyImportBatchSize {
					if err := flush(); err != nil {
						return err
					}
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("scan perfdata file %s: %w", path, err)
	}
	return flush()
}
