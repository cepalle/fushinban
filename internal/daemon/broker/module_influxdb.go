// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

const (
	defaultInfluxURL         = "http://127.0.0.1:8086"
	defaultInfluxMeasurement = "perfdata"
	influxErrorBytes         = 512
)

// influxModule writes the measurements to InfluxDB: version 2 or 3 when a bucket is set, version 1
// when a database is. VictoriaMetrics, Telegraf and others accept the same requests.
type influxModule struct {
	endpoint    string
	header      http.Header
	measurement string
	client      *http.Client
	out         *metricsExporter
}

func (m *influxModule) Name() string          { return "influxdb" }
func (m *influxModule) NeedsLongOutput() bool { return false }

func (m *influxModule) Init(_ context.Context, cfg map[string]any) error {
	raw := cfgString(cfg, "url")
	if raw == "" {
		raw = defaultInfluxURL
	}
	base, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return fmt.Errorf("influxdb module invalid url %q (expected http://host:port)", raw)
	}
	token, err := cfgSecret(cfg, "token")
	if err != nil {
		return fmt.Errorf("influxdb module token: %w", err)
	}
	password, err := cfgSecret(cfg, "password")
	if err != nil {
		return fmt.Errorf("influxdb module password: %w", err)
	}
	timeout, err := cfgDuration(cfg, defaultMetricsTimeout, "timeout")
	if err != nil {
		return err
	}

	m.header = http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "Content-Encoding": {"gzip"}}
	query := url.Values{"precision": {"s"}}
	bucket, database := cfgString(cfg, "bucket"), cfgString(cfg, "database", "db")
	switch {
	case bucket != "" && database != "":
		return errors.New("influxdb module: set bucket for InfluxDB 2, or database for InfluxDB 1, not both")
	case bucket != "":
		base = base.JoinPath("api", "v2", "write")
		query.Set("bucket", bucket)
		if org := cfgString(cfg, "org"); org != "" {
			query.Set("org", org)
		}
	case database != "":
		base = base.JoinPath("write")
		query.Set("db", database)
		if rp := cfgString(cfg, "retention_policy"); rp != "" {
			query.Set("rp", rp)
		}
	default:
		return errors.New("influxdb module requires config key \"bucket\" (InfluxDB 2) or \"database\" (InfluxDB 1)")
	}
	if user := cfgString(cfg, "username", "user"); token != "" {
		m.header.Set("Authorization", "Token "+token)
	} else if user != "" {
		req := http.Request{Header: m.header}
		req.SetBasicAuth(user, password)
	}
	base.RawQuery = query.Encode()
	m.endpoint = base.String()
	m.measurement = influxEscape(cfgString(cfg, "measurement"), ", ")
	if m.measurement == "" {
		m.measurement = defaultInfluxMeasurement
	}
	effectiveTimeout := max(timeout, time.Second)
	// Disable redirects: a redirection would carry the auth token elsewhere.
	policy, err := moduleNetPolicy(cfg, effectiveTimeout, true)
	if err != nil {
		return fmt.Errorf("influxdb module network policy: %w", err)
	}
	m.client = netguard.NewHTTPClient(policy, effectiveTimeout, false)
	m.out = newMetricsExporter(m.Name(), m.write)
	return nil
}

func (m *influxModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	if m.out == nil {
		return errors.New("influxdb module not initialized")
	}
	var lines []byte
	err := eachPerfdataPoint(broks, func(p *domain.PerfdataPoint) { lines = m.appendPoint(lines, p) })
	m.out.add(lines)
	return errors.Join(err, m.out.flush(ctx))
}

// appendPoint writes a measurement in the line protocol. Tags without a value are not allowed.
func (m *influxModule) appendPoint(dst []byte, p *domain.PerfdataPoint) []byte {
	dst = append(dst, m.measurement...)
	for _, tag := range [][2]string{{"host", p.HostName}, {"metric", p.Metric}, {"service", p.ServiceDesc}, {"unit", p.UOM}} {
		if value := influxEscape(tag[1], ",= "); value != "" {
			dst = append(append(append(append(dst, ','), tag[0]...), '='), value...)
		}
	}
	dst = strconv.AppendFloat(append(dst, " value="...), p.Value, 'f', -1, 64)
	for _, field := range []struct {
		name  string
		value *float64
	}{{"warn", p.Warn}, {"crit", p.Crit}, {"min", p.Min}, {"max", p.Max}} {
		if field.value != nil {
			dst = append(append(append(dst, ','), field.name...), '=')
			dst = strconv.AppendFloat(dst, *field.value, 'f', -1, 64)
		}
	}
	return append(strconv.AppendInt(append(dst, ' '), p.Time.Unix(), 10), '\n')
}

// influxEscape protects the characters that separate the parts of a line. A value cannot end with
// a backslash, which would protect the separator that follows it.
func influxEscape(s, special string) string {
	var b strings.Builder
	for _, r := range strings.TrimRight(strings.TrimSpace(s), `\`) {
		switch {
		case r < ' ':
			b.WriteString(`\ `)
			continue
		case strings.ContainsRune(special, r):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (m *influxModule) write(ctx context.Context, lines []byte) error {
	var body bytes.Buffer
	zw := gzip.NewWriter(&body)
	if _, err := zw.Write(lines); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, &body)
	if err != nil {
		return err
	}
	req.Header = m.header.Clone()
	resp, err := m.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err // without the address, which may hold a password
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	reason, _ := io.ReadAll(io.LimitReader(resp.Body, influxErrorBytes)) //nolint:errcheck // only for the message
	switch {
	case resp.StatusCode < http.StatusMultipleChoices:
		return nil
	case resp.StatusCode == http.StatusBadRequest, resp.StatusCode == http.StatusUnprocessableEntity, resp.StatusCode == http.StatusRequestEntityTooLarge:
		return &refusedMetricsError{reason: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(reason))}
	default:
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(reason))
	}
}

func (m *influxModule) Close() error {
	if m.client != nil {
		m.client.CloseIdleConnections()
	}
	return nil
}
