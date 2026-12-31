// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package broker

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestLocalSyslog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	server, err := net.ListenPacket("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	brok := mustBrok(t, 1, domain.BrokStateHistory, at, domain.StateHistoryEntry{
		ObjectType: domain.ObjectHost, HostName: "web", State: "DOWN", StateType: domain.StateHard, Attempt: 3, Output: "no answer", OccurredAt: at,
	})
	mod := newLocalSyslog(path)
	if err := mod.Init(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := mod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := server.ReadFrom(buf)
	if want := fmt.Sprintf("<14>%s nagios[%d]: HOST ALERT: web;DOWN;HARD;3;no answer", at.Local().Format(time.Stamp), os.Getpid()); err != nil || string(buf[:n]) != want {
		t.Errorf("got %q (%v), want %q", buf[:n], err, want)
	}
	_ = server.Close()
	if err := mod.HandleBroks(context.Background(), []domain.Brok{brok}); err != nil {
		t.Errorf("syslog stopped: %v", err)
	}
	if err := mod.Close(); err != nil {
		t.Error(err)
	}
}
