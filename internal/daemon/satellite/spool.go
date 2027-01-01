// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	defaultSpoolMaxBytes   = 64 << 20 // 64 MiB hard cap on disk
	defaultSpoolMaxBatches = 4096
)

// SpooledResultBatch persists one failed check-result batch along with its target
// Scheduler URL and original CheckTime timestamps for ordered replay after an outage.
type SpooledResultBatch struct {
	SchedURL  string               `json:"sched_url"`
	SpooledAt time.Time            `json:"spooled_at"`
	Results   []domain.CheckResult `json:"results"`
}

// CheckResultSpool is a durable, crash-safe FIFO disk spool for Pollers operating
// across unreliable WAN / DMZ links. Each batch is written atomically via temp file + rename
// so partial writes never corrupt the queue, and original CheckTime timestamps are preserved.
type CheckResultSpool struct {
	dir        string
	maxBytes   int64
	maxBatches int

	mu       sync.Mutex
	seq      uint64
	pending  atomic.Int64
	diskSize int64
}

// OpenCheckResultSpool creates (if needed) and scans a durable local spool directory.
func OpenCheckResultSpool(dir string, maxBytes int64) (*CheckResultSpool, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("spool dir is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create spool dir %q: %w", dir, err)
	}
	if maxBytes <= 0 {
		maxBytes = defaultSpoolMaxBytes
	}
	s := &CheckResultSpool{
		dir:        dir,
		maxBytes:   maxBytes,
		maxBatches: defaultSpoolMaxBatches,
	}
	if err := s.scanExisting(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *CheckResultSpool) scanExisting() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var totalResults int64
	var totalBytes int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".spool.json") {
			continue
		}
		full := filepath.Join(s.dir, e.Name())
		if info, iErr := e.Info(); iErr == nil {
			totalBytes += info.Size()
		}
		if b, rErr := readSpoolFile(full); rErr == nil {
			totalResults += int64(len(b.Results))
		}
	}
	s.diskSize = totalBytes
	s.pending.Store(totalResults)
	return nil
}

// Pending returns the number of individual check results currently queued on disk.
func (s *CheckResultSpool) Pending() int64 {
	if s == nil {
		return 0
	}
	return s.pending.Load()
}

// Push writes one check-result batch atomically to the spool directory.
func (s *CheckResultSpool) Push(schedURL string, results []domain.CheckResult) error {
	if s == nil || len(results) == 0 {
		return nil
	}
	batch := SpooledResultBatch{
		SchedURL:  schedURL,
		SpooledAt: time.Now().UTC(),
		Results:   results,
	}
	payload, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	// Evict oldest spool files if we would exceed maxBytes or maxBatches.
	files, err := s.sortedFilesLocked()
	if err != nil {
		return err
	}
	for (len(files) >= s.maxBatches || s.diskSize+int64(len(payload)) > s.maxBytes) && len(files) > 0 {
		oldest := files[0]
		files = files[1:]
		if b, rErr := readSpoolFile(oldest); rErr == nil {
			s.pending.Add(-int64(len(b.Results)))
		}
		if st, sErr := os.Stat(oldest); sErr == nil {
			s.diskSize -= st.Size()
		}
		_ = os.Remove(oldest) //nolint:errcheck // best-effort eviction of oldest spool file
	}

	s.seq++
	name := fmt.Sprintf("%020d-%06d.spool.json", time.Now().UTC().UnixNano(), s.seq)
	finalPath := filepath.Join(s.dir, name)
	tmpPath := finalPath + ".tmp"
	if err := os.WriteFile(tmpPath, payload, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath) //nolint:errcheck // best-effort cleanup of temp file
		return err
	}
	s.diskSize += int64(len(payload))
	s.pending.Add(int64(len(results)))
	return nil
}

// Drain replays spooled batches in strict FIFO order using sendFn.
// Stops on the first error (leaving unsent batches intact on disk for the next retry)
// and deletes each batch file immediately once sendFn returns nil.
func (s *CheckResultSpool) Drain(sendFn func(schedURL string, results []domain.CheckResult) error) (replayed int, err error) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	files, listErr := s.sortedFilesLocked()
	s.mu.Unlock()
	if listErr != nil || len(files) == 0 {
		return 0, listErr
	}

	for _, full := range files {
		batch, rErr := readSpoolFile(full)
		if rErr != nil {
			// Corrupt unreadable file: remove so it never blocks subsequent batches.
			_ = os.Remove(full) //nolint:errcheck // best-effort removal of corrupt spool file
			continue
		}
		if sendErr := sendFn(batch.SchedURL, batch.Results); sendErr != nil {
			return replayed, sendErr
		}
		s.mu.Lock()
		if st, sErr := os.Stat(full); sErr == nil {
			s.diskSize -= st.Size()
			if s.diskSize < 0 {
				s.diskSize = 0
			}
		}
		_ = os.Remove(full) //nolint:errcheck // batch already replayed cleanly
		s.pending.Add(-int64(len(batch.Results)))
		if s.pending.Load() < 0 {
			s.pending.Store(0)
		}
		s.mu.Unlock()
		replayed += len(batch.Results)
	}
	return replayed, nil
}

func (s *CheckResultSpool) sortedFilesLocked() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".spool.json") {
			names = append(names, filepath.Join(s.dir, e.Name()))
		}
	}
	sort.Strings(names)
	return names, nil
}

func readSpoolFile(path string) (SpooledResultBatch, error) {
	f, err := os.Open(path) // #nosec G304 -- path originates from os.ReadDir under controlled spool dir
	if err != nil {
		return SpooledResultBatch{}, err
	}
	defer func() { _ = f.Close() }()
	var b SpooledResultBatch
	if err := json.NewDecoder(bufio.NewReader(f)).Decode(&b); err != nil {
		return SpooledResultBatch{}, err
	}
	return b, nil
}
