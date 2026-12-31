// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestShutdownCommand(t *testing.T) {
	stopped := make(chan struct{}, 4)
	d := newEpochArbiter(t, func(o *Options) { o.Stop = func() { stopped <- struct{}{} } })
	d.mu.Lock()
	d.active = true
	d.mu.Unlock()
	send := func(cmd domain.ExternalCommand) int {
		t.Helper()
		body, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		d.handleCommand(rec, httptest.NewRequest(http.MethodPost, "/rpc/command", bytes.NewReader(body)))
		return rec.Code
	}
	stops := func() bool {
		select {
		case <-stopped:
			return true
		case <-time.After(stopDelay + 500*time.Millisecond):
			return false
		}
	}

	// A command left in the command file must not stop each new start of the program.
	old := domain.ExternalCommand{Kind: domain.CmdShutdownProgram, Timestamp: d.startedAt.Add(-time.Minute)}
	if code := send(old); code != http.StatusOK || stops() {
		t.Errorf("a command older than the program: status %d", code)
	}
	if code := send(domain.ExternalCommand{Kind: domain.CmdShutdownProgram, Timestamp: d.clk.Now()}); code != http.StatusOK || len(stopped) > 0 {
		t.Errorf("status %d, stopped before answering: %v", code, len(stopped) > 0)
	}
	if !stops() {
		t.Error("the program goes on")
	}

	d.opts.Stop = nil
	if code := send(domain.ExternalCommand{Kind: domain.CmdShutdownProgram}); code != http.StatusUnprocessableEntity {
		t.Errorf("separate daemons: status %d", code)
	}
}
