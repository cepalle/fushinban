// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/extcmd"
	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/nsca"
	"github.com/cepalle/fushinban/internal/perfdata"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/snmptrap"
	"github.com/cepalle/fushinban/internal/textenc"
)

const (
	defaultMaxConcurrentForwards       = 64
	fifoIdleRetryDelay                 = 50 * time.Millisecond
	fifoSpillRetryInterval             = 500 * time.Millisecond
	fifoReplacedInterval               = time.Second
	maxRawCommandBytes           int64 = 4 << 20
	maxRawCommandLines                 = 500
	maxSpoolLineBytes                  = 1 << 20
	defaultMaxDeadLetterBytes    int64 = 10 << 20
	deadLetterFlushBatch               = 64
	deadLetterSuffix                   = ".deadletter"
)

var errReceiverStandby = errors.New("receiver is in standby mode")

// Options configures a Receiver daemon.
type Options struct {
	Name                  string
	Realm                 string
	Address               string
	Port                  int
	Token                 string
	TLS                   rpc.TLSConfig
	AuthOptions           rpc.AuthOptions
	Version               string
	NSCAAddr              string
	NSCAPassword          string
	NSCAEncryption        int
	NSCAAllowedCIDRs      []netip.Prefix
	NSCATLSConfig         *tls.Config
	LegacyStaticXORIV     bool
	CommandFile           string
	CheckResultPath       string
	SNMPTraps             SNMPTrapOptions
	MaxConcurrentForwards int
	Clock                 clock.Clock
	Logger                *slog.Logger
}

// Daemon implements the Fushinban Receiver role: accepts passive check results
// and external commands (HTTP, NSCA v3 binary TCP, and Nagios command pipe/file)
// and routes them to the owning Scheduler using a lock-free routing table.
type Daemon struct {
	opts               Options
	clk                clock.Clock
	logger             *slog.Logger
	client             *rpc.Client
	startedAt          time.Time
	batchSem           chan struct{}
	spoolMu            sync.Mutex
	maxDeadLetterBytes int64

	mu             sync.RWMutex
	active         atomic.Bool
	configHash     string
	leaderEpoch    atomic.Int64
	schedulerEpoch atomic.Int64
	schedulers     []rpc.PeerEndpoint
	hostRoutes     map[string]string
	arbiters       []string      // the active one first
	maxResultAge   time.Duration // zero keeps files whatever their age
	files          watchedFiles
	filesChanged   chan struct{}
	nscaBoundAddr  string
	routes         atomic.Pointer[routingSnapshot]
	nscaSrv        atomic.Pointer[nsca.Server]
	trapRules      atomic.Pointer[snmptrap.Rules]
	trapBoundAddr  atomic.Pointer[string]
	trapLoggedAt   atomic.Int64
	traps          trapStats

	spoolSeq atomic.Uint64
	received atomic.Int64
	errors   atomic.Int64
}

func New(opts Options) (*Daemon, error) {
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
	if opts.MaxConcurrentForwards <= 0 {
		opts.MaxConcurrentForwards = max(defaultMaxConcurrentForwards, memlimit.Plugins())
	}
	if err := checkTrapOptions(&opts.SNMPTraps); err != nil {
		return nil, err
	}
	logger := opts.Logger.With("daemon", opts.Name, "role", "receiver")

	// Fail closed when TLS is configured but cannot be initialized.
	clientToken := rpc.TokenForRole(opts.AuthOptions.RoleTokens, string(domain.RoleReceiver), opts.Token)
	client, err := rpc.NewClientWithOptions(rpc.ClientOptions{
		Token:        clientToken,
		Timeout:      10 * time.Second,
		TLS:          opts.TLS,
		Role:         string(domain.RoleReceiver),
		GzipRequests: true,
	})
	if err != nil {
		return nil, fmt.Errorf("receiver rpc tls client: %w", err)
	}

	d := &Daemon{
		opts:               opts,
		clk:                opts.Clock,
		logger:             logger,
		client:             client,
		startedAt:          opts.Clock.Now(),
		batchSem:           make(chan struct{}, opts.MaxConcurrentForwards),
		maxDeadLetterBytes: defaultMaxDeadLetterBytes,
		hostRoutes:         make(map[string]string),
		maxResultAge:       defaultMaxCheckResultFileAge,
		files:              watchedFiles{command: opts.CommandFile, checkResults: opts.CheckResultPath},
		filesChanged:       make(chan struct{}, 1),
	}
	d.active.Store(true) // default active at boot until explicitly placed on standby via PushConfig
	return d, nil
}

func (d *Daemon) isActive() bool {
	return d.active.Load()
}

func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	arbiterOnly := []string{string(domain.RoleArbiter)}
	ingestRoles := []string{string(domain.RoleBroker), string(domain.RoleReceiver), string(domain.RoleArbiter)}

	rpc.RegisterHealthEndpoints(mux, nil)
	mux.Handle("GET /rpc/ping", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions)(http.HandlerFunc(d.handlePing)))
	mux.Handle("GET /metrics", rpc.MetricsHandler(d.opts.Token, d.opts.AuthOptions, d.Info))
	mux.Handle("POST /rpc/config", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, arbiterOnly...)(http.HandlerFunc(d.handlePushConfig)))
	mux.Handle("POST /rpc/passive", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, ingestRoles...)(http.HandlerFunc(d.handlePassive)))
	mux.Handle("POST /rpc/command", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, ingestRoles...)(http.HandlerFunc(d.handleCommand)))
	mux.Handle("POST /passive/check", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, ingestRoles...)(http.HandlerFunc(d.handlePassive)))
	mux.Handle("POST /passive/batch", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, ingestRoles...)(http.HandlerFunc(d.handlePassiveBatch)))
	mux.Handle("POST /command/raw", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, ingestRoles...)(http.HandlerFunc(d.handleRawCommand)))
	mux.Handle("POST /push_check_result", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, ingestRoles...)(d.handleWSArbiterPush(false)))
	mux.Handle("POST /push_host_status", rpc.DaemonAuthMiddleware(d.opts.Token, d.opts.AuthOptions, ingestRoles...)(d.handleWSArbiterPush(true)))
	return rpc.RequestIDMiddleware(mux)
}

// NSCAAddr returns the bound TCP address of the running NSCA v3 server, or empty if disabled.
func (d *Daemon) NSCAAddr() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.nscaBoundAddr
}

// NSCAStats returns the live NSCA v3 server counters and true when an NSCA
// server has been started on this Receiver daemon.
func (d *Daemon) NSCAStats() (nsca.Stats, bool) {
	srv := d.nscaSrv.Load()
	if srv == nil {
		return nsca.Stats{}, false
	}
	return srv.Stats(), true
}

// Run starts optional background ingestion listeners (NSCA v3 TCP server and/or
// Nagios command-file polling/FIFO watcher) until ctx is canceled.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.client.CloseIdleConnections()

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
			ListenAddr:        d.opts.NSCAAddr,
			Password:          d.opts.NSCAPassword,
			Encryption:        d.opts.NSCAEncryption,
			AllowedCIDRs:      append([]netip.Prefix(nil), d.opts.NSCAAllowedCIDRs...),
			TLSConfig:         d.opts.NSCATLSConfig,
			LegacyStaticXORIV: d.opts.LegacyStaticXORIV,
			Logger:            d.logger,
			OnCheck: func(checkCtx context.Context, pkt nsca.Packet) error {
				if !d.isActive() {
					return errReceiverStandby
				}
				output, longOutput, perfRaw, _ := perfdata.SplitOutput(pkt.PluginOutput)
				return d.SubmitPassive(checkCtx, rpc.PassiveCheckRequest{
					HostName:    pkt.HostName,
					ServiceDesc: pkt.ServiceDesc,
					ExitCode:    pkt.ReturnCode,
					Output:      output,
					LongOutput:  longOutput,
					PerfdataRaw: perfRaw,
					Author:      "nsca",
				})
			},
		}
		d.nscaSrv.Store(nscaSrv)
		g.Go(func() error {
			return nscaSrv.Serve(gCtx, ln)
		})
	}

	if d.opts.SNMPTraps.Addr != "" {
		serve, err := d.listenSNMPTraps(gCtx)
		if err != nil {
			return err
		}
		g.Go(func() error { return serve(gCtx) })
	}

	g.Go(func() error {
		d.watchFiles(gCtx)
		return nil
	})
	return g.Wait()
}

func (d *Daemon) watchCommandFile(ctx context.Context, filePath string) {
	d.logger.Info("receiver command file watcher started", "path", filePath)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var made os.FileInfo
	defer func() {
		// Remove a FIFO we created (without a reader, writers would wait forever), or an
		// empty placeholder file on systems without FIFOs. Never remove a non-empty regular
		// file so commands written right before shutdown are preserved for the next start.
		if now, err := os.Lstat(filePath); err == nil && made != nil && os.SameFile(made, now) {
			if now.Mode()&os.ModeNamedPipe != 0 || now.Size() == 0 {
				_ = os.Remove(filePath)
			}
		}
	}()

	// Process immediately on startup (handles existing FIFO or leftover .processing files).
	made = cmp.Or(d.ensureCommandFIFO(filePath), made)
	d.pollCommandFile(ctx, filePath)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			made = cmp.Or(d.ensureCommandFIFO(filePath), made)
			d.pollCommandFile(ctx, filePath)
		}
	}
}

// ensureCommandFIFO creates the command file when there is none, and returns what it created.
// On Unix it creates a POSIX FIFO so several programs can write concurrently without losing
// commands. On systems without FIFOs (e.g. Windows), it creates an empty regular file so scripts
// checking that command_file exists can append to it immediately.
func (d *Daemon) ensureCommandFIFO(filePath string) os.FileInfo {
	if !d.isActive() {
		return nil
	}
	if _, err := os.Lstat(filePath); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := makeFIFO(filePath); err != nil {
		if !errors.Is(err, errors.ErrUnsupported) {
			d.logger.Debug("the command file is a regular file", "path", filePath, "err", err)
			return nil
		}
		if mkErr := os.MkdirAll(filepath.Dir(filePath), 0o750); mkErr != nil {
			d.logger.Debug("create command file parent dir failed", "path", filePath, "err", mkErr)
			return nil
		}
		f, openErr := os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- administrator-configured command_file
		if openErr != nil {
			if !errors.Is(openErr, os.ErrExist) {
				d.logger.Debug("create empty command file failed", "path", filePath, "err", openErr)
			}
			return nil
		}
		_ = f.Close()
	}
	info, err := os.Lstat(filePath)
	if err != nil {
		return nil
	}
	return info
}

func (d *Daemon) retryProcessingFiles(ctx context.Context, filePath string) {
	d.spoolMu.Lock()
	defer d.spoolMu.Unlock()
	for _, procPath := range findProcessingFiles(filePath) {
		if ctx.Err() != nil || !d.isActive() {
			return
		}
		d.processSpoolFile(ctx, procPath)
	}
}

func (d *Daemon) pollCommandFile(ctx context.Context, filePath string) {
	if ctx.Err() != nil || !d.isActive() {
		return
	}

	// 1. Pick up and retry any leftover .processing spool files from prior failed attempts,
	// FIFO spills, or crashes before reading new input.
	d.retryProcessingFiles(ctx, filePath)
	if ctx.Err() != nil || !d.isActive() {
		return
	}

	// POSIX FIFOs always report Size() == 0 and must be streamed continuously,
	// never gated on Size() == 0 or renamed.
	if info, err := os.Stat(filePath); err == nil && !info.IsDir() && info.Mode()&os.ModeNamedPipe != 0 {
		d.streamCommandFIFO(ctx, filePath)
		return
	}

	// 2. Atomically claim the current regular spool file by renaming it to a .processing file.
	d.spoolMu.Lock()
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() {
		d.spoolMu.Unlock()
		return
	}
	if info.Mode()&os.ModeNamedPipe != 0 {
		d.spoolMu.Unlock()
		d.streamCommandFIFO(ctx, filePath)
		return
	}
	if info.Size() == 0 {
		d.spoolMu.Unlock()
		return
	}

	procPath := d.nextProcessingPath(filePath)
	if err := os.Rename(filePath, procPath); err != nil {
		d.spoolMu.Unlock()
		if !errors.Is(err, os.ErrNotExist) {
			d.logger.Debug("command file rename deferred", "path", filePath, "err", err)
		}
		return
	}
	d.processSpoolFile(ctx, procPath)
	d.spoolMu.Unlock()
}

func (d *Daemon) streamCommandFIFO(ctx context.Context, filePath string) {
	retryStop := make(chan struct{})
	retryDone := make(chan struct{})
	go func() {
		defer close(retryDone)
		ticker := time.NewTicker(fifoSpillRetryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-retryStop:
				return
			case <-ticker.C:
				if d.isActive() {
					d.retryProcessingFiles(ctx, filePath)
				}
			}
		}
	}()
	defer func() {
		close(retryStop)
		<-retryDone
	}()

	for ctx.Err() == nil {
		if !d.isActive() {
			return
		}
		d.retryProcessingFiles(ctx, filePath)
		if ctx.Err() != nil || !d.isActive() {
			return
		}
		info, err := os.Stat(filePath)
		if err != nil || info.IsDir() || info.Mode()&os.ModeNamedPipe == 0 {
			return
		}
		f, err := openFIFOForRead(filePath)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(fifoIdleRetryDelay):
			}
			continue
		}

		var closeOnce sync.Once
		closeFile := func() {
			closeOnce.Do(func() {
				_ = f.SetReadDeadline(time.Now())
				_ = f.Close()
			})
		}

		readDone := make(chan struct{})
		bridgeDone := make(chan struct{})
		go func() {
			defer close(bridgeDone)
			ticker := time.NewTicker(fifoReplacedInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					closeFile()
					return
				case <-readDone:
					return
				case <-ticker.C:
					// A program may put its own file in place of the FIFO.
					if now, err := os.Stat(filePath); err != nil || !os.SameFile(info, now) {
						closeFile()
						return
					}
				}
			}
		}()

		readAny, scanErr := d.consumeCommandStream(ctx, f)
		close(readDone)
		<-bridgeDone
		closeFile()

		if ctx.Err() != nil {
			return
		}
		if scanErr != nil && !errors.Is(scanErr, os.ErrClosed) && !errors.Is(scanErr, os.ErrDeadlineExceeded) {
			d.logger.Warn("command FIFO read error", "path", filePath, "err", scanErr)
		}
		if !readAny || scanErr != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(fifoIdleRetryDelay):
			}
		}
	}
}

func (d *Daemon) spillFIFOCommand(line string) {
	cmdFile := strings.TrimSpace(d.commandFile())
	if cmdFile == "" {
		return
	}
	d.spoolMu.Lock()
	defer d.spoolMu.Unlock()
	procPath := d.nextProcessingPath(cmdFile)
	if err := atomicWriteFile(procPath, []byte(line+"\n"), 0o600); err != nil {
		d.errors.Add(1)
		d.logger.Warn("failed to spill command line to processing spool", "path", procPath, "err", err)
	}
}

func (d *Daemon) deadLetterLimit() int64 {
	if d.maxDeadLetterBytes > 0 {
		return d.maxDeadLetterBytes
	}
	return defaultMaxDeadLetterBytes
}

func (d *Daemon) deadLetterPipeLine(line, reason string) {
	if cmdFile := strings.TrimSpace(d.commandFile()); cmdFile != "" {
		if dlErr := appendDeadLetterFileWithLimit(cmdFile+deadLetterSuffix, []string{line}, d.deadLetterLimit()); dlErr != nil {
			d.logger.Warn("failed to dead-letter "+reason+" command pipe line", "err", dlErr)
		}
	}
}

func (d *Daemon) consumeCommandStream(ctx context.Context, r io.Reader) (bool, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxSpoolLineBytes)
	readAny := false
	firstLine := true
	for {
		if ctx.Err() != nil || !d.isActive() {
			return readAny, nil //nolint:nilerr // clean shutdown or standby pause
		}
		if !scanner.Scan() {
			break
		}
		readAny = true
		line, ok := normalizeCommandLine(scanner.Bytes(), firstLine)
		firstLine = false
		if !ok {
			continue
		}
		if ctx.Err() != nil || !d.isActive() {
			d.spillFIFOCommand(line)
			return readAny, nil //nolint:nilerr // line safely spilled to disk on shutdown or deactivation
		}
		cmd, err := extcmd.ParseExternalCommand(line, "cmdfile")
		if err != nil {
			d.errors.Add(1)
			d.logger.Warn("invalid command pipe line", "line", line, "err", err)
			d.deadLetterPipeLine(line, "invalid")
			continue
		}
		if cmd.Kind == domain.CmdProcessFile {
			if err := d.includeCommandFile(cmd); err != nil {
				d.errors.Add(1)
				d.logger.Warn("command pipe entry refused", "err", err)
				d.deadLetterPipeLine(line, "refused")
			}
			continue
		}
		fwdErr := d.ForwardCommand(ctx, cmd)
		switch classifyCommandError(fwdErr) {
		case dispositionOK:
		case dispositionDeadLetter:
			d.logger.Warn("permanent 4xx forwarding command pipe entry; dead-lettering", "kind", cmd.Kind, "err", fwdErr)
			d.deadLetterPipeLine(line, "rejected")
		case dispositionRetry:
			if ctx.Err() == nil {
				d.logger.Warn("forward command pipe entry failed; spilling to processing spool", "kind", cmd.Kind, "err", fwdErr)
			}
			d.spillFIFOCommand(line)
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return readAny, nil //nolint:nilerr // scanner interrupted by intentional context cancellation
		}
		return readAny, err
	}
	return readAny, nil
}

func (d *Daemon) processSpoolFile(ctx context.Context, procPath string) {
	f, err := os.Open(procPath) // #nosec G304 -- procPath is a spool file derived from configured CommandFile
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.logger.Warn("open command spool file failed", "path", procPath, "err", err)
		}
		return
	}
	fileClosed := false
	closeInput := func() {
		if !fileClosed {
			fileClosed = true
			_ = f.Close()
		}
	}
	defer closeInput()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxSpoolLineBytes)

	var (
		retryFile       *os.File
		retryPath       string
		retryWriter     *bufio.Writer
		failedCount     int
		retryWriteErr   error
		deadLetterLines []string
		firstLine       = true
	)
	cleanupRetry := func() {
		if retryFile != nil {
			_ = retryFile.Close()
			retryFile = nil
			retryWriter = nil
		}
		if retryPath != "" {
			if rmErr := os.Remove(retryPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				d.logger.Warn("failed to remove staged command retry file", "path", retryPath, "err", rmErr)
			}
			retryPath = ""
		}
	}
	defer cleanupRetry()

	writeFailedLine := func(line string) {
		if retryWriteErr != nil {
			return
		}
		if retryFile == nil {
			tmp, tmpErr := os.CreateTemp(filepath.Dir(procPath), ".fushinban-retry-*.tmp")
			if tmpErr != nil {
				retryWriteErr = tmpErr
				return
			}
			retryFile = tmp
			retryPath = tmp.Name()
			retryWriter = bufio.NewWriterSize(tmp, 32*1024)
		}
		if _, wErr := retryWriter.WriteString(line + "\n"); wErr != nil {
			retryWriteErr = wErr
			return
		}
		failedCount++
	}

	dlPath := procPath + deadLetterSuffix
	dlLimit := d.deadLetterLimit()
	flushDeadLetters := func() {
		if len(deadLetterLines) == 0 {
			return
		}
		if dlErr := appendDeadLetterFileWithLimit(dlPath, deadLetterLines, dlLimit); dlErr != nil {
			d.errors.Add(1)
			d.logger.Warn("failed to append command dead-letter file", "path", dlPath, "err", dlErr)
			for _, dlLine := range deadLetterLines {
				writeFailedLine(dlLine)
			}
		}
		deadLetterLines = deadLetterLines[:0]
	}

	queueDeadLetter := func(line string) {
		deadLetterLines = append(deadLetterLines, line)
		if len(deadLetterLines) >= deadLetterFlushBatch {
			flushDeadLetters()
		}
	}

	for scanner.Scan() {
		line, cmd, skip, parseErr := parseCommandLine(scanner.Bytes(), firstLine, "cmdfile")
		firstLine = false
		if skip {
			continue
		}
		if parseErr != nil {
			d.errors.Add(1)
			d.logger.Warn("invalid command file line; dead-lettering", "path", procPath, "line", line, "err", parseErr)
			queueDeadLetter(line)
			continue
		}
		if ctx.Err() != nil {
			writeFailedLine(line)
			continue
		}
		if cmd.Kind == domain.CmdProcessFile {
			includeErr := errNestedProcessFile
			if bringsInOtherFiles(procPath) {
				includeErr = d.includeCommandFile(cmd)
			}
			if includeErr != nil {
				d.errors.Add(1)
				d.logger.Warn("command file entry refused; dead-lettering", "path", procPath, "err", includeErr)
				queueDeadLetter(line)
			}
			continue
		}
		fwdErr := d.ForwardCommand(ctx, cmd)
		switch classifyCommandError(fwdErr) {
		case dispositionOK:
		case dispositionDeadLetter:
			d.logger.Warn("permanent 4xx forwarding command file entry; dead-lettering",
				"path", procPath, "kind", cmd.Kind, "err", fwdErr)
			queueDeadLetter(line)
		case dispositionRetry:
			d.logger.Warn("forward command file entry failed, retaining for retry",
				"path", procPath, "kind", cmd.Kind, "err", fwdErr)
			writeFailedLine(line)
		}
	}
	scanErr := scanner.Err()
	// Close source file before any rename/remove (required on Windows).
	closeInput()

	if scanErr != nil {
		d.errors.Add(1)
		cleanupRetry()
		d.logger.Warn("command file scan error; quarantining spool file", "path", procPath, "quarantine", dlPath, "err", scanErr)
		if qErr := quarantineSpoolFileWithLimit(procPath, dlPath, dlLimit); qErr != nil && !errors.Is(qErr, os.ErrNotExist) {
			d.logger.Warn("failed to quarantine command spool file", "path", procPath, "quarantine", dlPath, "err", qErr)
		}
		return
	}

	flushDeadLetters()

	if retryWriteErr != nil {
		d.errors.Add(1)
		d.logger.Warn("failed to stage failed command file entries",
			"path", procPath, "remaining", failedCount, "err", retryWriteErr)
		return
	}

	if failedCount == 0 {
		if rmErr := os.Remove(procPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			d.logger.Warn("failed to remove processed command file", "path", procPath, "err", rmErr)
		}
		return
	}

	if err := retryWriter.Flush(); err != nil {
		d.errors.Add(1)
		d.logger.Warn("failed to flush failed command file entries", "path", procPath, "err", err)
		return
	}
	if err := retryFile.Chmod(0o600); err != nil {
		d.errors.Add(1)
		d.logger.Warn("failed to chmod staged command file", "path", procPath, "err", err)
		return
	}
	if err := retryFile.Sync(); err != nil {
		d.errors.Add(1)
		d.logger.Warn("failed to sync staged command file", "path", procPath, "err", err)
		return
	}
	if err := retryFile.Close(); err != nil {
		retryFile = nil
		d.errors.Add(1)
		d.logger.Warn("failed to close staged command file", "path", procPath, "err", err)
		return
	}
	retryFile = nil
	retryWriter = nil
	if err := os.Rename(retryPath, procPath); err != nil {
		d.errors.Add(1)
		d.logger.Warn("failed to replace command spool file with retry entries",
			"path", procPath, "remaining", failedCount, "err", err)
		return
	}
	retryPath = ""
}

func writeDecodeError(w http.ResponseWriter, err error) {
	satellite.WriteDecodeError(w, err)
}

func rotateDeadLetterIfExists(dlPath string) error {
	if _, err := os.Stat(dlPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil //nolint:nilerr // no existing dead-letter file to rotate
		}
		return err
	}
	backup := dlPath + ".1"
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(dlPath, backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func appendDeadLetterFileWithLimit(dlPath string, lines []string, maxBytes int64) error {
	payload := strings.Join(lines, "\n") + "\n"
	if maxBytes > 0 {
		if info, err := os.Stat(dlPath); err == nil && info.Size() > 0 && info.Size()+int64(len(payload)) > maxBytes {
			if rErr := rotateDeadLetterIfExists(dlPath); rErr != nil {
				return rErr
			}
		}
		if int64(len(payload)) > maxBytes {
			payload = payload[:maxBytes]
		}
	}
	f, err := os.OpenFile(dlPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- dlPath is derived from configured CommandFile
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.WriteString(payload)
	return err
}

func quarantineSpoolFileWithLimit(procPath, dlPath string, maxBytes int64) error {
	if err := rotateDeadLetterIfExists(dlPath); err != nil {
		return err
	}
	info, err := os.Stat(procPath)
	if err != nil {
		return err
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		src, openErr := os.Open(procPath) // #nosec G304 -- procPath is derived from configured CommandFile
		if openErr != nil {
			return openErr
		}
		dst, createErr := os.OpenFile(dlPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- dlPath is derived from configured CommandFile
		if createErr != nil {
			_ = src.Close()
			return createErr
		}
		_, copyErr := io.Copy(dst, io.LimitReader(src, maxBytes))
		srcCloseErr := src.Close()
		dstCloseErr := dst.Close()
		if err := errors.Join(copyErr, srcCloseErr, dstCloseErr); err != nil {
			return err
		}
		return os.Remove(procPath)
	}
	return os.Rename(procPath, dlPath)
}

func (d *Daemon) nextProcessingPath(filePath string) string {
	base := filePath + ".processing"
	if _, err := os.Stat(base); errors.Is(err, os.ErrNotExist) {
		return base
	}
	return d.queuedProcessingPath(filePath)
}

func (d *Daemon) queuedProcessingPath(filePath string) string {
	return fmt.Sprintf("%s.processing.%020d.%06d", filePath, d.clk.Now().UnixNano(), d.spoolSeq.Add(1))
}

func findProcessingFiles(filePath string) []string {
	dir := filepath.Dir(filePath)
	base := filepath.Base(filePath)
	exact := base + ".processing"
	prefix := exact + "."
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == exact || (strings.HasPrefix(name, prefix) && !strings.Contains(name, deadLetterSuffix)) {
			files = append(files, filepath.Join(dir, name))
		}
	}
	sort.Strings(files)
	return files
}

func atomicWriteFile(target string, data []byte, perm os.FileMode) error {
	return fsutil.WriteFileAtomic(target, data, perm)
}

// SubmitPassive routes a passive check to the Scheduler owning req.HostName.
// On HTTP 421, 503, or 409, alternate active Schedulers are probed (evicting
// the stale cached host route on 421) so checks are never silently lost.
func (d *Daemon) SubmitPassive(ctx context.Context, req rpc.PassiveCheckRequest) error {
	url, err := d.routeHost(req.HostName)
	if err != nil {
		d.errors.Add(1)
		return err
	}
	if req.LeaderEpoch == 0 {
		req.LeaderEpoch = d.leaderEpoch.Load()
	}
	if req.SchedulerEpoch == 0 {
		req.SchedulerEpoch = d.schedEpochForURL(url)
	}
	err = d.client.SubmitPassive(ctx, url, req)
	if err == nil {
		d.received.Add(1)
		return nil
	}
	if !isRetryableRouteErr(err) || ctx.Err() != nil {
		d.errors.Add(1)
		return err
	}

	if isMisdirectedErr(err) {
		d.evictHostRoute(req.HostName, url)
	}
	lastErr := err
	var transientErr error
	if isTransientRouteErr(err) {
		transientErr = err
	}
	for _, alt := range d.activeSchedulerURLs() {
		if ctx.Err() != nil {
			break
		}
		if alt == "" || alt == url {
			continue
		}
		altReq := req
		altReq.SchedulerEpoch = d.schedEpochForURL(alt)
		if altErr := d.client.SubmitPassive(ctx, alt, altReq); altErr == nil {
			d.updateHostRoute(req.HostName, alt)
			d.received.Add(1)
			return nil
		} else {
			lastErr = altErr
			if transientErr == nil && isTransientRouteErr(altErr) {
				transientErr = altErr
			}
		}
	}
	d.errors.Add(1)
	if transientErr != nil {
		return transientErr
	}
	return lastErr
}

func (d *Daemon) sendCommandWithEpochs(ctx context.Context, targetURL string, cmd domain.ExternalCommand, leaderEpoch, schedEpoch int64) error {
	if leaderEpoch == 0 {
		leaderEpoch = d.leaderEpoch.Load()
	}
	if schedEpoch == 0 {
		schedEpoch = d.schedEpochForURL(targetURL)
	}
	req := rpc.CommandRequest{
		ExternalCommand: cmd,
		LeaderEpoch:     leaderEpoch,
		SchedulerEpoch:  schedEpoch,
	}
	return d.client.SendCommandRequest(ctx, strings.TrimRight(targetURL, "/"), req)
}

func arbiterURLs(peers *rpc.PeerDirectory) []string {
	var out []string
	if peers.ArbiterURL != "" {
		out = append(out, strings.TrimRight(peers.ArbiterURL, "/"))
	}
	for _, a := range peers.Arbiters {
		if url := a.BaseURL(); url != "" && !slices.Contains(out, url) {
			out = append(out, url)
		}
	}
	return out
}

// sendToArbiter tries the next Arbiter when one is not the active one, or does not answer.
func (d *Daemon) sendToArbiter(ctx context.Context, cmd domain.ExternalCommand) error {
	d.mu.RLock()
	urls := d.arbiters
	d.mu.RUnlock()
	err := errors.New("no arbiter is known")
	for _, url := range urls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = d.client.SendCommand(ctx, url, cmd); err == nil || !isRetryableRouteErr(err) || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// ForwardCommand routes an ExternalCommand to the Scheduler owning cmd.HostName,
// or to all active Schedulers when its targets are not tied to one host.
// On HTTP 421, 503, or 409, alternate active Schedulers are probed (evicting the
// stale host route on 421).
func (d *Daemon) ForwardCommand(ctx context.Context, cmd domain.ExternalCommand) error {
	return d.forwardCommand(ctx, cmd, 0, 0)
}

func (d *Daemon) forwardCommand(ctx context.Context, cmd domain.ExternalCommand, leaderEpoch, schedEpoch int64) error {
	if cmd.Kind == domain.CmdProcessFile {
		d.errors.Add(1)
		return domain.ErrProcessFileSource
	}
	if cmd.ForArbiter() {
		err := satellite.SendProgramCommand(d.logger, func() error {
			return satellite.BroadcastCommand(ctx, d.activeSchedulerURLs(), cmd, func(ctx context.Context, url string, cmd domain.ExternalCommand) error {
				return d.sendCommandWithEpochs(ctx, url, cmd, leaderEpoch, schedEpoch)
			})
		}, func() error { return d.sendToArbiter(ctx, cmd) })
		if err != nil {
			d.errors.Add(1)
		}
		return err
	}
	if cmd.Everywhere() {
		err := satellite.BroadcastCommand(ctx, d.activeSchedulerURLs(), cmd, func(ctx context.Context, url string, cmd domain.ExternalCommand) error {
			return d.sendCommandWithEpochs(ctx, url, cmd, leaderEpoch, schedEpoch)
		})
		if err != nil {
			d.errors.Add(1)
		}
		return err
	}

	url, err := d.routeHost(cmd.HostName)
	if err != nil {
		d.errors.Add(1)
		return err
	}
	err = d.sendCommandWithEpochs(ctx, url, cmd, leaderEpoch, schedEpoch)
	if err == nil {
		if cmd.Kind == domain.CmdPassiveCheckResult {
			d.received.Add(1)
		}
		return nil
	}
	if !isRetryableRouteErr(err) || ctx.Err() != nil {
		d.errors.Add(1)
		return err
	}

	if isMisdirectedErr(err) {
		d.evictHostRoute(cmd.HostName, url)
	}
	lastErr := err
	var transientErr error
	if isTransientRouteErr(err) {
		transientErr = err
	}
	for _, alt := range d.activeSchedulerURLs() {
		if ctx.Err() != nil {
			break
		}
		if alt == "" || alt == url {
			continue
		}
		if altErr := d.sendCommandWithEpochs(ctx, alt, cmd, leaderEpoch, 0); altErr == nil {
			d.updateHostRoute(cmd.HostName, alt)
			if cmd.Kind == domain.CmdPassiveCheckResult {
				d.received.Add(1)
			}
			return nil
		} else {
			lastErr = altErr
			if transientErr == nil && isTransientRouteErr(altErr) {
				transientErr = altErr
			}
		}
	}
	d.errors.Add(1)
	if transientErr != nil {
		return transientErr
	}
	return lastErr
}

func (d *Daemon) schedEpochForURL(schedURL string) int64 {
	if snap := d.routes.Load(); snap != nil {
		return snap.schedEpochs[schedURL]
	}
	return 0
}

func (d *Daemon) activeSchedulerURLs() []string {
	if snap := d.routes.Load(); snap != nil {
		return snap.activeScheds
	}
	return nil
}

func (d *Daemon) routeHost(hostName string) (string, error) {
	return resolveHostRoute(d.routes.Load(), hostName)
}

func (d *Daemon) evictHostRoute(hostName, staleURL string) {
	if hostName == "" {
		return
	}
	d.mu.Lock()
	if next, changed := withoutRouteOverride(d.routes.Load(), hostName, staleURL); changed {
		d.routes.Store(next)
	}
	d.mu.Unlock()
}

func (d *Daemon) updateHostRoute(hostName, schedURL string) {
	if hostName == "" || schedURL == "" {
		return
	}
	d.mu.Lock()
	if next, changed := withRouteOverride(d.routes.Load(), hostName, schedURL); changed {
		d.routes.Store(next)
	}
	d.mu.Unlock()
}

func (d *Daemon) rebuildRoutingSnapshotLocked() {
	routes := d.hostRoutes
	if routes == nil {
		if prev := d.routes.Load(); prev != nil {
			routes = prev.hostRoutes
		}
	}
	d.routes.Store(buildRoutingSnapshot(d.schedulers, routes))
}

func (d *Daemon) Info() domain.DaemonInfo {
	d.mu.RLock()
	active := d.active.Load()
	configHash := d.configHash
	d.mu.RUnlock()

	errs := d.errors.Load()
	if ns, ok := d.NSCAStats(); ok {
		// Wire protocol-level NSCA rejection counters into DaemonStats.Errors
		// without double-counting OnCheck errors (which already increment d.errors).
		errs += int64(ns.BadCRC + ns.StaleTimestamp + ns.Replayed + ns.TLSErrors)
	}

	errs += d.traps.refused.Load() + d.traps.dropped.Load()

	return domain.DaemonInfo{
		Name:          d.opts.Name,
		Role:          domain.RoleReceiver,
		Realm:         d.opts.Realm,
		Address:       d.opts.Address,
		Port:          d.opts.Port,
		Active:        active,
		Healthy:       true,
		ConfigHash:    configHash,
		Version:       d.opts.Version,
		LastHeartbeat: d.clk.Now(),
		StartedAt:     d.startedAt,
		Stats: domain.DaemonStats{
			PassiveReceived: d.received.Load(),
			Errors:          errs,
		},
	}
}

func (d *Daemon) handlePing(w http.ResponseWriter, _ *http.Request) {
	info := d.Info()
	rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
		Info:           info,
		ConfigHash:     info.ConfigHash,
		Stats:          info.Stats,
		LeaderEpoch:    d.leaderEpoch.Load(),
		SchedulerEpoch: d.schedulerEpoch.Load(),
	})
}

func (d *Daemon) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	var req rpc.PushConfigRequest
	if err := rpc.DecodeConfig(w, r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	trapRules, err := snmptrap.New(req.SNMPTraps)
	if err != nil {
		rpc.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	maxSchedEpoch := req.SchedulerEpoch
	for _, s := range req.Peers.Schedulers {
		if s.SchedulerEpoch > maxSchedEpoch {
			maxSchedEpoch = s.SchedulerEpoch
		}
	}

	d.mu.Lock()
	curLeader := d.leaderEpoch.Load()
	if (curLeader > 0 && req.LeaderEpoch <= 0) || req.LeaderEpoch < curLeader {
		d.mu.Unlock()
		rpc.WriteJSON(w, http.StatusConflict, map[string]string{"error": "stale leader epoch"})
		return
	}
	satellite.UpdateMaxEpoch(&d.leaderEpoch, req.LeaderEpoch)
	satellite.UpdateMaxEpoch(&d.schedulerEpoch, maxSchedEpoch)
	d.active.Store(req.Active)
	d.configHash = req.ConfigHash
	d.trapRules.Store(trapRules)
	if req.MaxCheckResultFileAge != nil {
		d.maxResultAge = *req.MaxCheckResultFileAge
	} else {
		d.maxResultAge = defaultMaxCheckResultFileAge
	}
	d.setFilesLocked(req.Files)
	d.arbiters = arbiterURLs(&req.Peers)
	d.schedulers = append([]rpc.PeerEndpoint(nil), req.Peers.Schedulers...)
	if req.Peers.HostRoutes != nil {
		d.hostRoutes = req.Peers.HostRoutes
	} else if prev := d.routes.Load(); prev != nil && prev.hostRoutes != nil {
		d.hostRoutes = prev.hostRoutes
	}
	d.rebuildRoutingSnapshotLocked()
	d.mu.Unlock()
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handlePassive(w http.ResponseWriter, r *http.Request) {
	if !d.isActive() {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errReceiverStandby.Error()})
		return
	}
	var req rpc.PassiveCheckRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		writeDecodeError(w, err)
		return
	}
	if err := validatePassiveCheck(req); err != nil {
		d.errors.Add(1)
		rpc.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	if err := d.SubmitPassive(r.Context(), req); err != nil {
		rpc.WriteJSON(w, receiverRPCErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handlePassiveBatch(w http.ResponseWriter, r *http.Request) {
	if !d.isActive() {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errReceiverStandby.Error()})
		return
	}
	var reqs []rpc.PassiveCheckRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &reqs, rpc.SmallMaxRPCBodyBytes); err != nil {
		writeDecodeError(w, err)
		return
	}
	if len(reqs) == 0 {
		rpc.WriteJSON(w, http.StatusOK, map[string]int{"accepted": 0, "total": 0})
		return
	}

	var (
		accepted  atomic.Int64
		invalid   atomic.Int64
		lastErrMu sync.Mutex
		lastErr   error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		lastErrMu.Lock()
		if lastErr == nil {
			lastErr = err
		}
		lastErrMu.Unlock()
	}

	var wg sync.WaitGroup
batchLoop:
	for _, req := range reqs {
		if err := validatePassiveCheck(req); err != nil {
			d.errors.Add(1)
			invalid.Add(1)
			recordErr(err)
			continue
		}
		// Acquire global semaphore slot BEFORE spawning goroutine so concurrent
		// /passive/batch requests can never spawn unbounded forward goroutines.
		select {
		case d.batchSem <- struct{}{}:
		case <-r.Context().Done():
			recordErr(r.Context().Err())
			break batchLoop
		}
		item := req
		wg.Add(1)
		go func(reqCtx context.Context) {
			defer wg.Done()
			defer func() { <-d.batchSem }()
			if err := d.SubmitPassive(reqCtx, item); err != nil {
				if isInvalidStatusErr(err) {
					invalid.Add(1)
				}
				recordErr(err)
				return
			}
			accepted.Add(1)
		}(r.Context())
	}
	wg.Wait()

	acc := int(accepted.Load())
	if acc == 0 {
		status := http.StatusBadGateway
		if int(invalid.Load()) == len(reqs) {
			status = http.StatusUnprocessableEntity
		}
		errMsg := "all passive checks failed"
		if lastErr != nil {
			errMsg = lastErr.Error()
		}
		rpc.WriteJSON(w, status, map[string]any{
			"accepted": 0,
			"total":    len(reqs),
			"error":    errMsg,
		})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]int{"accepted": acc, "total": len(reqs)})
}

func (d *Daemon) handleCommand(w http.ResponseWriter, r *http.Request) {
	if !d.isActive() {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errReceiverStandby.Error()})
		return
	}
	var req rpc.CommandRequest
	if err := rpc.DecodeJSONWithLimit(w, r, &req, rpc.SmallMaxRPCBodyBytes); err != nil {
		writeDecodeError(w, err)
		return
	}
	if err := d.forwardCommand(r.Context(), req.ExternalCommand, req.LeaderEpoch, req.SchedulerEpoch); err != nil {
		rpc.WriteJSON(w, receiverRPCErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (d *Daemon) handleRawCommand(w http.ResponseWriter, r *http.Request) {
	if !d.isActive() {
		rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errReceiverStandby.Error()})
		return
	}
	defer func() { _ = r.Body.Close() }()
	r.Body = http.MaxBytesReader(w, r.Body, maxRawCommandBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		writeDecodeError(w, err)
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
		line, ok := trimCommandLine(rawLine, false)
		if !ok {
			continue
		}
		if len(cmds) >= maxRawCommandLines {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("too many external commands in single request (max %d)", maxRawCommandLines),
			})
			return
		}
		cmd, err := extcmd.ParseExternalCommand(line, "receiver")
		if err != nil {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if cmd.Kind == domain.CmdProcessFile {
			rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": domain.ErrProcessFileSource.Error()})
			return
		}
		cmds = append(cmds, cmd)
	}
	if len(cmds) == 0 {
		rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "no external commands provided"})
		return
	}

	for _, cmd := range cmds {
		select {
		case d.batchSem <- struct{}{}:
		case <-r.Context().Done():
			rpc.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": r.Context().Err().Error()})
			return
		}
		err := d.ForwardCommand(r.Context(), cmd)
		<-d.batchSem
		if err != nil {
			rpc.WriteJSON(w, receiverRPCErrorStatus(err), map[string]string{"error": err.Error()})
			return
		}
	}
	rpc.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "accepted": len(cmds)})
}
