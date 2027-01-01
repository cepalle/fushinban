// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/sys/windows/svc"
)

var (
	winSvcMu  sync.RWMutex
	winSvcCtx context.Context
)

func setServiceContext(ctx context.Context) {
	winSvcMu.Lock()
	winSvcCtx = ctx
	winSvcMu.Unlock()
}

func clearServiceContext() {
	winSvcMu.Lock()
	winSvcCtx = nil
	winSvcMu.Unlock()
}

func serviceStopContext() (context.Context, context.CancelFunc) {
	winSvcMu.RLock()
	parent := winSvcCtx
	winSvcMu.RUnlock()
	if parent != nil {
		return context.WithCancel(parent)
	}
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// runAsWindowsServiceIfNeeded detects whether the process was started by the Windows Service
// Control Manager (SCM). When it was, it runs the requested subcommand inside an SCM service loop
// so `sc.exe stop` / system shutdown trigger a graceful Fushinban drain.
func runAsWindowsServiceIfNeeded(args []string, stdout, stderr io.Writer) (bool, error) {
	inService, err := svc.IsWindowsService()
	if err != nil || !inService {
		return false, nil //nolint:nilerr // if SCM probing fails, fall back to interactive CLI execution
	}
	handler := &windowsServiceHandler{
		runFn: func() error {
			return run(args, stdout, stderr)
		},
	}
	if err := svc.Run("fushinban", handler); err != nil {
		return true, err
	}
	return true, handler.runErr
}

type windowsServiceHandler struct {
	runFn  func() error
	runErr error
}

func (h *windowsServiceHandler) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	s <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	setServiceContext(ctx)
	defer func() {
		cancel()
		clearServiceContext()
	}()

	done := make(chan error, 1)
	go func() {
		done <- h.runFn()
	}()

	s <- svc.Status{State: svc.Running, Accepts: accepted}

	for {
		select {
		case err := <-done:
			h.runErr = err
			s <- svc.Status{State: svc.StopPending}
			if err != nil {
				return false, 1
			}
			return false, 0
		case req := <-r:
			switch req.Cmd {
			case svc.Interrogate:
				s <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				s <- svc.Status{State: svc.StopPending}
				cancel()
				h.runErr = <-done
				if h.runErr != nil {
					return false, 1
				}
				return false, 0
			default:
			}
		}
	}
}
