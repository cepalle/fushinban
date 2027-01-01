// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/cepalle/fushinban/internal/macro"
)

var (
	standaloneArgRe = regexp.MustCompile(`^\$ARG\d+\$$`)
	mailPipeSinkRe  = regexp.MustCompile(`(?i)\|\s*"?(?:[^\s"|;&]*/)?(?:mail|mailx|sendmail)"?(?:$|[\s|;&])`)
)

type flagSpec struct {
	rename  string
	takeArg bool
}

// convertLegacyCommandLine rewrites common Nagios/Shinken plugin command lines into
// pure-Go Fushinban builtin:// invocations while preserving custom scripts safely.
func convertLegacyCommandLine(objLabel, cmdLine string) (string, *MigrationItem, *MigrationItem) {
	trimmed := strings.TrimSpace(cmdLine)
	if trimmed == "" || strings.HasPrefix(strings.ToLower(trimmed), "builtin://") {
		return trimmed, nil, nil
	}

	// Detect classic Nagios shell mail notification pipelines (printf ... | mail ...).
	if mailPipeSinkRe.MatchString(trimmed) {
		converted := "builtin://notify_smtp"
		return converted, &MigrationItem{
			Severity: "converted",
			Category: "plugin",
			Object:   objLabel,
			Before:   trimmed,
			After:    converted,
			Message:  "Converted legacy shell mail pipeline to built-in Go SMTP notifier (configure FUSHINBAN_SMTP_HOST / FUSHINBAN_SMTP_FROM, or switch to builtin://notify_log).",
		}, nil
	}

	tokens, err := macro.SplitCommandLine(trimmed)
	if err != nil {
		return trimmed, nil, &MigrationItem{
			Severity: "warning",
			Category: "plugin",
			Object:   objLabel,
			Before:   trimmed,
			Message:  fmt.Sprintf("Could not tokenize legacy command line (%v); preserved unchanged.", err),
		}
	}
	if len(tokens) == 0 {
		return trimmed, nil, nil
	}

	execTok := tokens[0]
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(execTok, `\`, "/")))
	if idx := strings.LastIndexAny(base, "/$"); idx >= 0 && strings.HasPrefix(execTok, "$") {
		if slash := strings.LastIndex(execTok, "/"); slash >= 0 {
			base = strings.ToLower(execTok[slash+1:])
		}
	}
	args := tokens[1:]

	rewrite := func(builtin string, specs map[string]flagSpec, dropWithArg map[string]bool, msg string) (string, *MigrationItem, *MigrationItem) {
		clean, argBundle, unknownFlag := filterPluginFlags(args, specs, dropWithArg)
		if unknownFlag != "" {
			warn := &MigrationItem{
				Severity: "warning",
				Category: "plugin",
				Object:   objLabel,
				Before:   trimmed,
				Message:  fmt.Sprintf("Unsupported flag %q on legacy plugin %q; preserved original command unchanged. Enable --allow-external-plugins --plugin-dir or rewrite manually.", unknownFlag, base),
			}
			if bundle := findStandaloneArgBundle(args); bundle != "" {
				warn = mergeMigrationWarning(warn, objLabel, trimmed, "",
					standaloneArgBundleWarningMessage(bundle, base))
			}
			return trimmed, nil, warn
		}
		after := strings.TrimSpace(builtin + " " + formatCommandArgs(clean))
		var warn *MigrationItem
		if argBundle != "" {
			warn = &MigrationItem{
				Severity: "warning",
				Category: "macro",
				Object:   objLabel,
				Before:   trimmed,
				After:    after,
				Message:  fmt.Sprintf("Standalone %s flag bundle detected in %s; verify whether service check_command arguments supply bundled flags that must be split into explicit %s flags.", argBundle, base, builtin),
			}
		}
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: msg,
		}, warn
	}

	switch base {
	case "check_http":
		if certArgs, isCert := convertCheckHTTPToTLS(args); isCert {
			after := strings.TrimSpace("builtin://check_tls " + formatCommandArgs(certArgs))
			return after, &MigrationItem{
				Severity: "converted", Category: "plugin", Object: objLabel,
				Before: trimmed, After: after,
				Message: "Converted legacy `check_http -C` TLS expiry check to pure-Go `builtin://check_tls`.",
			}, nil
		}
		httpSpecs := map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-I": {takeArg: true}, "--IP-address": {rename: "-I", takeArg: true},
			"--sni": {takeArg: false},
			"-u":    {takeArg: true}, "--url": {rename: "-u", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-j": {takeArg: true}, "--method": {rename: "-j", takeArg: true},
			"-P": {takeArg: true}, "--post": {rename: "-P", takeArg: true},
			"-T": {takeArg: true}, "--content-type": {rename: "-T", takeArg: true},
			"-a": {takeArg: true}, "--authorization": {rename: "-a", takeArg: true},
			"-e": {takeArg: true}, "--expect": {rename: "-e", takeArg: true},
			"-s": {takeArg: true}, "--string": {rename: "-s", takeArg: true},
			"-r": {takeArg: true}, "--regex": {rename: "-r", takeArg: true},
			"-R": {takeArg: true}, "--eregi": {rename: "-R", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
			"-S": {takeArg: false}, "--ssl": {rename: "-S", takeArg: false},
			// Nagios legacy `-k` sends a custom HTTP header, whereas builtin://check_http
			// uses `-k` for skip-TLS-verify and `--header` for custom HTTP headers.
			"-k": {rename: "--header", takeArg: true}, "--header": {takeArg: true},
		}
		httpDrops := map[string]bool{"-t": true, "--timeout": true, "-f": true, "--onredirect": true}
		after, conv, warn := rewrite("builtin://check_http", httpSpecs, httpDrops,
			"Converted legacy `check_http` plugin to pure-Go `builtin://check_http` (legacy `-k` headers mapped to `--header`).")
		return after, conv, warn

	case "check_tcp":
		return rewrite("builtin://check_tcp", map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-s": {takeArg: true}, "--send": {rename: "-s", takeArg: true},
			"-e": {takeArg: true}, "--expect": {rename: "-e", takeArg: true},
			"-q": {takeArg: true}, "--quit": {rename: "-q", takeArg: true},
			"-S": {takeArg: false}, "--ssl": {rename: "-S", takeArg: false},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true},
			"Converted legacy `check_tcp` plugin to pure-Go `builtin://check_tcp`.")

	case "check_dns":
		return rewrite("builtin://check_dns", map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-s": {takeArg: true}, "--server": {rename: "-s", takeArg: true},
			"-q": {takeArg: true}, "--querytype": {rename: "-q", takeArg: true},
			"-A": {takeArg: false}, "--expect-authority": {rename: "-A", takeArg: false},
			"-a": {takeArg: true}, "--expected-address": {rename: "-a", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true},
			"Converted legacy `check_dns` plugin to pure-Go `builtin://check_dns`.")

	case "check_smtp":
		return rewrite("builtin://check_smtp", map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-S": {rename: "--starttls", takeArg: false}, "--starttls": {takeArg: false},
			"-A": {takeArg: true}, "--authtype": {rename: "-A", takeArg: true},
			"-U": {takeArg: true}, "--authuser": {rename: "-U", takeArg: true},
			"-P": {takeArg: true}, "--authpass": {rename: "-P", takeArg: true},
			"-C": {takeArg: true}, "--command": {rename: "-C", takeArg: true},
			"-e": {takeArg: true}, "--expect": {rename: "-e", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true},
			"Converted legacy `check_smtp` plugin to pure-Go `builtin://check_smtp`.")

	case "check_ssh":
		return rewrite("builtin://check_ssh", map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-e": {takeArg: true}, "--expect": {rename: "-e", takeArg: true},
			"-r": {takeArg: true}, "--remote-version": {rename: "-r", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true},
			"Converted legacy `check_ssh` plugin to pure-Go `builtin://check_ssh`.")

	case "check_ping", "check_icmp":
		specs := map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
			"-n": {takeArg: true},
			"-t": {takeArg: true}, "--timeout": {rename: "-t", takeArg: true},
		}
		if base == "check_ping" {
			specs["-p"] = flagSpec{rename: "-n", takeArg: true}
			specs["--packets"] = flagSpec{rename: "-n", takeArg: true}
		} else {
			specs["-p"] = flagSpec{takeArg: true}
		}
		return rewrite("builtin://check_icmp", specs, map[string]bool{"-4": false, "-6": false},
			fmt.Sprintf("Converted legacy `%s` plugin to pure-Go `builtin://check_icmp`.", base))

	case "check_snmp":
		return rewrite("builtin://check_snmp", map[string]flagSpec{
			"-H": {takeArg: true}, "--hostname": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-P": {takeArg: true}, "--protocol": {rename: "-P", takeArg: true},
			"-C": {takeArg: true}, "--community": {rename: "-C", takeArg: true},
			"-U": {takeArg: true}, "--username": {rename: "-U", takeArg: true},
			"-L": {takeArg: true}, "--seclevel": {rename: "-L", takeArg: true},
			"-a": {takeArg: true}, "--authprotocol": {rename: "-a", takeArg: true},
			"-A": {takeArg: true}, "--authpasswd": {rename: "-A", takeArg: true},
			"-x": {takeArg: true}, "--privprotocol": {rename: "-x", takeArg: true},
			"-X": {takeArg: true}, "--privpasswd": {rename: "-X", takeArg: true},
			"-E": {takeArg: true}, "--contextengineid": {rename: "-E", takeArg: true},
			"-n": {takeArg: true}, "--context": {rename: "-n", takeArg: true},
			"-o": {takeArg: true}, "--oid": {rename: "-o", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
			"-s": {takeArg: true}, "--string": {rename: "-s", takeArg: true},
			"-l": {takeArg: true}, "--label": {rename: "-l", takeArg: true},
			"-r": {takeArg: true}, "--retries": {rename: "-r", takeArg: true},
		}, map[string]bool{"-v": false, "--verbose": false, "-t": true, "--timeout": true},
			"Converted legacy `check_snmp` plugin to pure-Go SNMPv1/v2c/v3 `builtin://check_snmp`.")

	case "check_nrpe":
		after, conv, warn := rewrite("builtin://check_nrpe", map[string]flagSpec{
			"-H": {takeArg: true}, "--host": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-c": {takeArg: true}, "--command": {rename: "-c", takeArg: true},
			"-a": {takeArg: true}, "--args": {rename: "-a", takeArg: true},
			"-n": {takeArg: false}, "--no-ssl": {rename: "-n", takeArg: false},
			"-S": {takeArg: false},
			"-k": {takeArg: false},
		}, map[string]bool{"-t": true, "--timeout": true, "-2": false, "-3": false},
			"Converted legacy `check_nrpe` plugin to pure-Go binary NRPE v2 `builtin://check_nrpe`.")
		if conv != nil && hasPluginFlag(args, "-3", "", false) {
			warn = mergeMigrationWarning(warn, objLabel, trimmed, after,
				"Dropped `-3` (NRPE v3) on legacy `check_nrpe`: pure-Go `builtin://check_nrpe` uses binary NRPE v2; verify the target daemon accepts NRPE v2 or keep external `check_nrpe`.")
		}
		return after, conv, warn

	case "check_ssl_cert":
		return rewrite("builtin://check_tls", map[string]flagSpec{
			"-H": {takeArg: true}, "--host": {rename: "-H", takeArg: true},
			"-p": {takeArg: true}, "--port": {rename: "-p", takeArg: true},
			"-w": {takeArg: true}, "--warning": {rename: "-w", takeArg: true},
			"-c": {takeArg: true}, "--critical": {rename: "-c", takeArg: true},
		}, map[string]bool{"-t": true, "--timeout": true},
			"Converted legacy `check_ssl_cert` plugin to pure-Go `builtin://check_tls`.")

	case "check_dummy":
		after := strings.TrimSpace("builtin://check_dummy " + formatCommandArgs(args))
		return after, &MigrationItem{
			Severity: "converted", Category: "plugin", Object: objLabel,
			Before: trimmed, After: after,
			Message: "Converted legacy `check_dummy` plugin to pure-Go `builtin://check_dummy`.",
		}, nil
	}

	warn := &MigrationItem{
		Severity: "warning",
		Category: "plugin",
		Object:   objLabel,
		Before:   trimmed,
		Message:  fmt.Sprintf("Custom external plugin %q preserved as-is; enable --allow-external-plugins --plugin-dir or replace with a builtin:// check.", base),
	}
	if bundle := findStandaloneArgBundle(args); bundle != "" {
		warn = mergeMigrationWarning(warn, objLabel, trimmed, "",
			standaloneArgBundleWarningMessage(bundle, base))
	}
	return trimmed, nil, warn
}

func standaloneArgBundleWarningMessage(bundle, pluginBase string) string {
	return fmt.Sprintf("Standalone %s flag bundle detected in preserved external plugin %q: Fushinban tokenizes command_line before expanding macros (macro.ResolveArgs), so multi-flag values passed via %s remain a single argv token and must be split into explicit flags in command_line.", bundle, pluginBase, bundle)
}

// findStandaloneArgBundle detects a standalone $ARGn$ token that is not an argument
// to a preceding -flag/--flag (e.g. "check_custom -H $HOSTADDRESS$ $ARG1$" or
// "check_custom --host=$HOSTADDRESS$ $ARG1$").
func findStandaloneArgBundle(args []string) string {
	for i, tok := range args {
		if !standaloneArgRe.MatchString(tok) {
			continue
		}
		if i == 0 {
			return tok
		}
		prev := args[i-1]
		if !strings.HasPrefix(prev, "-") || prev == "-" || strings.ContainsRune(prev, '=') {
			return tok
		}
	}
	return ""
}

func warnPreservedExternalArgBundle(objLabel, cmdLine string) *MigrationItem {
	tokens, err := macro.SplitCommandLine(strings.TrimSpace(cmdLine))
	if err != nil || len(tokens) < 2 {
		return nil
	}
	execTok := tokens[0]
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(execTok, `\`, "/")))
	if base == "check_dummy" {
		return nil
	}
	bundle := findStandaloneArgBundle(tokens[1:])
	if bundle == "" {
		return nil
	}
	return &MigrationItem{
		Severity: "warning",
		Category: "macro",
		Object:   objLabel,
		Before:   strings.TrimSpace(cmdLine),
		Message:  standaloneArgBundleWarningMessage(bundle, base),
	}
}

func convertCheckHTTPToTLS(args []string) ([]string, bool) {
	hasCert := false
	var host, port, warnDays, critDays string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch tok {
		case "-C", "--certificate":
			hasCert = true
			if i+1 < len(args) {
				i++
				parts := strings.Split(args[i], ",")
				warnDays = strings.TrimSpace(parts[0])
				if len(parts) > 1 {
					critDays = strings.TrimSpace(parts[1])
				}
			}
		case "-H", "--hostname", "-I":
			if i+1 < len(args) {
				i++
				host = args[i]
			}
		case "-p", "--port":
			if i+1 < len(args) {
				i++
				port = args[i]
			}
		case "-S", "--ssl":
			// implicit TLS flag is implied by builtin://check_tls
		case "-t", "--timeout":
			if i+1 < len(args) {
				i++
			}
		default:
			if strings.HasPrefix(tok, "-") && tok != "-" {
				return nil, false
			}
		}
	}
	if !hasCert {
		return nil, false
	}
	var out []string
	if host != "" {
		out = append(out, "-H", host)
	}
	if port != "" {
		out = append(out, "-p", port)
	}
	if warnDays != "" {
		out = append(out, "-w", warnDays)
	}
	if critDays != "" {
		out = append(out, "-c", critDays)
	}
	return out, true
}

func filterPluginFlags(args []string, allowed map[string]flagSpec, dropWithArg map[string]bool) ([]string, string, string) {
	var out []string
	var standaloneArg string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		flagName := tok
		inlineVal := ""
		hasInline := false
		if strings.HasPrefix(tok, "--") {
			if eq := strings.IndexByte(tok, '='); eq > 0 {
				flagName = tok[:eq]
				inlineVal = tok[eq+1:]
				hasInline = true
			}
		} else if len(tok) > 2 && strings.HasPrefix(tok, "-") {
			if spec, ok := allowed[tok[:2]]; ok && spec.takeArg {
				flagName = tok[:2]
				inlineVal = tok[2:]
				hasInline = true
			}
		}
		if spec, ok := allowed[flagName]; ok {
			if hasInline && !spec.takeArg {
				return nil, "", tok
			}
			name := flagName
			if spec.rename != "" {
				name = spec.rename
			}
			if spec.takeArg {
				if hasInline {
					out = append(out, name, inlineVal)
				} else if i+1 < len(args) {
					i++
					out = append(out, name, args[i])
				} else {
					return nil, "", tok
				}
			} else {
				out = append(out, name)
			}
			continue
		}
		if takesArg, drop := dropWithArg[flagName]; drop {
			if takesArg && !hasInline && i+1 < len(args) {
				i++
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			return nil, "", tok
		}
		if standaloneArg == "" && standaloneArgRe.MatchString(tok) {
			standaloneArg = tok
		}
		out = append(out, tok)
	}
	return out, standaloneArg, ""
}

// formatCommandArgs joins argv tokens back into a command_line string, quoting
// only tokens that contain whitespace or quotes so macro.SplitCommandLine round-trips cleanly.
func formatCommandArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\r\n\"'") {
			escaped := strings.ReplaceAll(a, `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			parts[i] = `"` + escaped + `"`
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

func hasPluginFlag(args []string, shortFlag, longFlag string, takesArg bool) bool {
	for _, tok := range args {
		if tok == shortFlag || (longFlag != "" && tok == longFlag) {
			return true
		}
		if takesArg {
			if shortFlag != "" && len(tok) > len(shortFlag) && strings.HasPrefix(tok, shortFlag) {
				return true
			}
			if longFlag != "" && strings.HasPrefix(tok, longFlag+"=") {
				return true
			}
		}
	}
	return false
}

func mergeMigrationWarning(existing *MigrationItem, objLabel, before, after, msg string) *MigrationItem {
	if existing == nil {
		return &MigrationItem{
			Severity: "warning",
			Category: "plugin",
			Object:   objLabel,
			Before:   before,
			After:    after,
			Message:  msg,
		}
	}
	existing.Message = existing.Message + " " + msg
	return existing
}
