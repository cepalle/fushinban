// SPDX-License-Identifier: AGPL-3.0-or-later

package satellite

import (
	"errors"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestCheckResultSpool_PersistsAndReplaysOriginalTimestampsInFIFOOrder(t *testing.T) {
	dir := t.TempDir()
	sp, err := OpenCheckResultSpool(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2027, 6, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2027, 6, 1, 10, 1, 0, 0, time.UTC)

	if err := sp.Push("http://sched-1:7768", []domain.CheckResult{
		{RequestID: "r1", HostName: "dmz-web-1", ExitCode: 0, Output: "OK 1", CheckTime: t1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sp.Push("http://sched-1:7768", []domain.CheckResult{
		{RequestID: "r2", HostName: "dmz-web-1", ExitCode: 2, Output: "CRIT 2", CheckTime: t2},
	}); err != nil {
		t.Fatal(err)
	}
	if sp.Pending() != 2 {
		t.Fatalf("expected 2 pending results, got %d", sp.Pending())
	}

	// Re-open spool simulating daemon restart during outage!
	sp2, err := OpenCheckResultSpool(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if sp2.Pending() != 2 {
		t.Fatalf("expected 2 pending after restart, got %d", sp2.Pending())
	}

	// First drain fails midway (second batch fails): first is deleted, second stays intact!
	var delivered []domain.CheckResult
	n, err := sp2.Drain(func(_ string, batch []domain.CheckResult) error {
		if batch[0].RequestID == "r2" {
			return errors.New("link still down")
		}
		delivered = append(delivered, batch...)
		return nil
	})
	if err == nil || n != 1 || sp2.Pending() != 1 {
		t.Fatalf("expected partial replay n=1 pending=1, got n=%d pending=%d err=%v", n, sp2.Pending(), err)
	}

	// Second drain succeeds and preserves original CheckTime timestamps!
	n2, err := sp2.Drain(func(_ string, batch []domain.CheckResult) error {
		delivered = append(delivered, batch...)
		return nil
	})
	if err != nil || n2 != 1 || sp2.Pending() != 0 {
		t.Fatalf("expected full replay n2=1 pending=0, got n2=%d pending=%d err=%v", n2, sp2.Pending(), err)
	}
	if len(delivered) != 2 || !delivered[0].CheckTime.Equal(t1) || !delivered[1].CheckTime.Equal(t2) {
		t.Fatalf("original CheckTime timestamps not preserved in FIFO order: %+v", delivered)
	}
}
