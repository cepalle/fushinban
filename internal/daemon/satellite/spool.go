// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

const (
	defaultSpoolMaxBytes       = 64 << 20 // 64 MiB hard cap on disk
	defaultSpoolMaxBatches     = 4096
	defaultSpoolMaxQuarantined = 64
)

// ErrQuarantineBatch may be returned by Drain's sendFn to move a permanently rejected
// (poisoned 4xx / oversized single 413) batch into the spool quarantine directory so
// FIFO replay never wedges behind an unsendable batch.
var ErrQuarantineBatch = errors.New("quarantine poisoned spool batch")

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

	drainMu  sync.Mutex
	mu       sync.Mutex
	seq      uint64
	inFlight string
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

	// Evict oldest spool files if we would exceed maxBytes or maxBatches,
	// never evicting the file currently in flight inside Drain.
	files, err := s.sortedFilesLocked()
	if err != nil {
		return err
	}
	fileCount := len(files)
	for (fileCount >= s.maxBatches || s.diskSize+int64(len(payload)) > s.maxBytes) && len(files) > 0 {
		oldest := files[0]
		files = files[1:]
		if oldest == s.inFlight {
			continue
		}
		var batchLen int64
		if b, rErr := readSpoolFile(oldest); rErr == nil {
			batchLen = int64(len(b.Results))
		}
		var fileSize int64
		if st, sErr := os.Stat(oldest); sErr == nil {
			fileSize = st.Size()
		}
		if rmErr := os.Remove(oldest); rmErr == nil {
			fileCount--
			if fileSize > 0 {
				s.diskSize -= fileSize
				if s.diskSize < 0 {
					s.diskSize = 0
				}
			}
			if batchLen > 0 {
				if s.pending.Add(-batchLen) < 0 {
					s.pending.Store(0)
				}
			}
		}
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
// Stops on the first retryable error (leaving unsent batches intact on disk for the next retry)
// and deletes each batch file immediately once sendFn returns nil. If sendFn returns
// ErrQuarantineBatch, the poisoned batch is moved to the quarantine subdirectory and FIFO
// replay continues with subsequent batches.
func (s *CheckResultSpool) Drain(sendFn func(schedURL string, results []domain.CheckResult) error) (replayed int, err error) {
	if s == nil {
		return 0, nil
	}
	s.drainMu.Lock()
	defer s.drainMu.Unlock()

	s.mu.Lock()
	files, listErr := s.sortedFilesLocked()
	s.mu.Unlock()
	if listErr != nil || len(files) == 0 {
		return 0, listErr
	}

	for _, full := range files {
		s.mu.Lock()
		st, statErr := os.Stat(full)
		if statErr != nil {
			// Already evicted concurrently by Push before Drain claimed it.
			s.mu.Unlock()
			continue
		}
		s.inFlight = full
		s.mu.Unlock()

		batch, rErr := readSpoolFile(full)
		if rErr != nil {
			// Corrupt unreadable file: remove so it never blocks subsequent batches.
			s.mu.Lock()
			s.inFlight = ""
			if rmErr := os.Remove(full); rmErr == nil {
				s.diskSize = max(0, s.diskSize-st.Size())
			}
			s.mu.Unlock()
			continue
		}

		sendErr := sendFn(batch.SchedURL, batch.Results)
		if sendErr != nil && !errors.Is(sendErr, ErrQuarantineBatch) {
			s.mu.Lock()
			s.inFlight = ""
			s.mu.Unlock()
			return replayed, sendErr
		}

		s.mu.Lock()
		s.inFlight = ""
		var removed bool
		if errors.Is(sendErr, ErrQuarantineBatch) {
			removed = s.quarantineFileLocked(full)
		} else {
			removed = os.Remove(full) == nil
		}
		if removed {
			s.diskSize = max(0, s.diskSize-st.Size())
			if s.pending.Add(-int64(len(batch.Results))) < 0 {
				s.pending.Store(0)
			}
		}
		s.mu.Unlock()

		if sendErr == nil {
			replayed += len(batch.Results)
		}
	}
	return replayed, nil
}

func (s *CheckResultSpool) quarantineFileLocked(full string) bool {
	qDir := filepath.Join(s.dir, "quarantine")
	if err := os.MkdirAll(qDir, 0o700); err == nil {
		dst := filepath.Join(qDir, filepath.Base(full)+".quarantine")
		if err := os.Rename(full, dst); err == nil {
			s.pruneQuarantineLocked(qDir)
			return true
		}
	}
	// Fallback: remove poisoned file so it cannot wedge FIFO even if quarantine rename fails.
	return os.Remove(full) == nil
}

func (s *CheckResultSpool) pruneQuarantineLocked(qDir string) {
	entries, err := os.ReadDir(qDir)
	if err != nil || len(entries) <= defaultSpoolMaxQuarantined {
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, filepath.Join(qDir, e.Name()))
		}
	}
	sort.Strings(names)
	for len(names) > defaultSpoolMaxQuarantined {
		_ = os.Remove(names[0]) //nolint:errcheck // best-effort pruning of old quarantined batches
		names = names[1:]
	}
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
