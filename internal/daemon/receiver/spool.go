// SPDX-License-Identifier: AGPL-3.0-or-later

package receiver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	maxCheckResultFileBytes = 2 << 20 // 2 MiB cap per Nagios check_result_path spool file
	checkResultPollInterval = 250 * time.Millisecond
)

type spoolCheckResult struct {
	HostName        string
	ServiceDesc     string
	ExitCode        int
	Output          string
	LongOutput      string
	PerfdataRaw     string
	StartTime       time.Time
	FinishTime      time.Time
	Latency         float64
	EarlyTimeout    bool
	ExitedOK        bool
	CheckType       int
	ScheduledCheck  bool
	RescheduleCheck bool
}

func (s spoolCheckResult) toPassiveRequest() rpc.PassiveCheckRequest {
	return rpc.PassiveCheckRequest{
		HostName:    s.HostName,
		ServiceDesc: s.ServiceDesc,
		ExitCode:    s.ExitCode,
		Output:      s.Output,
		LongOutput:  s.LongOutput,
		PerfdataRaw: s.PerfdataRaw,
		Author:      "check_result_path",
	}
}

func (s spoolCheckResult) toExternalCommand() domain.ExternalCommand {
	objType := domain.ObjectHost
	if s.ServiceDesc != "" {
		objType = domain.ObjectService
	}
	return domain.ExternalCommand{
		Kind:        domain.CmdPassiveCheckResult,
		ObjectType:  objType,
		HostName:    s.HostName,
		ServiceDesc: s.ServiceDesc,
		ExitCode:    s.ExitCode,
		Output:      s.Output,
		LongOutput:  s.LongOutput,
		PerfdataRaw: s.PerfdataRaw,
		Author:      "check_result_path",
		Timestamp:   s.FinishTime.UTC(),
	}
}

func (d *Daemon) watchCheckResultPath(ctx context.Context, dir string) error {
	d.logger.Info("receiver check_result_path watcher started", "dir", dir)
	ticker := time.NewTicker(checkResultPollInterval)
	defer ticker.Stop()

	d.pollCheckResultPath(ctx, dir)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			d.pollCheckResultPath(ctx, dir)
		}
	}
}

func (d *Daemon) pollCheckResultPath(ctx context.Context, dir string) {
	if ctx.Err() != nil || !d.isActive() {
		return
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		d.logger.Warn("check_result_path invalid", "dir", dir, "err", err)
		return
	}
	root, err := os.OpenRoot(absDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			d.logger.Warn("check_result_path open root failed", "dir", absDir, "err", err)
		}
		return
	}
	defer func() { _ = root.Close() }()

	entries, err := os.ReadDir(absDir)
	if err != nil {
		return
	}
	okSet := make(map[string]bool)
	var ready []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".ok") {
			okSet[strings.TrimSuffix(name, ".ok")] = true
		}
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, "c") && !strings.HasSuffix(name, ".ok") && okSet[name] {
			ready = append(ready, name)
		}
	}
	sort.Strings(ready)

	for _, name := range ready {
		if ctx.Err() != nil || !d.isActive() {
			return
		}
		d.processCheckResultSpoolFile(ctx, root, name)
	}
}

func (d *Daemon) processCheckResultSpoolFile(ctx context.Context, root *os.Root, name string) {
	info, err := root.Stat(name)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if maxAge := d.opts.MaxCheckResultFileAge; maxAge > 0 {
		if age := d.clk.Now().Sub(info.ModTime()); age > maxAge {
			d.errors.Add(1)
			d.logger.Warn("check_result_path file exceeds max_check_result_file_age; discarding",
				"file", name, "age", age, "max_age", maxAge)
			_ = root.Remove(name)
			_ = root.Remove(name + ".ok")
			return
		}
	}
	f, err := root.Open(name)
	if err != nil {
		return
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, maxCheckResultFileBytes+1))
	_ = f.Close()
	if readErr != nil || int64(len(raw)) > maxCheckResultFileBytes {
		d.errors.Add(1)
		d.logger.Warn("check_result_path file unreadable or oversized; removing", "file", name, "err", readErr)
		_ = root.Remove(name)
		_ = root.Remove(name + ".ok")
		return
	}

	checks, parseErr := parseCheckResultSpoolEntries(textenc.DecodeBytes(raw))
	if parseErr != nil {
		d.errors.Add(1)
		d.logger.Warn("invalid check_result_path file; removing", "file", name, "err", parseErr)
		_ = root.Remove(name)
		_ = root.Remove(name + ".ok")
		return
	}

	retry := false
	for _, entry := range checks {
		var subErr error
		if !entry.FinishTime.IsZero() {
			subErr = d.ForwardCommand(ctx, entry.toExternalCommand())
		} else {
			subErr = d.SubmitPassive(ctx, entry.toPassiveRequest())
		}
		if subErr != nil {
			if isTransientRouteErr(subErr) {
				retry = true
			} else {
				d.errors.Add(1)
				d.logger.Warn("check_result_path passive submit rejected", "file", name, "host", entry.HostName, "service", entry.ServiceDesc, "err", subErr)
			}
		}
	}
	if !retry {
		_ = root.Remove(name)
		_ = root.Remove(name + ".ok")
	}
}

func parseSpoolUnixFloat(raw string) (time.Time, bool) {
	sec, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	whole := int64(sec)
	nsec := int64((sec - float64(whole)) * 1e9)
	return time.Unix(whole, nsec).UTC(), true
}

// parseCheckResultSpool parses a classic Nagios check_result_path file into RPC PassiveCheckRequests.
func parseCheckResultSpool(content string) ([]rpc.PassiveCheckRequest, error) {
	entries, err := parseCheckResultSpoolEntries(content)
	if err != nil {
		return nil, err
	}
	out := make([]rpc.PassiveCheckRequest, len(entries))
	for i, e := range entries {
		out[i] = e.toPassiveRequest()
	}
	return out, nil
}

// parseCheckResultSpoolEntries parses Nagios 4 check_result_path stanzas preserving
// finish_time, start_time, latency, early_timeout, exited_ok, check_type, scheduled_check,
// and reschedule_check metadata.
func parseCheckResultSpoolEntries(content string) ([]spoolCheckResult, error) {
	var (
		out     []spoolCheckResult
		cur     map[string]string
		inBlock bool
	)
	flush := func() error {
		if !inBlock || len(cur) == 0 {
			cur = nil
			inBlock = false
			return nil
		}
		host := strings.TrimSpace(cur["host_name"])
		if host == "" {
			cur = nil
			inBlock = false
			return nil
		}
		rc := 0
		if rcStr := strings.TrimSpace(cur["return_code"]); rcStr != "" {
			parsed, err := strconv.Atoi(rcStr)
			if err != nil || parsed < 0 || parsed > 3 {
				return fmt.Errorf("invalid return_code %q for host %q", rcStr, host)
			}
			rc = parsed
		} else {
			return fmt.Errorf("missing return_code for host %q", host)
		}

		rawOut := strings.ReplaceAll(cur["output"], `\n`, "\n")
		outLine, longOut, perfRaw, _ := perfdata.SplitOutput(rawOut)

		entry := spoolCheckResult{
			HostName:    host,
			ServiceDesc: strings.TrimSpace(cur["service_description"]),
			ExitCode:    rc,
			Output:      outLine,
			LongOutput:  longOut,
			PerfdataRaw: perfRaw,
			ExitedOK:    true,
		}
		if st, ok := parseSpoolUnixFloat(cur["start_time"]); ok {
			entry.StartTime = st
		}
		if ft, ok := parseSpoolUnixFloat(cur["finish_time"]); ok {
			entry.FinishTime = ft
		}
		if latStr := strings.TrimSpace(cur["latency"]); latStr != "" {
			if lat, err := strconv.ParseFloat(latStr, 64); err == nil && lat >= 0 {
				entry.Latency = lat
			}
		}
		if ctStr := strings.TrimSpace(cur["check_type"]); ctStr != "" {
			if ct, err := strconv.Atoi(ctStr); err == nil {
				entry.CheckType = ct
			}
		}
		if v := strings.TrimSpace(cur["scheduled_check"]); v == "1" {
			entry.ScheduledCheck = true
		}
		if v := strings.TrimSpace(cur["reschedule_check"]); v == "1" {
			entry.RescheduleCheck = true
		}
		if v := strings.TrimSpace(cur["early_timeout"]); v == "1" {
			entry.EarlyTimeout = true
			entry.ExitCode = 2
			if entry.Output == "" {
				entry.Output = "CRITICAL - check timed out (early_timeout=1)"
			} else if !strings.Contains(strings.ToLower(entry.Output), "timeout") && !strings.Contains(strings.ToLower(entry.Output), "timed out") {
				entry.Output = "CRITICAL - check timed out (early_timeout=1): " + entry.Output
			}
		}
		if v := strings.TrimSpace(cur["exited_ok"]); v == "0" {
			entry.ExitedOK = false
			if !entry.EarlyTimeout {
				entry.ExitCode = 3
				if entry.Output == "" {
					entry.Output = "UNKNOWN - check did not exit cleanly (exited_ok=0)"
				} else {
					entry.Output = "UNKNOWN - check did not exit cleanly (exited_ok=0): " + entry.Output
				}
			}
		}

		out = append(out, entry)
		cur = nil
		inBlock = false
		return nil
	}

	sc := bufio.NewScanner(strings.NewReader(content))
	sc.Buffer(make([]byte, 16*1024), maxSpoolLineBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			if err := flush(); err != nil {
				return nil, err
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if !inBlock {
			cur = make(map[string]string)
			inBlock = true
		}
		cur[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// handleWSArbiterPush provides ws-arbiter compatible HTTP ingestion
// (/push_check_result and /push_host_status) accepting JSON or form-encoded payloads.
func (d *Daemon) handleWSArbiterPush(hostOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !d.isActive() {
			rpc.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errReceiverStandby.Error()})
			return
		}
		var req rpc.PassiveCheckRequest
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if strings.HasPrefix(ct, "application/json") {
			var payload struct {
				HostName           string `json:"host_name"`
				ServiceDescription string `json:"service_description"`
				ServiceDesc        string `json:"service_desc"`
				ReturnCode         *int   `json:"return_code"`
				ExitCode           *int   `json:"exit_code"`
				Output             string `json:"output"`
				PluginOutput       string `json:"plugin_output"`
				Author             string `json:"author"`
			}
			if err := rpc.DecodeJSONWithLimit(w, r, &payload, rpc.SmallMaxRPCBodyBytes); err != nil {
				writeDecodeError(w, err)
				return
			}
			req.HostName = strings.TrimSpace(payload.HostName)
			if !hostOnly {
				req.ServiceDesc = strings.TrimSpace(payload.ServiceDescription)
				if req.ServiceDesc == "" {
					req.ServiceDesc = strings.TrimSpace(payload.ServiceDesc)
				}
			}
			if payload.ReturnCode != nil {
				req.ExitCode = *payload.ReturnCode
			} else if payload.ExitCode != nil {
				req.ExitCode = *payload.ExitCode
			}
			rawOut := payload.Output
			if rawOut == "" {
				rawOut = payload.PluginOutput
			}
			outLine, longOut, perfRaw, _ := perfdata.SplitOutput(rawOut)
			req.Output = outLine
			req.LongOutput = longOut
			req.PerfdataRaw = perfRaw
			req.Author = payload.Author
		} else {
			r.Body = http.MaxBytesReader(w, r.Body, rpc.SmallMaxRPCBodyBytes)
			if err := r.ParseForm(); err != nil {
				rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid form payload: %v", err)})
				return
			}
			req.HostName = strings.TrimSpace(r.FormValue("host_name"))
			if !hostOnly {
				req.ServiceDesc = strings.TrimSpace(r.FormValue("service_description"))
				if req.ServiceDesc == "" {
					req.ServiceDesc = strings.TrimSpace(r.FormValue("service_desc"))
				}
			}
			codeRaw := strings.TrimSpace(r.FormValue("return_code"))
			if codeRaw == "" {
				codeRaw = strings.TrimSpace(r.FormValue("exit_code"))
			}
			code, err := strconv.Atoi(codeRaw)
			if err != nil {
				rpc.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("invalid return_code %q", codeRaw)})
				return
			}
			req.ExitCode = code
			rawOut := r.FormValue("output")
			if rawOut == "" {
				rawOut = r.FormValue("plugin_output")
			}
			outLine, longOut, perfRaw, _ := perfdata.SplitOutput(rawOut)
			req.Output = outLine
			req.LongOutput = longOut
			req.PerfdataRaw = perfRaw
			req.Author = r.FormValue("author")
		}
		if req.Author == "" {
			req.Author = "ws-arbiter"
		}
		if hostOnly && (req.ExitCode < 0 || req.ExitCode > 2) {
			d.errors.Add(1)
			rpc.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": fmt.Sprintf("host exit_code %d out of range [0..2]", req.ExitCode)})
			return
		}
		if err := validatePassiveCheck(req); err != nil {
			d.errors.Add(1)
			rpc.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		if err := d.SubmitPassive(r.Context(), req); err != nil {
			rpc.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		rpc.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "result": "accepted"})
	}
}
