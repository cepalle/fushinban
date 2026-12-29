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
	"strings"
	"sync"

	"github.com/cepalle/shinken-go/internal/domain"
)

// alertJournal is the local register used while the shared one cannot be reached, and only by
// a Scheduler that is certain to be alone. An alert is written to disk before it is handed
// over, so that a restart during the outage does not send it again. The content moves to the
// shared register when it comes back.
type alertJournal struct {
	path string

	mu sync.Mutex
	f  *os.File
}

// journalRecord is one line of the file: an alert handed over, or its outcome.
type journalRecord struct {
	Dispatch *domain.OutboxEntry `json:"dispatch,omitempty"`
	ID       string              `json:"id,omitempty"`
	Status   string              `json:"status,omitempty"`
	Attempt  int                 `json:"attempt,omitempty"`
	Error    string              `json:"error,omitempty"`
}

func journalPath(dir, schedulerName string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, schedulerName)
	return filepath.Join(dir, "alerts-"+safe+".journal")
}

// openAlertJournal opens the journal of schedulerName in dir and returns what a previous
// process left in it.
func openAlertJournal(dir, schedulerName string) (*alertJournal, []journalRecord, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("alert journal: %w", err)
	}
	path := journalPath(dir, schedulerName)
	// Path built from an operator-supplied directory and a sanitized file name.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304
	if err != nil {
		return nil, nil, fmt.Errorf("alert journal: %w", err)
	}
	left, torn, err := readJournal(f)
	if err == nil && torn {
		_, err = f.WriteString("\n") // the next record must start on its own line
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("alert journal %s: %w", path, err)
	}
	return &alertJournal{path: path, f: f}, left, nil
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
					if byID[rec.Dispatch.ID] == nil {
						order = append(order, rec.Dispatch.ID)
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

// append writes records, and waits for the disk when sync is set.
func (j *alertJournal) append(sync bool, records ...journalRecord) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i := range records {
		if err := enc.Encode(&records[i]); err != nil {
			return err
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return os.ErrClosed
	}
	if _, err := j.f.Write(buf.Bytes()); err != nil {
		return err
	}
	if sync {
		return j.f.Sync()
	}
	return nil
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
	_, err := j.f.Seek(0, io.SeekStart)
	return err
}

func (j *alertJournal) close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f != nil {
		_ = j.f.Close()
		j.f = nil
	}
}
