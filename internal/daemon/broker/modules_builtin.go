// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/cepalle/fushinban/internal/domain"
)

func init() {
	RegisterModuleFactory("audit-log", func() BrokerModule { return &auditLogModule{} })
	RegisterModuleFactory("json-file", func() BrokerModule { return &jsonFileModule{} })
	RegisterModuleFactory("status-dat", newStatusDatModule)
	RegisterModuleFactory("retention-dat", newRetentionDatModule)
	RegisterModuleFactory("objects-cache", newObjectsCacheModule)
	RegisterModuleFactory("nagios-log", func() BrokerModule { return newNagiosLogModule("nagios-log") })
	RegisterModuleFactory("simple-log", func() BrokerModule { return newNagiosLogModule("simple-log") })
	RegisterModuleFactory("perfdata-file", func() BrokerModule { return &perfdataFileModule{name: "perfdata-file", mode: "both"} })
	RegisterModuleFactory("service-perfdata", func() BrokerModule { return &perfdataFileModule{name: "service-perfdata", mode: "service"} })
	RegisterModuleFactory("host-perfdata", func() BrokerModule { return &perfdataFileModule{name: "host-perfdata", mode: "host"} })
	RegisterModuleFactory("syslog", func() BrokerModule { return &syslogModule{} })
	RegisterModuleFactory("graphite", func() BrokerModule { return &graphiteModule{} })
	RegisterModuleFactory("influxdb", func() BrokerModule { return &influxModule{} })
}

type auditLogModule struct {
	logger *slog.Logger
}

func (m *auditLogModule) Name() string          { return "audit-log" }
func (m *auditLogModule) NeedsLongOutput() bool { return false }

func (m *auditLogModule) Init(_ context.Context, _ map[string]any) error {
	m.logger = slog.Default().With("broker_module", m.Name())
	return nil
}

func (m *auditLogModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	if m.logger == nil {
		m.logger = slog.Default().With("broker_module", m.Name())
	}
	for _, b := range broks {
		m.logger.Info("broker audit brok", "seq", b.Seq, "type", b.Type, "source", b.Source, "timestamp", b.Timestamp)
	}
	return nil
}

func (m *auditLogModule) Close() error { return nil }

type jsonFileModule struct {
	mu   sync.Mutex
	root *os.Root
	file *os.File
	buf  *bufio.Writer
}

func (m *jsonFileModule) Name() string { return "json-file" }

func (m *jsonFileModule) NeedsLongOutput() bool { return true }

func (m *jsonFileModule) Init(_ context.Context, cfg map[string]any) error {
	rawPath, _ := cfg["path"].(string)
	if rawPath == "" {
		return errors.New("json-file broker module requires config key \"path\"")
	}
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return fmt.Errorf("json-file module resolve path: %w", err)
	}
	dir := filepath.Dir(absPath)
	base := filepath.Base(absPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("json-file module mkdir %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("json-file module open root %s: %w", dir, err)
	}
	f, err := root.OpenFile(base, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		_ = root.Close()
		return fmt.Errorf("json-file module open %s: %w", base, err)
	}
	m.mu.Lock()
	m.root = root
	m.file = f
	m.buf = bufio.NewWriterSize(f, 32*1024)
	m.mu.Unlock()
	return nil
}

func (m *jsonFileModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.buf == nil {
		return errors.New("json-file module not initialized")
	}
	enc := json.NewEncoder(m.buf)
	for _, b := range broks {
		if err := enc.Encode(b); err != nil {
			return err
		}
	}
	return m.buf.Flush()
}

func (m *jsonFileModule) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	if m.buf != nil {
		if err := m.buf.Flush(); err != nil {
			errs = append(errs, err)
		}
		m.buf = nil
	}
	if m.file != nil {
		if err := m.file.Close(); err != nil {
			errs = append(errs, err)
		}
		m.file = nil
	}
	if m.root != nil {
		if err := m.root.Close(); err != nil {
			errs = append(errs, err)
		}
		m.root = nil
	}
	return errors.Join(errs...)
}
