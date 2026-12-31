// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package main

import (
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
)

func TestWindowsServiceHandler_GracefulStop(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})

	h := &windowsServiceHandler{
		runFn: func() error {
			ctx, cancel := signalContext()
			defer cancel()
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil
		},
	}

	reqs := make(chan svc.ChangeRequest, 2)
	statuses := make(chan svc.Status, 8)
	done := make(chan uint32, 1)
	go func() {
		_, code := h.Execute(nil, reqs, statuses)
		done <- code
	}()

	if st := <-statuses; st.State != svc.StartPending {
		t.Fatalf("first status = %v, want StartPending", st.State)
	}
	if st := <-statuses; st.State != svc.Running {
		t.Fatalf("second status = %v, want Running", st.State)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("service runFn did not start")
	}

	reqs <- svc.ChangeRequest{Cmd: svc.Interrogate, CurrentStatus: svc.Status{State: svc.Running}}
	if st := <-statuses; st.State != svc.Running {
		t.Fatalf("interrogate status = %v, want Running", st.State)
	}

	reqs <- svc.ChangeRequest{Cmd: svc.Stop}
	if st := <-statuses; st.State != svc.StopPending {
		t.Fatalf("stop status = %v, want StopPending", st.State)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("signalContext was not canceled on svc.Stop")
	}
	if code := <-done; code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}
