// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
)

// perfdataFileModule appends performance data in the tab-separated format PNP4Nagios reads.
type perfdataFileModule struct {
	name string
	mode string // "both" | "service" | "host"
	out  *rotatingAppendFile
}

func (m *perfdataFileModule) NeedsLongOutput() bool { return false }

func (m *perfdataFileModule) Name() string {
	if m.name != "" {
		return m.name
	}
	return "perfdata-file"
}

func (m *perfdataFileModule) Init(_ context.Context, cfg map[string]any) error {
	mode := m.mode
	if override := strings.ToLower(cfgString(cfg, "mode")); override != "" {
		mode = override
	}
	if mode == "" {
		mode = "both"
	}
	switch mode {
	case "both", "service", "host":
	default:
		return fmt.Errorf("%s module invalid mode %q (expected both, service, or host)", m.Name(), mode)
	}
	maxBytes, err := cfgInt64(cfg, defaultModuleMaxBytes, "max_bytes")
	if err != nil {
		return err
	}
	if maxBytes < 0 {
		return fmt.Errorf("%s module max_bytes must be >= 0", m.Name())
	}
	out, err := openRotatingAppendFile(cfg, m.Name(), maxBytes)
	if err != nil {
		return err
	}
	m.mode = mode
	m.out = out
	return nil
}

func (m *perfdataFileModule) HandleBroks(_ context.Context, broks []domain.Brok) error {
	if m.out == nil {
		return fmt.Errorf("%s module not initialized", m.Name())
	}
	type groupKey struct {
		host string
		svc  string
		ts   int64
	}
	var lines []string
	for _, b := range broks {
		if b.Type != domain.BrokPerfdata {
			continue
		}
		var batch domain.PerfdataBatchPayload
		if err := json.Unmarshal(b.Payload, &batch); err != nil || len(batch.Points) == 0 {
			continue
		}
		var order []groupKey
		groups := make(map[groupKey][]string)
		for _, pt := range batch.Points {
			isSvc := pt.ServiceDesc != ""
			if m.mode == "service" && !isSvc {
				continue
			}
			if m.mode == "host" && isSvc {
				continue
			}
			ts := pt.Time
			if ts.IsZero() {
				ts = b.Timestamp
			}
			gk := groupKey{host: pt.HostName, svc: pt.ServiceDesc, ts: ts.UTC().Unix()}
			if _, ok := groups[gk]; !ok {
				order = append(order, gk)
			}
			groups[gk] = append(groups[gk], formatPerfdataMetric(pt))
		}
		for _, gk := range order {
			perfStr := strings.Join(groups[gk], " ")
			if gk.svc != "" {
				lines = append(lines, fmt.Sprintf(
					"DATATYPE::SERVICEPERFDATA\tTIMET::%d\tHOSTNAME::%s\tSERVICEDESC::%s\tSERVICEPERFDATA::%s",
					gk.ts, sanitizeTSV(gk.host), sanitizeTSV(gk.svc), sanitizeTSV(perfStr),
				))
			} else {
				lines = append(lines, fmt.Sprintf(
					"DATATYPE::HOSTPERFDATA\tTIMET::%d\tHOSTNAME::%s\tHOSTPERFDATA::%s",
					gk.ts, sanitizeTSV(gk.host), sanitizeTSV(perfStr),
				))
			}
		}
	}
	return m.out.writeLines(lines)
}

func formatPerfdataMetric(pt domain.PerfdataPoint) string {
	label := strings.ReplaceAll(sanitizeTSV(pt.Metric), "'", "''")
	fmtOpt := func(v *float64) string {
		if v == nil {
			return ""
		}
		return strconv.FormatFloat(*v, 'g', -1, 64)
	}
	return fmt.Sprintf("'%s'=%s%s;%s;%s;%s;%s",
		label,
		strconv.FormatFloat(pt.Value, 'g', -1, 64),
		sanitizeTSV(pt.UOM),
		fmtOpt(pt.Warn),
		fmtOpt(pt.Crit),
		fmtOpt(pt.Min),
		fmtOpt(pt.Max),
	)
}

func (m *perfdataFileModule) Close() error {
	if m.out == nil {
		return nil
	}
	err := m.out.close()
	m.out = nil
	return err
}

func sanitizeTSV(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\r', '\n', '\t', 0:
			b.WriteByte(' ')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
