// SPDX-License-Identifier: AGPL-3.0-or-later

// Package extcmd parses the classic Nagios/Shinken external command syntax. The commands and
// their arguments are described by the table in commands.go.
package extcmd

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// ParseExternalCommand parses classic Nagios/Shinken external command pipe syntax:
//
//	[1700000000] COMMAND_NAME;arg1;arg2;...
//
// The leading unix timestamp bracket prefix is optional; when omitted, Timestamp
// defaults to time.Now().UTC().
func ParseExternalCommand(line string, defaultAuthor string) (domain.ExternalCommand, error) {
	return ParseExternalCommandWithTime(line, defaultAuthor, time.Now().UTC())
}

// ParseExternalCommandWithTime parses an external command line using now (UTC)
// as the fallback timestamp when the leading [unix_ts] prefix is omitted.
func ParseExternalCommandWithTime(line string, defaultAuthor string, now time.Time) (domain.ExternalCommand, error) {
	body, ts, err := stripCommandTimestamp(line, now)
	if err != nil {
		return domain.ExternalCommand{}, err
	}
	if strings.IndexByte(body, 0) >= 0 {
		return domain.ExternalCommand{}, fmt.Errorf("external command must not contain NUL bytes")
	}
	parts := strings.Split(body, ";")
	name := strings.ToUpper(strings.TrimSpace(parts[0]))
	if name == "" {
		return domain.ExternalCommand{}, fmt.Errorf("missing command name")
	}
	if strings.ContainsAny(parts[0], "\r\n") {
		return domain.ExternalCommand{}, fmt.Errorf("external command must be a single line")
	}
	spec, ok := commands[name]
	if !ok {
		return domain.ExternalCommand{}, fmt.Errorf("unsupported external command %q", name)
	}
	if spec.cmd.Kind != domain.CmdPassiveCheckResult {
		if strings.ContainsAny(body, "\r\n") {
			return domain.ExternalCommand{}, fmt.Errorf("%s: external command must be a single line", name)
		}
	} else {
		// Passive check results allow multiline plugin_output (Output + LongOutput),
		// but target and status fields before plugin_output must stay single-line.
		nonOutputCount := len(spec.args) - 1
		for i := 1; i < len(parts) && i <= nonOutputCount; i++ {
			if strings.ContainsAny(parts[i], "\r\n") {
				return domain.ExternalCommand{}, fmt.Errorf("%s: target and status arguments must be single-line", name)
			}
		}
	}
	cmd := spec.cmd
	cmd.Author, cmd.Timestamp = defaultAuthor, ts
	if err := spec.parseArgs(name, parts[1:], &cmd); err != nil {
		return domain.ExternalCommand{}, err
	}
	if cmd.Kind != domain.CmdPassiveCheckResult { // its output may be long, and is kept elsewhere
		cmd.Raw = body
	}
	return cmd, nil
}

// Arguments returns the names of what a command takes, in order. known is false for a command
// that does not exist.
func Arguments(command string) (names []string, known bool) {
	described, known := commands[command]
	if !known {
		return nil, false
	}
	for _, a := range described.args {
		names = append(names, a.name)
	}
	return names, true
}

// Names lists the supported command names in alphabetical order.
func Names() []string {
	out := make([]string, 0, len(commands))
	for name := range commands {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// spec describes one command: what it does, and how its arguments complete it.
type spec struct {
	cmd  domain.ExternalCommand
	args []arg
	// prepare rewrites the arguments of a command that has several forms.
	prepare func(args []string) []string
	// check validates arguments that depend on each other.
	check func(cmd *domain.ExternalCommand) error
}

// arg describes one ";"-separated argument.
type arg struct {
	name string
	// set stores the argument, given without surrounding spaces unless raw is set.
	set func(cmd *domain.ExternalCommand, v string) error
	// optional arguments may be left empty or out; they come last.
	optional bool
	// filled arguments identify the target: leaving one empty is a usage error.
	filled bool
	// rest marks a last argument that keeps the ";" it contains.
	rest bool
	raw  bool
}

func (s *spec) usage() string {
	var b strings.Builder
	closing := ""
	for i, a := range s.args {
		sep := ";"
		if i == 0 {
			sep = ""
		}
		if a.optional && closing == "" {
			sep, closing = "["+sep, "]"
		}
		b.WriteString(sep + "<" + a.name + ">")
	}
	return b.String() + closing
}

func (s *spec) parseArgs(name string, args []string, cmd *domain.ExternalCommand) error {
	if s.prepare != nil {
		args = s.prepare(args)
	}
	for i, a := range s.args {
		v := ""
		if i < len(args) {
			v = args[i]
			if a.rest {
				v = strings.Join(args[i:], ";")
			}
			if !a.raw {
				v = strings.TrimSpace(v)
			}
		}
		if (i >= len(args) && !a.optional) || (v == "" && a.filled) {
			return fmt.Errorf("%s requires %s", name, s.usage())
		}
		if a.optional && v == "" {
			continue
		}
		if err := a.set(cmd, v); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if s.check != nil {
		if err := s.check(cmd); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func stripCommandTimestamp(line string, now time.Time) (string, time.Time, error) {
	raw := strings.TrimSpace(line)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("empty external command")
	}
	ts := now.UTC()
	if now.IsZero() {
		ts = time.Now().UTC()
	}
	if !strings.HasPrefix(raw, "[") {
		return raw, ts, nil
	}
	closeIdx := strings.IndexByte(raw, ']')
	if closeIdx < 0 {
		return "", time.Time{}, fmt.Errorf("malformed timestamp prefix: missing ']'")
	}
	ts, err := parseUnixTime(raw[1:closeIdx], "timestamp")
	if err != nil {
		return "", time.Time{}, err
	}
	body := strings.TrimSpace(raw[closeIdx+1:])
	if body == "" {
		return "", time.Time{}, fmt.Errorf("missing command name after timestamp")
	}
	return body, ts, nil
}
