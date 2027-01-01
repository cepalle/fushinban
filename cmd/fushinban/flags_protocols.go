// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"strings"

	"github.com/cepalle/fushinban/internal/daemon/receiver"
	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/nsca"
	"github.com/cepalle/fushinban/internal/plugins"
)

// --- Livestatus, NSCA, SNMP Trap & Notifier Protocol Flags ---

const maxSNMPTrapUsersFileBytes = 1 << 20

type livestatusFlags struct {
	Addr                    string
	SocketPath              string
	AllowedCIDRs            string
	TLSCert                 string
	TLSKey                  string
	TLSCA                   string
	AllowInsecureLivestatus bool
	Role                    string
}

func addLivestatusFlags(fs *flag.FlagSet) *livestatusFlags {
	cfg := &livestatusFlags{}
	fs.StringVar(&cfg.Addr, "livestatus-addr", envStrAllowEmpty("FUSHINBAN_LIVESTATUS_ADDR", defaultLivestatusAddr), "TCP Livestatus listen address (empty disables)")
	fs.StringVar(&cfg.SocketPath, "livestatus-socket", envStr("FUSHINBAN_LIVESTATUS_SOCKET", ""), "optional Unix socket path for Livestatus (empty disables)")
	fs.StringVar(&cfg.AllowedCIDRs, "livestatus-allowed-cidrs", envStr("FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs allowed to connect to TCP Livestatus")
	fs.StringVar(&cfg.TLSCert, "livestatus-tls-cert", envStr("FUSHINBAN_LIVESTATUS_TLS_CERT", ""), "path to TCP Livestatus TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "livestatus-tls-key", envStr("FUSHINBAN_LIVESTATUS_TLS_KEY", ""), "path to TCP Livestatus TLS private key PEM")
	fs.StringVar(&cfg.TLSCA, "livestatus-tls-ca", envStr("FUSHINBAN_LIVESTATUS_TLS_CA", ""), "path to TCP Livestatus client CA PEM (enables mTLS when set)")
	fs.BoolVar(&cfg.AllowInsecureLivestatus, "allow-insecure-livestatus", envBool("FUSHINBAN_ALLOW_INSECURE_LIVESTATUS", false), "allow unauthenticated TCP Livestatus without CIDR allowlist on non-loopback addresses (unsafe in production)")
	fs.StringVar(&cfg.Role, "livestatus-role", envStr("FUSHINBAN_LIVESTATUS_ROLE", "viewer"), "what TCP Livestatus clients may do: viewer reads the state without its secrets, operator also sends commands, admin also reads the secrets")
	return cfg
}

func (c *livestatusFlags) prepare() (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	return c.prepareWithLogger(nil)
}

func (c *livestatusFlags) prepareWithLogger(logger *slog.Logger) (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	if strings.TrimSpace(c.Addr) == "" {
		return nil, nil, nil
	}
	c.Role = strings.ToLower(strings.TrimSpace(c.Role))
	switch c.Role {
	case "", "viewer", "operator", "admin":
	default:
		return nil, nil, fmt.Errorf("--livestatus-role must be viewer, operator or admin, not %q", c.Role)
	}
	allowedCIDRs, err = netguard.ParseCIDRs(c.AllowedCIDRs)
	if err != nil {
		return nil, nil, fmt.Errorf("parse --livestatus-allowed-cidrs: %w", err)
	}
	tlsCfg, err = prepareOptionalServerTLS(c.TLSCert, c.TLSKey, c.TLSCA, "livestatus")
	if err != nil {
		return nil, nil, err
	}
	if !netguard.IsLoopbackListenAddr(c.Addr) && len(allowedCIDRs) == 0 && strings.TrimSpace(c.TLSCA) == "" {
		if !c.AllowInsecureLivestatus {
			return nil, nil, fmt.Errorf("refusing to start TCP Livestatus on non-loopback address %q without --livestatus-allowed-cidrs, --livestatus-tls-ca (mTLS), or explicit --allow-insecure-livestatus / FUSHINBAN_ALLOW_INSECURE_LIVESTATUS=true", c.Addr)
		}
		if c.Role != "" && c.Role != "viewer" {
			return nil, nil, fmt.Errorf("refusing --livestatus-role=%s on non-loopback address %q open to everyone: set --livestatus-allowed-cidrs or --livestatus-tls-ca (mTLS)", c.Role, c.Addr)
		}
		if logger != nil {
			logger.Warn("starting non-loopback TCP Livestatus without CIDR allowlist or mTLS CA (explicitly permitted)",
				"addr", c.Addr, "allow_insecure_livestatus", true)
		}
	}
	return allowedCIDRs, tlsCfg, nil
}

type nscaFlags struct {
	Addr              string
	Password          string
	Encryption        int
	AllowedCIDRs      string
	TLSCert           string
	TLSKey            string
	TLSCA             string
	AllowInsecureNSCA bool
	LegacyStaticXORIV bool
}

func addNSCAFlags(fs *flag.FlagSet) *nscaFlags {
	cfg := &nscaFlags{}
	fs.StringVar(&cfg.Addr, "nsca-addr", envStrAllowEmpty("FUSHINBAN_NSCA_ADDR", nsca.DefaultListenAddr), "NSCA v3 TCP listen address (empty disables)")
	fs.StringVar(&cfg.Password, "nsca-password", envStr("FUSHINBAN_NSCA_PASSWORD", ""), "NSCA v3 shared password")
	fs.IntVar(&cfg.Encryption, "nsca-encryption", envInt("FUSHINBAN_NSCA_ENCRYPTION", -1), "NSCA v3 encryption mode (0=none, 1=XOR; default 1 when password set else 0)")
	fs.StringVar(&cfg.AllowedCIDRs, "nsca-allowed-cidrs", envStr("FUSHINBAN_NSCA_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs allowed to connect to NSCA v3")
	fs.StringVar(&cfg.TLSCert, "nsca-tls-cert", envStr("FUSHINBAN_NSCA_TLS_CERT", ""), "path to NSCA v3 TLS certificate PEM")
	fs.StringVar(&cfg.TLSKey, "nsca-tls-key", envStr("FUSHINBAN_NSCA_TLS_KEY", ""), "path to NSCA v3 TLS private key PEM")
	fs.StringVar(&cfg.TLSCA, "nsca-tls-ca", envStr("FUSHINBAN_NSCA_TLS_CA", ""), "path to NSCA v3 client CA PEM (enables mTLS when set)")
	fs.BoolVar(&cfg.AllowInsecureNSCA, "allow-insecure-nsca", envBool("FUSHINBAN_ALLOW_INSECURE_NSCA", false), "allow plaintext (non-TLS) NSCA v3 on non-loopback addresses (unsafe in production)")
	fs.BoolVar(&cfg.LegacyStaticXORIV, "nsca-legacy-static-xor-iv", envBool("FUSHINBAN_NSCA_LEGACY_STATIC_XOR_IV", false), "enable legacy send_nsca static XOR IV compatibility (weakens replay resistance)")
	return cfg
}

func (c *nscaFlags) prepareTLS() (*tls.Config, error) {
	return prepareOptionalServerTLS(c.TLSCert, c.TLSKey, c.TLSCA, "nsca")
}

func (c *nscaFlags) prepare() (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	return c.prepareWithLogger(nil)
}

func (c *nscaFlags) prepareWithLogger(logger *slog.Logger) (allowedCIDRs []netip.Prefix, tlsCfg *tls.Config, err error) {
	if strings.TrimSpace(c.Addr) == "" {
		return nil, nil, nil
	}
	if c.Encryption == nsca.EncryptXOR && strings.TrimSpace(c.Password) == "" {
		return nil, nil, fmt.Errorf("refusing to start NSCA listener with --nsca-encryption=%d (XOR) and empty --nsca-password / FUSHINBAN_NSCA_PASSWORD", nsca.EncryptXOR)
	}
	allowedCIDRs, err = netguard.ParseCIDRs(c.AllowedCIDRs)
	if err != nil {
		return nil, nil, fmt.Errorf("parse --nsca-allowed-cidrs: %w", err)
	}
	tlsCfg, err = c.prepareTLS()
	if err != nil {
		return nil, nil, err
	}
	if !netguard.IsLoopbackListenAddr(c.Addr) && tlsCfg == nil {
		if !c.AllowInsecureNSCA {
			return nil, nil, fmt.Errorf("refusing to start NSCA listener on non-loopback address %q without TLS (--nsca-tls-cert and --nsca-tls-key) or explicit --allow-insecure-nsca / FUSHINBAN_ALLOW_INSECURE_NSCA=true (--nsca-allowed-cidrs alone does not encrypt NSCA transport)", c.Addr)
		}
		if logger != nil {
			logger.Warn("starting non-loopback NSCA listener without TLS (explicitly permitted; NSCA XOR does not provide transport encryption)",
				"addr", c.Addr, "allow_insecure_nsca", true)
		}
	}
	if c.LegacyStaticXORIV && logger != nil {
		logger.Warn("NSCA legacy static XOR IV mode enabled (reuses init IV per packet for send_nsca compatibility; prefer TLS)")
	}
	return allowedCIDRs, tlsCfg, nil
}

func resolveNSCAEncryption(flagVal int, password string) int {
	if flagVal >= 0 {
		return flagVal
	}
	if password != "" {
		return nsca.EncryptXOR
	}
	return nsca.EncryptNone
}

type snmpTrapFlags struct {
	Addr         string
	Community    string
	UsersFile    string
	AllowedCIDRs string
}

func addSNMPTrapFlags(fs *flag.FlagSet) *snmpTrapFlags {
	cfg := &snmpTrapFlags{}
	fs.StringVar(&cfg.Addr, "snmp-trap-addr", envStr("FUSHINBAN_SNMP_TRAP_ADDR", ""), "UDP listen address for SNMP traps, e.g. :162 (empty disables)")
	fs.StringVar(&cfg.Community, "snmp-trap-community", envStr("FUSHINBAN_SNMP_TRAP_COMMUNITY", ""), "comma-separated communities accepted for SNMP v1 and v2c traps (empty refuses them)")
	fs.StringVar(&cfg.UsersFile, "snmp-trap-users-file", envStr("FUSHINBAN_SNMP_TRAP_USERS_FILE", ""), "file with the createUser lines of snmptrapd.conf, for SNMPv3 traps")
	fs.StringVar(&cfg.AllowedCIDRs, "snmp-trap-allowed-cidrs", envStr("FUSHINBAN_SNMP_TRAP_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs allowed to send SNMP traps")
	return cfg
}

func (c *snmpTrapFlags) prepare() (receiver.SNMPTrapOptions, error) {
	out := receiver.SNMPTrapOptions{Addr: strings.TrimSpace(c.Addr)}
	if out.Addr == "" {
		return out, nil
	}
	var err error
	if out.AllowedCIDRs, err = netguard.ParseCIDRs(c.AllowedCIDRs); err != nil {
		return out, fmt.Errorf("parse --snmp-trap-allowed-cidrs: %w", err)
	}
	var users []plugins.TrapUser
	if c.UsersFile != "" {
		f, err := os.Open(c.UsersFile)
		if err != nil {
			return out, fmt.Errorf("open --snmp-trap-users-file: %w", err)
		}
		data, err := fsutil.ReadBounded(f, maxSNMPTrapUsersFileBytes, fmt.Sprintf("snmp trap users file %q", c.UsersFile))
		_ = f.Close()
		if err != nil {
			return out, fmt.Errorf("read %s: %w", c.UsersFile, err)
		}
		if users, err = plugins.ReadTrapUsers(bytes.NewReader(data)); err != nil {
			return out, fmt.Errorf("read %s: %w", c.UsersFile, err)
		}
	}
	communities := splitCSV(c.Community)
	if len(communities) == 0 && len(users) == 0 {
		return out, errors.New("receiving SNMP traps needs --snmp-trap-community / FUSHINBAN_SNMP_TRAP_COMMUNITY, or --snmp-trap-users-file / FUSHINBAN_SNMP_TRAP_USERS_FILE")
	}
	out.Decoder, err = plugins.NewTrapDecoder(communities, users)
	return out, err
}

type notifierFlags struct {
	AllowedCIDRs string
	AllowPrivate bool
}

func addNotifierFlags(fs *flag.FlagSet) *notifierFlags {
	cfg := &notifierFlags{}
	fs.StringVar(&cfg.AllowedCIDRs, "notifier-allowed-cidrs", envStr("FUSHINBAN_NOTIFIER_ALLOWED_CIDRS", ""), "comma-separated CIDR prefixes/IPs permitted for outbound webhook/SMTP notifications")
	fs.BoolVar(&cfg.AllowPrivate, "allow-private-notifiers", envBool("FUSHINBAN_ALLOW_PRIVATE_NOTIFIERS", false), "allow outbound webhook/SMTP notifications to private RFC1918/ULA addresses")
	return cfg
}

func (c *notifierFlags) buildPolicy() (policy netguard.Policy, configured bool, err error) {
	cidrs, err := netguard.ParseCIDRs(c.AllowedCIDRs)
	if err != nil {
		return netguard.Policy{}, false, fmt.Errorf("parse --notifier-allowed-cidrs: %w", err)
	}
	if !c.AllowPrivate && len(cidrs) == 0 {
		return netguard.DefaultStrictPolicy(), false, nil
	}
	p := netguard.DefaultStrictPolicy()
	p.AllowPrivate = c.AllowPrivate
	p.AllowedCIDRs = cidrs
	return p, true, nil
}
