// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/nsca"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/textenc"
)

// Options configures a Receiver daemon.
type Options struct {
	Name           string
	Realm          string
	Address        string
	Port           int
	Token          string
	TLS            rpc.TLSConfig
	Version        string
	NSCAAddr       string
	NSCAPassword   string
	NSCAEncryption int
	CommandFile    string
	Clock          clock.Clock
	Logger         *slog.Logger
}

type routingSnapshot struct {
	hostRoutes    map[string]string
	activeScheds  []string
	fallbackSched string
}

// Daemon implements the Shinken Receiver role: accepts passive check results
// and external commands (HTTP, NSCA v3 binary TCP, and Nagios command pipe/file)
// and routes them to the owning Scheduler using a lock-free routing table.
type Daemon struct {
	opts      Options
	clk       clock.Clock
	logger    *slog.Logger
	client    *rpc.Client
	startedAt time.Time

	mu            sync.RWMutex
	active        bool
	configHash    string
	schedulers    []rpc.PeerEndpoint
	hostRoutes    map[string]string
	nscaBoundAddr string
	routes        atomic.Pointer[routingSnapshot]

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
	mux.HandleFunc("POST /command/raw", d.handleRawCommand)
	return rpc.AuthMiddleware(d.opts.Token, mux)
}

// NSCAAddr returns the bound TCP address of the running NSCA v3 server, or empty if disabled.
func (d *Daemon) NSCAAddr() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.nscaBoundAddr
}

// Run starts optional background ingestion listeners (NSCA v3 TCP server and/or
// Nagios command-file polling watcher) until ctx is canceled.
func (d *Daemon) Run(ctx context.Context) error {
	if d.opts.NSCAAddr == "" && d.opts.CommandFile == "" {
		<-ctx.Done()
		return nil
	}

	g, gCtx := errgroup.WithContext(ctx)
	if d.opts.NSCAAddr != "" {
		lc := &net.ListenConfig{}
		ln, err := lc.Listen(gCtx, "tcp", d.opts.NSCAAddr)
		if err != nil {
			return fmt.Errorf("receiver nsca listen %s: %w", d.opts.NSCAAddr, err)
		}
		d.mu.Lock()
		d.nscaBoundAddr = ln.Addr().String()
		d.mu.Unlock()
		d.logger.Info("receiver NSCA v3 listener started", "addr", ln.Addr().String(), "encryption", d.opts.NSCAEncryption)

		nscaSrv := &nsca.Server{
			ListenAddr: d.opts.NSCAAddr,
			Password:   d.opts.NSCAPassword,
			Encryption: d.opts.NSCAEncryption,
			Logger:     d.logger,
			OnCheck: func(checkCtx context.Context, pkt nsca.Packet) error {
				output, _, perfRaw, _ := perfdata.SplitOutput(pkt.PluginOutput)
				return d.SubmitPassive(checkCtx, rpc.PassiveCheckRequest{
					HostName:    pkt.HostName,
					ServiceDesc: pkt.ServiceDesc,
					ExitCode:    pkt.ReturnCode,
					Output:      output,
					PerfdataRaw: perfRaw,
					Author:      "nsca",
				})
			},
		}
		g.Go(func() error {
			return nscaSrv.Serve(gCtx, ln)
		})
	}

	if d.opts.CommandFile != "" {
		g.Go(func() error {
			return d.watchCommandFile(gCtx, d.opts.CommandFile)
		})
	}

	return g.Wait()
}

func (d *Daemon) watchCommandFile(ctx context.Context, filePath string) error {
	d.logger.Info("receiver command file watcher started", "path", filePath)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			d.pollCommandFile(ctx, filePath)
		}
	}
}

func (d *Daemon) pollCommandFile(ctx context.Context, filePath string) {
	info, err := os.Stat(filePath)
	if err != nil {
		return
	}
	if info.IsDir() || info.Size() == 0 {
		return
	}
	f, err := os.OpenFile(filePath, os.O_RDWR, 0)
	if err != nil {
		return
	}
	data, readErr := io.ReadAll(io.LimitReader(f, 4<<20))
	if readErr == nil && len(data) > 0 {
		_ = f.Truncate(0)
		_, _ = f.Seek(0, 0)
	}
	_ = f.Close()
	if readErr != nil || len(data) == 0 {
		return
	}

	decoded := textenc.DecodeBytes(data)
	scanner := bufio.NewScanner(strings.NewReader(decoded))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cmd, err := config.ParseExternalCommand(line, "cmdfile")
		if err != nil {
			d.errors.Add(1)
			d.logger.Warn("invalid command file line", "line", line, "err", err)
			continue
		}
		if err := d.ForwardCommand(ctx, cmd); err != nil {
			d.logger.Warn("forward command file entry failed", "kind", cmd.Kind, "err", err)
		}
	}
	if err := scanner.Err(); err != nil {
		d.errors.Add(1)
		d.logger.Warn("command file scan error", "err", err)
	}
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

// ForwardCommand routes an ExternalCommand to the Scheduler owning cmd.HostName,
// or concurrently to all active Schedulers for global commands such as contact downtimes.
func (d *Daemon) ForwardCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	if cmd.Kind == domain.CmdScheduleContactDowntime || cmd.Kind == domain.CmdCancelContactDowntime {
		urls := d.activeSchedulerURLs()
		if len(urls) == 0 {
			d.errors.Add(1)
			return fmt.Errorf("no active scheduler available")
		}
		var (
			mu   sync.Mutex
			errs []error
			g    errgroup.Group
		)
		g.SetLimit(16)
		for _, u := range urls {
			targetURL := u
			g.Go(func() error {
				if err := d.client.SendCommand(ctx, targetURL, cmd); err != nil {
					d.errors.Add(1)
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
				return nil
			})
		}
		_ = g.Wait()
		return errors.Join(errs...)
	}

	url, err := d.routeHost(cmd.HostName)
	if err != nil {
		d.errors.Add(1)
		return err
	}
	if err := d.client.SendCommand(ctx, url, cmd); err != nil {
		d.errors.Add(1)
		return err
	}
	if cmd.Kind == domain.CmdPassiveCheckResult {
		d.received.Add(1)
	}
	return nil
}

func (d *Daemon) activeSchedulerURLs() []string {
	if snap := d.routes.Load(); snap != nil {
		return snap.activeScheds
	}
	return nil
}

func (d *Daemon) routeHost(hostName string) (string, error) {
	if snap := d.routes.Load(); snap != nil {
		if url, ok := snap.hostRoutes[hostName]; ok && url != "" {
			return url, nil
		}
		if snap.fallbackSched != "" {
			return snap.fallbackSched, nil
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
	routesCopy := make(map[string]string, len(d.hostRoutes))
	for k, v := range d.hostRoutes {
		routesCopy[k] = v
	}
	seen := make(map[string]struct{}, len(d.schedulers))
	activeURLs := make([]string, 0, len(d.schedulers))
	for _, s := range d.schedulers {
		if !s.Active {
			continue
		}
		u := s.BaseURL()
		if u != "" {
			if _, ok := seen[u]; !ok {
				seen[u] = struct{}{}
				activeURLs = append(activeURLs, u)
			}
		}
	}
	snap := &routingSnapshot{
		hostRoutes:   routesCopy,
		activeScheds: activeURLs,
	}
	if len(activeURLs) > 0 {
		snap.fallbackSched = activeURLs[0]
	}
	d.routes.Store(snap)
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
	if len(reqs) <= 2 {
		accepted := 0
		for _, req := range reqs {
			if err := d.SubmitPassive(r.Context(), req); err == nil {
				accepted++
			}
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]int{"accepted": accepted, "total": len(reqs)})
		return
	}

	var accepted atomic.Int64
	var g errgroup.Group
	g.SetLimit(16)
	for _, req := range reqs {
		item := req
		g.Go(func() error {
			if err := d.SubmitPassive(r.Context(), item); err == nil {
				accepted.Add(1)
			}
			return nil
		})
	}
	_ = g.Wait()
	rpc.WriteJSON(w, http.StatusOK, map[string]int{"accepted": int(accepted.Load()), "total": len(reqs)})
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

func (d *Daemon) handleRawCommand(w http.ResponseWriter, r *http.Request) {
	defer func() { _ = r.Body.Close() }()
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	var lines []string
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	trimmedBody := bytes.TrimSpace(rawBody)
	if strings.HasPrefix(ct, "application/json") || (ct == "" && bytes.HasPrefix(trimmedBody, []byte("{"))) {
		var payload struct {
			Command  string   `json:"command"`
			Commands []string `json:"commands"`
		}
		if err := json.Unmarshal(trimmedBody, &payload); err != nil {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid json payload: %v", err)})
			return
		}
		if payload.Command != "" {
			lines = append(lines, strings.Split(strings.ReplaceAll(payload.Command, "\r\n", "\n"), "\n")...)
		}
		for _, c := range payload.Commands {
			lines = append(lines, strings.Split(strings.ReplaceAll(c, "\r\n", "\n"), "\n")...)
		}
	} else {
		decodedBody := textenc.DecodeHTTPBody(rawBody, r.Header.Get("Content-Type"))
		lines = strings.Split(strings.ReplaceAll(decodedBody, "\r\n", "\n"), "\n")
	}

	var cmds []domain.ExternalCommand
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cmd, err := config.ParseExternalCommand(line, "receiver")
		if err != nil {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		cmds = append(cmds, cmd)
	}
	if len(cmds) == 0 {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "no external commands provided"})
		return
	}

	for _, cmd := range cmds {
		if err := d.ForwardCommand(r.Context(), cmd); err != nil {
			rpc.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "accepted": len(cmds)})
}
