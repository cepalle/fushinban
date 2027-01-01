// SPDX-License-Identifier: AGPL-3.0-or-later

// Package snmptrap decides what an SNMP trap says of the hosts and services.
package snmptrap

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/plugins"
)

const (
	defaultOutput = "SNMP trap $O $*"
	// maxOutputBytes bounds a text made of what the network sent.
	maxOutputBytes = 4096
)

// Result is what a trap says of one or several hosts, or of a service of theirs.
type Result struct {
	Rule        string
	Hosts       []string
	ServiceDesc string
	ExitCode    int
	Output      string
}

// Rules are the snmptrap objects of a configuration, ready to be used.
type Rules struct {
	rules   []rule
	senders map[string][]string
}

type rule struct {
	domain.SNMPTrapRule
	prefix  string // of the OIDs, with its final dot; "" for an exact one
	matches *regexp.Regexp
}

// Validate reports what is wrong with a rule.
func Validate(r *domain.SNMPTrapRule) error {
	_, err := compile(r)
	return err
}

func compile(r *domain.SNMPTrapRule) (rule, error) {
	out := rule{SNMPTrapRule: *r}
	oid := r.OID
	switch {
	case oid == "":
		return out, errors.New("missing trap_oid")
	case oid == "*":
		out.prefix = "*"
	case strings.HasSuffix(oid, ".*"):
		out.prefix = strings.TrimSuffix(oid, "*")
		oid = strings.TrimSuffix(oid, ".*")
	}
	if out.prefix != "*" && !isOID(oid) {
		return out, fmt.Errorf("invalid trap_oid %q (expected numbers, such as 1.3.6.1.6.3.1.1.5.3)", r.OID)
	}
	if (r.Variable == "") != (r.Matches == "") {
		return out, errors.New("variable and variable_matches go together")
	}
	if r.Variable != "" {
		if n, err := strconv.Atoi(r.Variable); (err != nil || n < 1) && !isOID(r.Variable) {
			return out, fmt.Errorf("invalid variable %q (expected a position from 1, or an OID)", r.Variable)
		}
		re, err := regexp.Compile(r.Matches)
		if err != nil {
			return out, fmt.Errorf("invalid variable_matches: %w", err)
		}
		out.matches = re
	}
	return out, nil
}

func isOID(s string) bool {
	if !strings.Contains(s, ".") {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

// New prepares the rules of a configuration. The most precise come first: those about a variable,
// then exact OIDs, then the longest prefixes.
func New(cfg *domain.SNMPTrapConfig) (*Rules, error) {
	out := &Rules{}
	if cfg == nil {
		return out, nil
	}
	out.senders = cfg.Senders
	for i := range cfg.Rules {
		r, err := compile(&cfg.Rules[i])
		if err != nil {
			return nil, fmt.Errorf("snmptrap %q: %w", cfg.Rules[i].Name, err)
		}
		out.rules = append(out.rules, r)
	}
	slices.SortStableFunc(out.rules, func(a, b rule) int {
		return cmp.Or(
			rank(a.prefix != "", b.prefix != ""),
			cmp.Compare(len(b.prefix), len(a.prefix)),
			rank(a.matches == nil, b.matches == nil),
			strings.Compare(a.Name, b.Name),
		)
	})
	return out, nil
}

func rank(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	default:
		return 1
	}
}

// Len returns the number of rules.
func (r *Rules) Len() int { return len(r.rules) }

// Match returns what the first rule for the trap says. It returns false when no rule is about it, or
// when no host has the address of its sender.
func (r *Rules) Match(trap *plugins.Trap) (Result, bool) {
	for i := range r.rules {
		ru := &r.rules[i]
		if !ru.covers(trap) {
			continue
		}
		hosts := []string{ru.HostName}
		senderAddr := cmp.Or(address(trap.Source), address(trap.Agent))
		if ru.HostName == "" {
			// Match authenticated UDP source IP BEFORE payload trap.Agent so a monitored
			// sender cannot spoof alerts for another host by forging agent-addr/snmpTrapAddress.
			// Only fall back to trap.Agent when trap.Source is not a known sender (e.g. a relay).
			if src := address(trap.Source); src != "" {
				if hosts = r.senders[src]; len(hosts) > 0 {
					senderAddr = src
				}
			}
			if len(hosts) == 0 {
				if ag := address(trap.Agent); ag != "" {
					if hosts = r.senders[ag]; len(hosts) > 0 {
						senderAddr = ag
					}
				}
			}
		}
		if len(hosts) == 0 {
			return Result{Rule: ru.Name}, false
		}
		return Result{
			Rule: ru.Name, Hosts: hosts, ServiceDesc: ru.ServiceDesc, ExitCode: ru.ExitCode,
			Output: expand(cmp.Or(ru.Output, defaultOutput), trap, senderAddr),
		}, true
	}
	return Result{}, false
}

func address(ip netip.Addr) string {
	if !ip.IsValid() {
		return ""
	}
	return ip.Unmap().WithZone("").String()
}

func (r *rule) covers(trap *plugins.Trap) bool {
	switch {
	case r.prefix == "*":
	case r.prefix != "":
		if !strings.HasPrefix(trap.OID, r.prefix) {
			return false
		}
	case r.OID != trap.OID:
		return false
	}
	if r.matches == nil {
		return true
	}
	if n, err := strconv.Atoi(r.Variable); err == nil {
		return n <= len(trap.Variables) && r.matches.MatchString(trap.Variables[n-1].Value)
	}
	for _, v := range trap.Variables {
		if (v.OID == r.Variable || strings.HasPrefix(v.OID, r.Variable+".")) && r.matches.MatchString(v.Value) {
			return true
		}
	}
	return false
}

// expand fills a text with the content of a trap, with the variables of SNMPTT: $1 is the value of the
// first one, $* all of them, $O the OID of the trap and $A the address of its sender.
func expand(text string, trap *plugins.Trap, senderAddr string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] != '$' || i+1 == len(text) {
			b.WriteByte(text[i])
			continue
		}
		i++
		switch c := text[i]; {
		case c == '$':
			b.WriteByte('$')
		case c == 'O':
			b.WriteString(trap.OID)
		case c == 'A':
			b.WriteString(cmp.Or(senderAddr, address(trap.Source), address(trap.Agent)))
		case c == '*':
			for j, v := range trap.Variables {
				if j > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(v.Value)
			}
		case c >= '1' && c <= '9':
			end := i + 1
			for end < len(text) && text[end] >= '0' && text[end] <= '9' && end < i+3 {
				end++
			}
			if n, _ := strconv.Atoi(text[i:end]); n <= len(trap.Variables) { //nolint:errcheck // digits only
				b.WriteString(trap.Variables[n-1].Value)
			}
			i = end - 1
		default:
			b.WriteByte('$')
			b.WriteByte(c)
		}
	}
	out := strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(b.String(), "?"))
	if len(out) > maxOutputBytes {
		out = strings.ToValidUTF8(out[:maxOutputBytes], "")
	}
	return strings.TrimSpace(out)
}
