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
	// defaultMaxCheckResultFileAge is the value Nagios uses for max_check_result_file_age.
	defaultMaxCheckResultFileAge = time.Hour
	checkResultReadySuffix       = ".ok"
)

// spoolCheckResult is one stanza of a check_result_path file, kept as text so that what a
// Scheduler could not take yet can be written back.
type spoolCheckResult struct {
	command domain.ExternalCommand
	text    string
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
		if name, ok := strings.CutSuffix(e.Name(), checkResultReadySuffix); ok && !e.IsDir() {
			okSet[name] = true
		}
	}
	for _, e := range entries {
		if name := e.Name(); !e.IsDir() && strings.HasPrefix(name, "c") && okSet[name] {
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
	d.mu.RLock()
	maxAge := d.maxResultAge
	d.mu.RUnlock()
	if age := d.clk.Now().Sub(info.ModTime()); maxAge > 0 && age > maxAge {
		d.dropCheckResultFile(root, name, "older than max_check_result_file_age", "age", age, "max_age", maxAge)
		return
	}
	f, err := root.Open(name)
	if err != nil {
		return
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, maxCheckResultFileBytes+1))
	if readErr = errors.Join(readErr, f.Close()); readErr != nil || int64(len(raw)) > maxCheckResultFileBytes {
		d.dropCheckResultFile(root, name, "unreadable or oversized", "err", readErr)
		return
	}
	checks, parseErr := parseCheckResultSpool(textenc.DecodeBytes(raw))
	if parseErr != nil {
		d.dropCheckResultFile(root, name, "invalid", "err", parseErr)
		return
	}

	var remaining []string
	for _, entry := range checks {
		subErr := d.ForwardCommand(ctx, entry.command)
		if classifyCommandError(subErr) == dispositionRetry {
			remaining = append(remaining, entry.text)
		} else if subErr != nil {
			d.logger.Warn("check_result_path passive submit rejected", "file", name,
				"host", entry.command.HostName, "service", entry.command.ServiceDesc, "err", subErr)
		}
	}
	switch len(remaining) {
	case 0:
		d.removeCheckResultFile(root, name)
	case len(checks):
	default:
		// What was delivered must not be sent again with the rest.
		if err := keepCheckResults(root, name, remaining, info.ModTime()); err != nil {
			d.errors.Add(1)
			d.logger.Warn("check_result_path file could not be shortened; results will be sent again", "file", name, "err", err)
		}
	}
}

func keepCheckResults(root *os.Root, name string, stanzas []string, modTime time.Time) error {
	staged := "." + name + ".tmp"
	if err := root.WriteFile(staged, []byte(strings.Join(stanzas, "\n")), 0o600); err != nil {
		return err
	}
	// The age of the file is that of its results.
	return errors.Join(root.Chtimes(staged, modTime, modTime), root.Rename(staged, name))
}

func (d *Daemon) dropCheckResultFile(root *os.Root, name, reason string, args ...any) {
	d.errors.Add(1)
	d.logger.Warn("check_result_path file dropped: "+reason, append([]any{"file", name}, args...)...)
	d.removeCheckResultFile(root, name)
}

func (d *Daemon) removeCheckResultFile(root *os.Root, name string) {
	for _, path := range []string{name, name + checkResultReadySuffix} {
		if err := root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			d.logger.Warn("check_result_path file not removed; its results may be sent again", "file", path, "err", err)
		}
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

// parseCheckResultSpool parses the stanzas of a Nagios check_result_path file.
func parseCheckResultSpool(content string) ([]spoolCheckResult, error) {
	var (
		out   []spoolCheckResult
		cur   = make(map[string]string)
		lines []string
	)
	flush := func() error {
		if strings.TrimSpace(cur["host_name"]) != "" {
			cmd, err := checkResultCommand(cur)
			if err != nil {
				return err
			}
			out = append(out, spoolCheckResult{command: cmd, text: strings.Join(lines, "\n") + "\n"})
		}
		clear(cur)
		lines = nil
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
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		cur[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// checkResultCommand turns the fields of a stanza into a passive result.
func checkResultCommand(fields map[string]string) (domain.ExternalCommand, error) {
	host := fields["host_name"]
	raw, ok := fields["return_code"]
	if !ok || raw == "" {
		return domain.ExternalCommand{}, fmt.Errorf("missing return_code for host %q", host)
	}
	code, err := strconv.Atoi(raw)
	if err != nil || code < 0 || code > 3 {
		return domain.ExternalCommand{}, fmt.Errorf("invalid return_code %q for host %q", raw, host)
	}
	cmd := domain.ExternalCommand{
		Kind:        domain.CmdPassiveCheckResult,
		ObjectType:  domain.ObjectHost,
		HostName:    host,
		ServiceDesc: fields["service_description"],
		ExitCode:    code,
		Author:      "check_result_path",
	}
	if cmd.ServiceDesc != "" {
		cmd.ObjectType = domain.ObjectService
	}
	cmd.Output, cmd.LongOutput, cmd.PerfdataRaw, _ = perfdata.SplitOutput(strings.ReplaceAll(fields["output"], `\n`, "\n"))
	if t, ok := parseSpoolUnixFloat(fields["finish_time"]); ok {
		cmd.Timestamp = t
	}
	switch {
	case fields["early_timeout"] == "1":
		// The Scheduler knows which state service_check_timeout_state asks for.
		cmd.TimedOut, cmd.ExitCode = true, 2
		cmd.Output = withReason("CRITICAL - check timed out", cmd.Output)
	case fields["exited_ok"] == "0":
		cmd.ExitCode = 3
		cmd.Output = withReason("UNKNOWN - check did not exit cleanly", cmd.Output)
	}
	return cmd, nil
}

func withReason(reason, output string) string {
	if output == "" {
		return reason
	}
	return reason + ": " + output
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
