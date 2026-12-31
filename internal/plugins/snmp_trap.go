// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	snmpPDUTrapV1 = 0xA4
	snmpPDUInform = 0xA6
	snmpPDUTrapV2 = 0xA7

	oidSNMPTrapOID     = "1.3.6.1.6.3.1.1.4.1.0"
	oidSNMPTraps       = "1.3.6.1.6.3.1.1.5"
	oidSNMPTrapAddress = "1.3.6.1.6.3.18.1.3.0"

	snmpEnterpriseSpecific = 6
	// snmpTimeWindow is how late a signed message may be (RFC 3414, section 2.2.3).
	snmpTimeWindow = 150
	// maxTrapEngines bounds the devices whose clock and keys are remembered.
	maxTrapEngines = 20000
)

// ErrTrapRefused is returned for traps that carry no accepted community or user.
var ErrTrapRefused = errors.New("trap refused")

// Trap is an SNMP notification, in the form of version 2 whatever its version.
type Trap struct {
	Version int // 1, 2 or 3
	OID     string
	// Agent is the device the trap is about, when the trap tells. Relays do not change it.
	Agent     netip.Addr
	Source    netip.Addr // where the packet comes from
	Variables []TrapVariable
}

// TrapVariable is one of the values that a trap carries.
type TrapVariable struct{ OID, Value string }

// TrapUser is an SNMPv3 user allowed to send traps.
type TrapUser struct {
	Name, AuthProto, AuthPass, PrivProto, PrivPass string
}

// TrapDecoder reads traps, and refuses those of unknown senders. It is safe for concurrent use.
type TrapDecoder struct {
	communities []string
	users       map[string]snmpV3Config
	now         func() time.Time

	mu      sync.Mutex
	keys    map[string][]byte // key made from a password, slow to compute
	engines map[string]trapEngine
}

// trapEngine is the clock of a device, as its last signed trap told it.
type trapEngine struct {
	boots, time int64
	seenAt      time.Time
}

// NewTrapDecoder accepts versions 1 and 2c with one of the communities, and version 3 from the users.
func NewTrapDecoder(communities []string, users []TrapUser) (*TrapDecoder, error) {
	d := &TrapDecoder{
		communities: communities, users: make(map[string]snmpV3Config, len(users)), now: time.Now,
		keys: make(map[string][]byte), engines: make(map[string]trapEngine),
	}
	for _, u := range users {
		cfg := snmpV3Config{User: u.Name, SecLevel: "noAuthNoPriv", AuthPass: u.AuthPass, PrivPass: u.PrivPass, traps: d}
		var err error
		if u.AuthProto != "" {
			cfg.SecLevel = "authNoPriv"
			if cfg.AuthProto, err = normalizeSNMPv3AuthProto(u.AuthProto); err != nil {
				return nil, fmt.Errorf("SNMPv3 user %q: %w", u.Name, err)
			}
		}
		if u.PrivProto != "" {
			cfg.SecLevel = "authPriv"
			if cfg.PrivProto, err = normalizeSNMPv3PrivProto(u.PrivProto); err != nil {
				return nil, fmt.Errorf("SNMPv3 user %q: %w", u.Name, err)
			}
		}
		if err := cfg.validate(); err != nil {
			return nil, fmt.Errorf("SNMPv3 user %q: %w", u.Name, err)
		}
		if _, dup := d.users[u.Name]; dup {
			return nil, fmt.Errorf("SNMPv3 user %q appears twice", u.Name)
		}
		d.users[u.Name] = cfg
	}
	return d, nil
}

// ReadTrapUsers reads the createUser lines of a snmptrapd.conf file:
//
//	createUser name [SHA|SHA256|MD5 "password" [AES|DES "password"]]
func ReadTrapUsers(r io.Reader) ([]TrapUser, error) {
	var users []TrapUser
	scanner := bufio.NewScanner(r)
	for n := 1; scanner.Scan(); n++ {
		fields, err := quotedFields(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if len(fields) == 0 || !strings.EqualFold(fields[0], "createUser") {
			continue
		}
		fields = fields[1:]
		if len(fields) >= 2 && fields[0] == "-e" {
			fields = fields[2:] // the users are accepted from any device
		}
		if len(fields) != 1 && len(fields) != 3 && len(fields) != 5 {
			return nil, fmt.Errorf("line %d: expected createUser name [method \"password\" [method \"password\"]]", n)
		}
		fields = append(fields, "", "", "", "")
		users = append(users, TrapUser{Name: fields[0], AuthProto: fields[1], AuthPass: fields[2], PrivProto: fields[3], PrivPass: fields[4]})
	}
	return users, scanner.Err()
}

// quotedFields splits a line at its spaces, except those between quotes. "#" starts a comment.
func quotedFields(line string) ([]string, error) {
	var fields []string
	for {
		line = strings.TrimLeft(line, " \t\r")
		if line == "" || line[0] == '#' {
			return fields, nil
		}
		if quote := line[0]; quote == '"' || quote == '\'' {
			value, rest, closed := strings.Cut(line[1:], string(quote))
			if !closed {
				return nil, errors.New("missing closing quote")
			}
			fields, line = append(fields, value), rest
			continue
		}
		end := strings.IndexAny(line, " \t\r")
		if end < 0 {
			end = len(line)
		}
		fields, line = append(fields, line[:end]), line[end:]
	}
}

// Decode reads a packet. answer is what to send back once the trap is taken into account, nil when
// the sender expects nothing.
func (d *TrapDecoder) Decode(packet []byte, source netip.Addr) (trap *Trap, answer []byte, err error) {
	body, _, err := expectTLV(packet, asn1Sequence, "outer SEQUENCE")
	if err != nil {
		return nil, nil, err
	}
	raw, rest, err := expectTLV(body, asn1Integer, "SNMP version")
	if err != nil {
		return nil, nil, err
	}
	version, err := decodeBERInt(raw)
	if err != nil {
		return nil, nil, err
	}
	switch version {
	case snmpVersion1, snmpVersion2c:
		return d.decodeCommunity(version, rest, source)
	case snmpVersion3:
		trap, err = d.decodeV3(packet, source)
		return trap, nil, err
	default:
		return nil, nil, fmt.Errorf("unsupported SNMP version %d", version)
	}
}

func (d *TrapDecoder) decodeCommunity(version int64, rest []byte, source netip.Addr) (*Trap, []byte, error) {
	community, rest, err := expectTLV(rest, asn1OctetString, "SNMP community")
	if err != nil {
		return nil, nil, err
	}
	if !d.acceptsCommunity(community) {
		return nil, nil, fmt.Errorf("%w: unknown community", ErrTrapRefused)
	}
	tag, pdu, _, err := decodeBERTLV(rest)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case version == snmpVersion1 && tag == snmpPDUTrapV1:
		trap, err := decodeTrapV1(pdu)
		if err != nil {
			return nil, nil, err
		}
		trap.Source = source
		return trap, nil, nil
	case version == snmpVersion2c && (tag == snmpPDUTrapV2 || tag == snmpPDUInform):
		vars, err := decodeTrapPDU(pdu)
		if err != nil {
			return nil, nil, err
		}
		trap, err := trapOf(vars)
		if err != nil {
			return nil, nil, err
		}
		trap.Version, trap.Source = 2, source
		if tag == snmpPDUTrapV2 {
			return trap, nil, nil
		}
		// The answer to an inform request is the same message, as a response.
		answer := encodeBERInt(version)
		answer = append(answer, encodeBERTLV(asn1OctetString, community)...)
		answer = append(answer, encodeBERTLV(snmpPDUGetResponse, pdu)...)
		return trap, encodeBERTLV(asn1Sequence, answer), nil
	default:
		return nil, nil, fmt.Errorf("unexpected SNMP message 0x%02x: not a trap", tag)
	}
}

func (d *TrapDecoder) acceptsCommunity(community []byte) bool {
	accepted := 0
	for _, c := range d.communities {
		accepted |= subtle.ConstantTimeCompare([]byte(c), community)
	}
	return accepted == 1
}

// decodeTrapV1 gives a trap of version 1 the form of version 2 (RFC 3584, section 3.1).
func decodeTrapV1(pdu []byte) (*Trap, error) {
	raw, rest, err := expectTLV(pdu, asn1ObjectID, "enterprise")
	if err != nil {
		return nil, err
	}
	enterprise, err := decodeBEROID(raw)
	if err != nil {
		return nil, err
	}
	address, rest, err := expectTLV(rest, asn1IPAddress, "agent-addr")
	if err != nil {
		return nil, err
	}
	var numbers [2]int64
	for i, name := range []string{"generic-trap", "specific-trap"} {
		if raw, rest, err = expectTLV(rest, asn1Integer, name); err != nil {
			return nil, err
		}
		if numbers[i], err = decodeBERInt(raw); err != nil {
			return nil, err
		}
	}
	if _, rest, err = expectTLV(rest, asn1TimeTicks, "time-stamp"); err != nil {
		return nil, err
	}
	trap := &Trap{Version: 1}
	if generic := numbers[0]; generic == snmpEnterpriseSpecific {
		trap.OID = enterprise + ".0." + strconv.FormatInt(numbers[1], 10)
	} else {
		trap.OID = oidSNMPTraps + "." + strconv.FormatInt(generic+1, 10)
	}
	if ip, ok := netip.AddrFromSlice(address); ok && !ip.IsUnspecified() {
		trap.Agent = ip
	}
	vars, err := decodeVarBinds(rest)
	if err != nil {
		return nil, err
	}
	for i := range vars {
		trap.Variables = append(trap.Variables, TrapVariable{OID: vars[i].OID, Value: vars[i].Value.StrValue})
	}
	return trap, nil
}

// decodeTrapPDU returns the variables of a trap of version 2 or 3.
func decodeTrapPDU(pdu []byte) ([]snmpVarBind, error) {
	rest := pdu
	var err error
	for _, name := range []string{"request-id", "error-status", "error-index"} {
		if _, rest, err = expectTLV(rest, asn1Integer, name); err != nil {
			return nil, err
		}
	}
	return decodeVarBinds(rest)
}

func decodeVarBinds(data []byte) ([]snmpVarBind, error) {
	list, _, err := expectTLV(data, asn1Sequence, "varbind list")
	if err != nil {
		return nil, err
	}
	var out []snmpVarBind
	for len(list) > 0 {
		if len(out) >= snmpMaxVarBinds {
			return nil, fmt.Errorf("more than %d variables", snmpMaxVarBinds)
		}
		var entry []byte
		if entry, list, err = expectTLV(list, asn1Sequence, "varbind"); err != nil {
			return nil, err
		}
		raw, rest, err := expectTLV(entry, asn1ObjectID, "varbind OID")
		if err != nil {
			return nil, err
		}
		oid, err := decodeBEROID(raw)
		if err != nil {
			return nil, err
		}
		tag, value, _, err := decodeBERTLV(rest)
		if err != nil {
			return nil, err
		}
		decoded, err := decodeSNMPValue(tag, value)
		if err != nil {
			return nil, err
		}
		out = append(out, snmpVarBind{OID: oid, Value: decoded})
	}
	return out, nil
}

// trapOf separates what a trap is from the values it carries.
func trapOf(vars []snmpVarBind) (*Trap, error) {
	trap := &Trap{}
	for i := range vars {
		oid, value := vars[i].OID, vars[i].Value.StrValue
		switch {
		case oid == oidSNMPTrapOID:
			trap.OID = value
		case i == 0: // sysUpTime.0
		case oid == oidSNMPTrapAddress:
			if ip, err := netip.ParseAddr(value); err == nil && !ip.IsUnspecified() {
				trap.Agent = ip
			}
		default:
			trap.Variables = append(trap.Variables, TrapVariable{OID: oid, Value: value})
		}
	}
	if trap.OID == "" {
		return nil, errors.New("the message does not tell which trap it is")
	}
	return trap, nil
}

func (d *TrapDecoder) decodeV3(packet []byte, source netip.Addr) (*Trap, error) {
	usm, err := readUSM(packet)
	if err != nil {
		return nil, err
	}
	cfg, known := d.users[usm.UserName]
	if !known {
		return nil, fmt.Errorf("%w: unknown user", ErrTrapRefused)
	}
	msg, err := decodeSNMPv3Packet(packet, cfg, true)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTrapRefused, err)
	}
	if cfg.SecLevel != "noAuthNoPriv" && !d.inTimeWindow(&msg.USM) {
		return nil, fmt.Errorf("%w: the message is too old, or was already received", ErrTrapRefused)
	}
	trap, err := trapOf(msg.VarBinds)
	if err != nil {
		return nil, err
	}
	trap.Version, trap.Source = 3, source
	return trap, nil
}

// readUSM reads who sent a message, before anything can be verified.
func readUSM(packet []byte) (snmpUSMParams, error) {
	rest, _, err := expectTLV(packet, asn1Sequence, "outer SEQUENCE")
	if err != nil {
		return snmpUSMParams{}, err
	}
	if _, rest, err = expectTLV(rest, asn1Integer, "msgVersion"); err != nil {
		return snmpUSMParams{}, err
	}
	if _, rest, err = expectTLV(rest, asn1Sequence, "msgGlobalData"); err != nil {
		return snmpUSMParams{}, err
	}
	raw, _, err := expectTLV(rest, asn1OctetString, "msgSecurityParameters")
	if err != nil {
		return snmpUSMParams{}, err
	}
	return decodeUSMSecurityParams(raw)
}

// inTimeWindow refuses old signed messages sent again by someone else.
func (d *TrapDecoder) inTimeWindow(usm *snmpUSMParams) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	key, now := string(usm.EngineID), d.now()
	last, known := d.engines[key]
	if known {
		expected := last.time + int64(now.Sub(last.seenAt)/time.Second)
		if usm.EngineBoots < last.boots || (usm.EngineBoots == last.boots && usm.EngineTime < expected-snmpTimeWindow) {
			return false
		}
		if usm.EngineBoots == last.boots && usm.EngineTime <= last.time {
			return true
		}
	}
	if !known && len(d.engines) >= maxTrapEngines {
		clear(d.engines)
	}
	d.engines[key] = trapEngine{boots: usm.EngineBoots, time: usm.EngineTime, seenAt: now}
	return true
}

// localizedKey returns the key of a password for one device. Making it from the password takes
// milliseconds: a decoder of traps does it once.
func (c *snmpV3Config) localizedKey(password string, engineID []byte) ([]byte, int, error) {
	if c.traps == nil {
		return snmpDeriveLocalizedKey(password, engineID, c.AuthProto)
	}
	newHash, macLen, err := snmpAuthHashSpec(c.AuthProto)
	if err != nil {
		return nil, 0, err
	}
	d, id := c.traps, c.AuthProto+"\x00"+password
	d.mu.Lock()
	ku, known := d.keys[id]
	if !known {
		ku = snmpPasswordToKey(password, newHash)
		d.keys[id] = ku
	}
	d.mu.Unlock()
	return snmpLocalizeKey(ku, engineID, newHash), macLen, nil
}
