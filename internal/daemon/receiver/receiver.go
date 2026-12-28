// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
)

// Options configures a Receiver daemon.
type Options struct {
	Name    string
	Realm   string
	Address string
	Port    int
	Token   string
	TLS     rpc.TLSConfig
	Version string
	Clock   clock.Clock
	Logger  *slog.Logger
}

// Daemon implements the Shinken Receiver role: accepts passive check results
// and external commands and routes them to the owning Scheduler.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	client    *rpc.Client
	startedAt time.Time

	mu         sync.RWMutex
	active     bool
	configHash string
	schedulers []rpc.PeerEndpoint
	hostRoutes map[string]string

	received atomic.Int64
	errors   atomic.Int64
}

func New(opts Options) *Daemon {
	if opts.Clock == nil {
		opts.Clock = clock.RealClock{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Realm == "" {
		opts.Realm = "All"
	}
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "receiver")
	client := rpc.NewClient(opts.Token, 10*time.Second)
	if opts.TLS.Enabled() {
		if c, err := rpc.NewClientWithTLS(opts.Token, 10*time.Second, opts.TLS); err != nil {
			logger.Error("failed to initialize RPC TLS client, falling back to plain client", "err", err)
		} else {
			client = c
		}
	}
	return &Daemon{
		opts:       opts,
		clk:        opts.Clock,
		logger:     logger,
		client:     client,
		startedAt:  opts.Clock.Now(),
		hostRoutes: make(map[string]string),
	}
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rpc/ping", d.handlePing)
	mux.HandleFunc("POST /rpc/config", d.handlePushConfig)
	mux.HandleFunc("POST /rpc/passive", d.handlePassive)
	mux.HandleFunc("POST /rpc/command", d.handleCommand)
	mux.HandleFunc("POST /passive/check", d.handlePassive)
	mux.HandleFunc("POST /passive/batch", d.handlePassiveBatch)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

// SubmitPassive routes a passive check to the Scheduler owning req.HostName.
func (d *Daemon) SubmitPassive(ctx context.Context, req rpc.PassiveCheckRequest) error {
	url, err := d.routeHost(req.HostName)
	if err != nil {
		d.errors.Add(1)
		return err
	}
	if err := d.client.SubmitPassive(ctx, url, req); err != nil {
		d.errors.Add(1)
		return err
	}
	d.received.Add(1)
	return nil
}

// ForwardCommand routes an ExternalCommand to the Scheduler owning cmd.HostName.
func (d *Daemon) ForwardCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	url, err := d.routeHost(cmd.HostName)
	if err != nil {
		d.errors.Add(1)
		return err
	}
	if err := d.client.SendCommand(ctx, url, cmd); err != nil {
		d.errors.Add(1)
		return err
	}
	return nil
}

func (d *Daemon) routeHost(hostName string) (string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if url, ok := d.hostRoutes[hostName]; ok && url != "" {
		return url, nil
	}
	for _, s := range d.schedulers {
		if s.Active {
			return s.BaseURL(), nil
		}
	}
	return "", fmt.Errorf("no active scheduler available for host %q", hostName)
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleReceiver,
		Realm:         d.opts.Realm,
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Active:        d.active,
		Healthy:       true,
		ConfigHash:    d.configHash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			PassiveReceived: d.received.Load(),
			Errors:          d.errors.Load(),
		},
	}
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{Info: info, ConfigHash: info.ConfigHash, Stats: info.Stats})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	d.mu.Lock()
	d.active = req.Active
	d.configHash = req.ConfigHash
	d.schedulers = req.Peers.Schedulers
	if req.Peers.HostRoutes != nil {
		d.hostRoutes = req.Peers.HostRoutes
	}
	d.mu.Unlock()
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handlePassive(w http.ResponseWriter, r *http.Request) {
	var req rpc.PassiveCheckRequest
	if err := rpc.DecodeJSON(r, &req); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := d.SubmitPassive(r.Context(), req); err != nil {
		rpc.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handlePassiveBatch(w http.ResponseWriter, r *http.Request) {
	var reqs []rpc.PassiveCheckRequest
	if err := rpc.DecodeJSON(r, &reqs); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	accepted := 0
	for _, req := range reqs {
		if err := d.SubmitPassive(r.Context(), req); err == nil {
			accepted++
		}
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]int{"accepted": accepted, "total": len(reqs)})
}

func (d *Daemon) handleCommand(w http.ResponseWriter, r *http.Request) {
	var cmd domain.ExternalCommand
	if err := rpc.DecodeJSON(r, &cmd); err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := d.ForwardCommand(r.Context(), cmd); err != nil {
		rpc.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
