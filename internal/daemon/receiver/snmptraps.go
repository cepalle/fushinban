// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/daemon/satellite"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/snmptrap"
)

const (
	// trapLanes is how many hosts can report at once. The traps of one host always follow the
	// same lane: "up" must never overtake "down".
	trapLanes = 32
	// trapQueue is what waits for the Schedulers, for a Receiver of 1 GiB.
	trapQueue         = 8192
	trapSocketBuffer  = 4 << 20
	maxTrapPacket     = 65535
	trapRetryFor      = 2 * time.Minute
	trapRetryDelay    = 500 * time.Millisecond
	trapMaxRetryDelay = 10 * time.Second
	trapLogInterval   = time.Minute
)

// SNMPTrapOptions configures the reception of SNMP traps.
type SNMPTrapOptions struct {
	Addr         string // UDP address, "" to receive none
	Decoder      *plugins.TrapDecoder
	AllowedCIDRs []netip.Prefix
}

// trapStats counts what became of the traps.
type trapStats struct {
	received, refused, unmatched, dropped, forwarded atomic.Int64
}

// receivedTrap is a trap on its way to the Schedulers.
type receivedTrap struct {
	result snmptrap.Result
	answer []byte // to an inform request
	from   netip.AddrPort
}

// SNMPTrapAddr returns the UDP address where traps are received, "" when they are not.
func (d *Daemon) SNMPTrapAddr() string {
	if addr := d.trapBoundAddr.Load(); addr != nil {
		return *addr
	}
	return ""
}

// listenSNMPTraps opens the socket, and returns what serves it.
func (d *Daemon) listenSNMPTraps(ctx context.Context) (func(context.Context) error, error) {
	lc := &net.ListenConfig{}
	pc, err := lc.ListenPacket(ctx, "udp", d.opts.SNMPTraps.Addr)
	if err != nil {
		return nil, fmt.Errorf("receiver snmp trap listen %s: %w", d.opts.SNMPTraps.Addr, err)
	}
	conn, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return nil, fmt.Errorf("receiver snmp trap listen: unexpected connection %T", pc)
	}
	if err := conn.SetReadBuffer(trapSocketBuffer); err != nil {
		d.logger.Debug("could not enlarge the socket buffer for SNMP traps", "err", err)
	}
	addr := conn.LocalAddr().String()
	d.trapBoundAddr.Store(&addr)
	d.logger.Info("receiver listens to SNMP traps", "addr", addr)
	return func(ctx context.Context) error { return d.serveSNMPTraps(ctx, conn) }, nil
}

func (d *Daemon) serveSNMPTraps(ctx context.Context, conn *net.UDPConn) error {
	g, ctx := errgroup.WithContext(ctx)
	lanes := make([]chan receivedTrap, trapLanes)
	for i := range lanes {
		lanes[i] = make(chan receivedTrap, max(memlimit.Scale(trapQueue)/trapLanes, 16))
		g.Go(func() error {
			for {
				select {
				case <-ctx.Done():
					return nil
				case trap := <-lanes[i]:
					if d.forwardTrap(ctx, &trap) && trap.answer != nil {
						if _, err := conn.WriteToUDPAddrPort(trap.answer, trap.from); err != nil {
							d.logger.Debug("could not answer an SNMP inform request", "to", trap.from.String(), "err", err)
						}
					}
				}
			}
		})
	}
	g.Go(func() error {
		<-ctx.Done()
		return conn.Close()
	})
	g.Go(func() error {
		buf := make([]byte, maxTrapPacket)
		for {
			n, from, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
					return nil //nolint:nilerr // clean shutdown
				}
				// On Windows, a peer that vanished makes the next read fail.
				d.logger.Debug("could not read an SNMP trap", "err", err)
				continue
			}
			d.receiveTrap(buf[:n], from, lanes)
		}
	})
	return g.Wait()
}

// receiveTrap reads a packet and puts what it says in the lane of its host.
func (d *Daemon) receiveTrap(packet []byte, from netip.AddrPort, lanes []chan receivedTrap) {
	source := from.Addr().Unmap()
	if allowed := d.opts.SNMPTraps.AllowedCIDRs; len(allowed) > 0 && !slices.ContainsFunc(allowed, func(p netip.Prefix) bool { return p.Contains(source) }) {
		d.traps.refused.Add(1)
		return
	}
	if !d.isActive() {
		return
	}
	d.traps.received.Add(1)
	trap, answer, err := d.opts.SNMPTraps.Decoder.Decode(packet, source)
	if err != nil {
		d.traps.refused.Add(1)
		d.logTrap("SNMP trap refused", "from", source.String(), "err", err)
		return
	}
	rules := d.trapRules.Load()
	if rules == nil {
		return
	}
	result, matched := rules.Match(trap)
	if !matched {
		d.traps.unmatched.Add(1)
		reason := "no snmptrap object is about it"
		if result.Rule != "" {
			reason = "no host has the address of its sender"
		}
		d.logTrap("SNMP trap ignored", "from", source.String(), "trap_oid", trap.OID, "rule", result.Rule, "reason", reason)
		return
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(result.Hosts[0]))
	select {
	case lanes[h.Sum32()%uint32(len(lanes))] <- receivedTrap{result: result, answer: answer, from: from}: //nolint:gosec // a few dozen lanes
	default:
		d.traps.dropped.Add(1)
		d.logTrap("too many SNMP traps, this one is lost", "from", source.String(), "trap_oid", trap.OID)
	}
}

// logTrap tells what happened to a trap, once a minute at most: anyone can send packets.
func (d *Daemon) logTrap(msg string, args ...any) {
	now := d.clk.Now().UnixNano()
	last := d.trapLoggedAt.Load()
	if now-last < int64(trapLogInterval) || !d.trapLoggedAt.CompareAndSwap(last, now) {
		return
	}
	d.logger.Warn(msg, append(args, "refused", d.traps.refused.Load(), "unmatched", d.traps.unmatched.Load(), "dropped", d.traps.dropped.Load())...)
}

// forwardTrap sends a result to the Scheduler of each host, again while none answers. It reports
// whether at least one took it.
func (d *Daemon) forwardTrap(ctx context.Context, trap *receivedTrap) bool {
	taken := false
	for _, host := range trap.result.Hosts {
		req := rpc.PassiveCheckRequest{
			HostName: host, ServiceDesc: trap.result.ServiceDesc, ExitCode: trap.result.ExitCode,
			Output: trap.result.Output, Author: "snmptrap",
		}
		deadline, delay := time.Now().Add(trapRetryFor), trapRetryDelay
		for {
			err := d.SubmitPassive(ctx, req)
			if err == nil {
				taken = true
				d.traps.forwarded.Add(1)
				break
			}
			if !satellite.IsRetryableRouteErr(err) || time.Now().After(deadline) || ctx.Err() != nil {
				// Several hosts may share an address, and only one of them have the service.
				if len(trap.result.Hosts) == 1 {
					d.logTrap("could not deliver the result of an SNMP trap", "host", host, "service", req.ServiceDesc, "rule", trap.result.Rule, "err", err)
				}
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(delay):
			}
			delay = min(2*delay, trapMaxRetryDelay)
		}
	}
	return taken
}

// checkTrapOptions refuses to listen to anyone.
func checkTrapOptions(o *SNMPTrapOptions) error {
	if strings.TrimSpace(o.Addr) != "" && o.Decoder == nil {
		return errors.New("receiving SNMP traps needs a community or SNMPv3 users")
	}
	return nil
}
