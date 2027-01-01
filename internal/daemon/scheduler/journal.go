// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/cepalle/fushinban/internal/domain"
)

const defaultMaxJournalBytes int64 = 16 << 20 // 16 MiB cap before in-place compaction

// alertJournal is the local register used while the shared one cannot be reached, and only by
// a Scheduler that is certain to be alone. An alert is written to disk before it is handed
// over, so that a restart during the outage does not send it again. The content moves to the
// shared register when it comes back.
type alertJournal struct {
	path     string
	maxBytes int64

	mu       sync.Mutex
	lockFile *os.File
	f        *os.File
	size     int64
}

// journalRecord is one line of the file: an alert handed over, or its outcome.
type journalRecord struct {
	Dispatch *domain.OutboxEntry `json:"dispatch,omitempty"`
	ID       string              `json:"id,omitempty"`
	Status   string              `json:"status,omitempty"`
	Attempt  int                 `json:"attempt,omitempty"`
	Error    string              `json:"error,omitempty"`
}

func sanitizeJournalName(schedulerName string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, schedulerName)
}

func journalPath(dir, schedulerName string) string {
	return filepath.Join(dir, "alerts-"+sanitizeJournalName(schedulerName)+".journal")
}

func journalLockPath(dir, schedulerName string) string {
	return filepath.Join(dir, "alerts-"+sanitizeJournalName(schedulerName)+".lock")
}

// openAlertJournal opens the journal of schedulerName in dir under an exclusive cross-process
// OS file lock and returns what a previous process left in it.
func openAlertJournal(dir, schedulerName string) (*alertJournal, []journalRecord, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("alert journal: %w", err)
	}
	lockPath := journalLockPath(dir, schedulerName)
	lockFile, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304
	if err != nil {
		return nil, nil, fmt.Errorf("alert journal lock: %w", err)
	}
	if err := lockFileExclusiveNonBlocking(lockFile); err != nil {
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("alert journal %s: %w", lockPath, err)
	}

	path := journalPath(dir, schedulerName)
	// Path built from an operator-supplied directory and a sanitized file name.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304
	if err != nil {
		unlockFile(lockFile)
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("alert journal: %w", err)
	}
	left, torn, err := readJournal(f)
	if err == nil && torn {
		if _, err = f.WriteString("\n"); err == nil { // the next record must start on its own line
			err = f.Sync()
		}
	}
	var size int64
	if err == nil {
		if st, statErr := f.Stat(); statErr == nil {
			size = st.Size()
		}
	}
	if err != nil {
		_ = f.Close()
		unlockFile(lockFile)
		_ = lockFile.Close()
		return nil, nil, fmt.Errorf("alert journal %s: %w", path, err)
	}
	return &alertJournal{
		path:     path,
		maxBytes: defaultMaxJournalBytes,
		lockFile: lockFile,
		f:        f,
		size:     size,
	}, left, nil
}

// readJournal returns the last known state of each alert, in the order they were handed over.
// torn reports a truncated last line. That is what a crash while writing leaves, and the alert
// it was about was not handed over.
func readJournal(r io.Reader) (left []journalRecord, torn bool, err error) {
	var (
		order []string
		byID  = make(map[string]*journalRecord)
		br    = bufio.NewReader(r)
	)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		complete := err == nil
		var rec journalRecord
		if complete && len(bytes.TrimSpace(line)) > 0 {
			if jerr := json.Unmarshal(line, &rec); jerr != nil {
				slog.Warn("skipping corrupt line in scheduler alert journal", "err", jerr)
			} else {
				switch {
				case rec.Dispatch != nil:
					if prev := byID[rec.Dispatch.ID]; prev == nil {
						order = append(order, rec.Dispatch.ID)
					} else if prev.Dispatch != nil {
						if rec.Dispatch.HostStatus == nil {
							rec.Dispatch.HostStatus = prev.Dispatch.HostStatus
						}
						if rec.Dispatch.ServiceStatus == nil {
							rec.Dispatch.ServiceStatus = prev.Dispatch.ServiceStatus
						}
					}
					byID[rec.Dispatch.ID] = &journalRecord{Dispatch: rec.Dispatch, Status: domain.OutboxDispatched, Attempt: rec.Dispatch.Attempts}
				case byID[rec.ID] != nil:
					// The outcome of an attempt may be written after the next attempt began.
					if cur := byID[rec.ID]; rec.Attempt == 0 || rec.Attempt >= cur.Attempt {
						cur.Status, cur.Error = rec.Status, rec.Error
					}
				}
			}
		}
		if !complete {
			torn = len(line) > 0
			break
		}
	}
	for _, id := range order {
		left = append(left, *byID[id])
	}
	return left, torn, nil
}

func encodeJournalRecords(records []journalRecord) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i := range records {
		if err := enc.Encode(&records[i]); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func encodeFoldedJournalRecord(rec journalRecord) ([]byte, error) {
	if rec.Dispatch == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	if err := enc.Encode(journalRecord{Dispatch: rec.Dispatch}); err != nil {
		return nil, err
	}
	if rec.Status != "" && rec.Status != domain.OutboxDispatched {
		if err := enc.Encode(journalRecord{
			ID:      rec.Dispatch.ID,
			Status:  rec.Status,
			Attempt: rec.Attempt,
			Error:   rec.Error,
		}); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// append writes records, compacting the journal if it would exceed maxBytes, and waits for
// the disk when sync is set.
func (j *alertJournal) append(sync bool, records ...journalRecord) error {
	payload, err := encodeJournalRecords(records)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return os.ErrClosed
	}
	if j.maxBytes > 0 && j.size+int64(len(payload)) > j.maxBytes {
		if cerr := j.compactLocked(records); cerr != nil {
			return cerr
		}
		return nil
	}
	n, err := j.f.Write(payload)
	j.size += int64(n)
	if err != nil {
		return err
	}
	if sync {
		return j.f.Sync()
	}
	return nil
}

// compactLocked folds all historical records plus extra into the minimal latest state per
// alert ID and rewrites the journal atomically (under the exclusive sibling lockFile).
// If the compacted stream still exceeds maxBytes, oldest terminal records (Delivered/DeadLetter)
// are pruned first while keeping in-flight Dispatched records intact.
func (j *alertJournal) compactLocked(extra []journalRecord) error {
	if _, err := j.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	existing, err := io.ReadAll(j.f)
	if err != nil {
		return err
	}
	extraBytes, err := encodeJournalRecords(extra)
	if err != nil {
		return err
	}
	combined := append(existing, extraBytes...)
	folded, _, err := readJournal(bytes.NewReader(combined))
	if err != nil {
		return err
	}

	encoded := make([][]byte, len(folded))
	var totalBytes int64
	for i, rec := range folded {
		b, encErr := encodeFoldedJournalRecord(rec)
		if encErr != nil {
			return encErr
		}
		encoded[i] = b
		totalBytes += int64(len(b))
	}

	var compacted []byte
	if j.maxBytes <= 0 || totalBytes <= j.maxBytes {
		var buf bytes.Buffer
		buf.Grow(int(totalBytes))
		for _, b := range encoded {
			buf.Write(b)
		}
		compacted = buf.Bytes()
	} else {
		// Drop oldest terminal records first while retaining active/unconfirmed dispatches.
		nonTerminal := make([][]byte, 0, len(folded))
		terminal := make([][]byte, 0, len(folded))
		var nonTermBytes int64
		for i, rec := range folded {
			b := encoded[i]
			if len(b) == 0 {
				continue
			}
			if rec.Status == domain.OutboxDelivered || rec.Status == domain.OutboxDeadLetter {
				terminal = append(terminal, b)
			} else {
				nonTerminal = append(nonTerminal, b)
				nonTermBytes += int64(len(b))
			}
		}

		var (
			selectedTerm [][]byte
			selectedNon  = nonTerminal
			finalBytes   = nonTermBytes
		)
		if nonTermBytes <= j.maxBytes {
			termStart := len(terminal)
			for i, t := range slices.Backward(terminal) {
				sz := int64(len(t))
				if finalBytes+sz > j.maxBytes {
					break
				}
				finalBytes += sz
				termStart = i
			}
			selectedTerm = terminal[termStart:]
		} else {
			// Hard size bound: if even nonTerminal exceeds maxBytes, retain the newest tail.
			start := 0
			for len(selectedNon)-start > 1 && finalBytes > j.maxBytes {
				finalBytes -= int64(len(selectedNon[start]))
				start++
			}
			selectedNon = selectedNon[start:]
		}

		var buf bytes.Buffer
		buf.Grow(int(finalBytes))
		for _, b := range selectedTerm {
			buf.Write(b)
		}
		for _, b := range selectedNon {
			buf.Write(b)
		}
		compacted = buf.Bytes()
	}

	tmpPath := j.path + ".compact.tmp"
	tmpFile, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) // #nosec G304
	if err != nil {
		return fmt.Errorf("alert journal compact tmp: %w", err)
	}
	if _, err := tmpFile.Write(compacted); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("alert journal compact write: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("alert journal compact sync: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("alert journal compact close: %w", err)
	}

	// Close current handle before rename (required on Windows; sibling lockFile stays held).
	if err := j.f.Close(); err != nil {
		j.f = nil
		_ = os.Remove(tmpPath)
		return fmt.Errorf("alert journal compact close current: %w", err)
	}
	j.f = nil

	if err := os.Rename(tmpPath, j.path); err != nil {
		_ = os.Remove(tmpPath)
		// Best-effort reopen original file.
		if reopened, rerr := os.OpenFile(j.path, os.O_RDWR|os.O_CREATE, 0o600); rerr == nil { // #nosec G304
			if _, serr := reopened.Seek(0, io.SeekEnd); serr != nil {
				_ = reopened.Close()
			} else {
				j.f = reopened
			}
		}
		return fmt.Errorf("alert journal compact rename: %w", err)
	}

	reopened, err := os.OpenFile(j.path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304
	if err != nil {
		return fmt.Errorf("alert journal compact reopen: %w", err)
	}
	if _, err := reopened.Seek(0, io.SeekEnd); err != nil {
		_ = reopened.Close()
		return fmt.Errorf("alert journal compact seek: %w", err)
	}
	j.f = reopened
	j.size = int64(len(compacted))
	return nil
}

// readAll returns the folded latest state of all alerts currently stored in the journal
// without disrupting the file offset for subsequent appends.
func (j *alertJournal) readAll() ([]journalRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return nil, os.ErrClosed
	}
	if _, err := j.f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	records, _, err := readJournal(j.f)
	if _, seekErr := j.f.Seek(0, io.SeekEnd); seekErr != nil && err == nil {
		err = seekErr
	}
	return records, err
}

// clear empties the journal once the shared register holds everything.
func (j *alertJournal) clear() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return os.ErrClosed
	}
	if err := j.f.Truncate(0); err != nil {
		return err
	}
	if _, err := j.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := j.f.Sync(); err != nil {
		return err
	}
	j.size = 0
	return nil
}

func (j *alertJournal) close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f != nil {
		_ = j.f.Close()
		j.f = nil
	}
	if j.lockFile != nil {
		unlockFile(j.lockFile)
		_ = j.lockFile.Close()
		j.lockFile = nil
	}
}
