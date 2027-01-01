// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

const (
	defaultGraphitePort = "2003"
	// graphiteHostNode takes the place of the service in the paths of host checks, as in Shinken.
	graphiteHostNode = "__HOST__"
)

// graphiteModule sends the measurements to Carbon, in its plain-text protocol.
type graphiteModule struct {
	network    string
	addr       string
	prefix     string
	thresholds bool
	timeout    time.Duration
	dialer     *netguard.SafeDialer
	conn       net.Conn
	out        *metricsExporter
}

func (m *graphiteModule) Name() string          { return "graphite" }
func (m *graphiteModule) NeedsLongOutput() bool { return false }

func (m *graphiteModule) Init(_ context.Context, cfg map[string]any) error {
	addr := cfgString(cfg, "addr", "address", "host")
	if addr == "" {
		return errors.New("graphite module requires config key \"addr\" (host:port)")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		port := cfgString(cfg, "port")
		if port == "" {
			port = defaultGraphitePort
		}
		addr = net.JoinHostPort(strings.Trim(addr, "[]"), port)
	}
	network := strings.ToLower(cfgString(cfg, "network", "protocol"))
	switch network {
	case "":
		network = "tcp"
	case "tcp", "udp":
	default:
		return fmt.Errorf("graphite module unsupported network %q (expected tcp or udp)", network)
	}
	timeout, err := cfgDuration(cfg, defaultMetricsTimeout, "timeout")
	if err != nil {
		return err
	}
	thresholds, err := cfgBool(cfg, false, "thresholds")
	if err != nil {
		return err
	}
	prefix := strings.Trim(cfgString(cfg, "prefix"), ".")
	if strings.ContainsFunc(prefix, unicode.IsSpace) {
		return fmt.Errorf("graphite module prefix %q contains a space", prefix)
	}
	if prefix != "" {
		prefix += "."
	}
	effectiveTimeout := max(timeout, time.Second)
	policy, err := moduleNetPolicy(cfg, effectiveTimeout, false)
	if err != nil {
		return fmt.Errorf("graphite module network policy: %w", err)
	}
	m.network, m.addr, m.prefix, m.thresholds, m.timeout = network, addr, prefix, thresholds, effectiveTimeout
	m.dialer = netguard.NewSafeDialer(policy)
	m.out = newMetricsExporter(m.Name(), m.write)
	return nil
}

func (m *graphiteModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	if m.out == nil {
		return errors.New("graphite module not initialized")
	}
	var lines []byte
	err := eachPerfdataPoint(broks, func(p *domain.PerfdataPoint) { lines = m.appendPoint(lines, p) })
	m.out.add(lines)
	return errors.Join(err, m.out.flush(ctx))
}

func (m *graphiteModule) appendPoint(dst []byte, p *domain.PerfdataPoint) []byte {
	service := graphiteHostNode
	if p.ServiceDesc != "" {
		service = graphiteNode(p.ServiceDesc)
	}
	path := m.prefix + graphiteNode(p.HostName) + "." + service + "." + graphiteNode(p.Metric)
	at := p.Time.Unix()
	line := func(suffix string, value float64) {
		dst = append(append(dst, path...), suffix...)
		dst = strconv.AppendFloat(append(dst, ' '), value, 'f', -1, 64)
		dst = append(strconv.AppendInt(append(dst, ' '), at, 10), '\n')
	}
	line("", p.Value)
	if m.thresholds {
		for _, t := range []struct {
			suffix string
			value  *float64
		}{{"_warn", p.Warn}, {"_crit", p.Crit}, {"_min", p.Min}, {"_max", p.Max}} {
			if t.value != nil {
				line(t.suffix, *t.value)
			}
		}
	}
	return dst
}

// graphiteNode makes a name fit for one level of a Graphite path.
func graphiteNode(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return '_'
	}, name)
}

func (m *graphiteModule) write(ctx context.Context, lines []byte) error {
	if m.network == "udp" {
		return m.writeDatagrams(ctx, lines)
	}
	if m.conn != nil && m.closedByServer() {
		m.disconnect()
	}
	if err := m.connect(ctx); err != nil {
		return err
	}
	if _, err := m.conn.Write(lines); err != nil {
		m.disconnect()
		return err
	}
	return nil
}

// graphiteDatagram is what fits in one packet of most networks.
const graphiteDatagram = 1400

func (m *graphiteModule) writeDatagrams(ctx context.Context, lines []byte) error {
	if err := m.connect(ctx); err != nil {
		return err
	}
	for len(lines) > 0 {
		end := len(lines)
		if end > graphiteDatagram {
			end = bytes.LastIndexByte(lines[:graphiteDatagram], '\n') + 1
			if end == 0 {
				end = bytes.IndexByte(lines, '\n') + 1
			}
		}
		if _, err := m.conn.Write(lines[:end]); err != nil {
			m.disconnect()
			return err
		}
		lines = lines[end:]
	}
	return nil
}

func (m *graphiteModule) connect(ctx context.Context) error {
	if m.conn == nil {
		dialer := m.dialer
		if dialer == nil {
			p := netguard.MonitoringPolicy()
			p.DialTimeout = m.timeout
			dialer = netguard.NewSafeDialer(p)
		}
		conn, err := dialer.DialContext(ctx, m.network, m.addr)
		if err != nil {
			return err
		}
		m.conn = conn
	}
	return m.conn.SetWriteDeadline(time.Now().Add(m.timeout))
}

// closedByServer notices a connection that Carbon closed: writing to it would seem to work once,
// and lose the lines. Carbon never sends anything.
func (m *graphiteModule) closedByServer() bool {
	if err := m.conn.SetReadDeadline(time.Now().Add(time.Millisecond)); err != nil {
		return true
	}
	var one [1]byte
	_, err := m.conn.Read(one[:])
	var netErr net.Error
	return err != nil && (!errors.As(err, &netErr) || !netErr.Timeout())
}

func (m *graphiteModule) disconnect() {
	if m.conn != nil {
		_ = m.conn.Close()
		m.conn = nil
	}
}

func (m *graphiteModule) Close() error {
	m.disconnect()
	return nil
}
