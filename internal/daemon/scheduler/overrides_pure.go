// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"strings"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/domain"
)

// flagBits returns the bits of the on/off flags that differ from the configuration.
func flagBits(cfg *objectConfig, st *liveStatus) uint64 {
	var bits uint64
	for _, f := range objectFlags(cfg, st) {
		if *f.live != f.configured {
			bits |= f.bit
		}
	}
	return bits
}

// objectFlag is an on/off flag that commands change in the status of an object.
type objectFlag struct {
	bit        uint64
	configured bool
	live       *bool
}

func objectFlags(cfg *objectConfig, st *liveStatus) [4]objectFlag {
	return [4]objectFlag{
		{domain.ModNotifications, cfg.notifications, st.notifications},
		{domain.ModActiveChecks, cfg.activeChecks, st.activeChecks},
		{domain.ModPassiveChecks, cfg.passiveChecks, st.passiveChecks},
		{domain.ModEventHandlerEnabled, cfg.eventHandler, st.eventHandler},
	}
}

// containsForbiddenRuntimeMacro reports whether value contains a $USERn$ secret macro
// reference or an on-demand cross-object macro token ($MACRO:<target>$), mirroring
// internal/macro's token scanner so runtime CHANGE_* overrides cannot exfiltrate
// resource secrets or cross-host custom variables.
func containsForbiddenRuntimeMacro(value string) bool {
	if strings.IndexByte(value, '$') < 0 {
		return false
	}
	isMacroByte := func(b byte) bool {
		return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
	}
	n := len(value)
	for i := 0; i < n; {
		rel := strings.IndexByte(value[i:], '$')
		if rel < 0 {
			return false
		}
		dollar := i + rel
		// Escaped literal dollar ($$) produces a literal '$' and does not start a macro.
		if dollar+1 < n && value[dollar+1] == '$' {
			i = dollar + 2
			continue
		}
		j := dollar + 1
		for j < n && isMacroByte(value[j]) {
			j++
		}
		if j > dollar+1 && j < n {
			if value[j] == '$' {
				name := strings.ToUpper(value[dollar+1 : j])
				if strings.HasPrefix(name, "USER") && len(name) > 4 {
					return true
				}
			} else if value[j] == ':' {
				end := j + 1
				for end < n {
					b := value[end]
					if b < utf8.RuneSelf {
						if b < 0x20 || b == 0x7f || b == '$' {
							break
						}
						end++
						continue
					}
					r, size := utf8.DecodeRuneInString(value[end:])
					if r == utf8.RuneError && size == 1 {
						break
					}
					end += size
				}
				if end > j+1 && end < n && value[end] == '$' {
					return true
				}
			}
		}
		i = dollar + 1
	}
	return false
}
