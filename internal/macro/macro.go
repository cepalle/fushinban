// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

var macroPattern = regexp.MustCompile(`\$([A-Za-z0-9_]+)\$`)

// Context supplies object values during macro expansion.
type Context struct {
	Host                *domain.Host
	HostStatus          *domain.HostStatus
	Service             *domain.Service
	ServiceStatus       *domain.ServiceStatus
	Contact             *domain.Contact
	NotificationType    string
	NotificationComment string
	NotificationAuthor  string
	Args                []string
	UserMacros          map[string]string
	Now                 time.Time
}

// SplitCommandCall splits "cmd_name!arg1!arg2" into command name and arguments.
func SplitCommandCall(spec string) (name string, args []string) {
	parts := strings.Split(spec, "!")
	name = strings.TrimSpace(parts[0])
	if len(parts) > 1 {
		args = make([]string, len(parts)-1)
		copy(args, parts[1:])
	}
	return name, args
}

// Resolve expands Nagios/Shinken $MACRO$ tokens in template using ctx.
// Unknown macros remain untouched.
func Resolve(template string, ctx Context) string {
	return macroPattern.ReplaceAllStringFunc(template, func(token string) string {
		key := token[1 : len(token)-1]
		upper := strings.ToUpper(key)

		if val, ok := lookupStandard(upper, ctx); ok {
			return val
		}
		if strings.HasPrefix(upper, "ARG") {
			if idx, err := strconv.Atoi(upper[3:]); err == nil && idx >= 1 && idx <= len(ctx.Args) {
				// Expand nested macros (e.g., $USER2$, $HOSTADDRESS$) inside $ARGn$ values
				// while clearing Args to prevent recursive $ARGn$ loops.
				subCtx := ctx
				subCtx.Args = nil
				return Resolve(ctx.Args[idx-1], subCtx)
			}
		}
		if strings.HasPrefix(upper, "USER") && ctx.UserMacros != nil {
			if val, ok := lookupCaseInsensitive(ctx.UserMacros, token); ok {
				return val
			}
			if val, ok := lookupCaseInsensitive(ctx.UserMacros, upper); ok {
				return val
			}
		}
		if strings.HasPrefix(upper, "_HOST") && ctx.Host != nil {
			varName := key[5:]
			if val, ok := lookupCustomVar(ctx.Host.CustomVars, varName); ok {
				return val
			}
		}
		if strings.HasPrefix(upper, "_SERVICE") && ctx.Service != nil {
			varName := key[8:]
			if val, ok := lookupCustomVar(ctx.Service.CustomVars, varName); ok {
				return val
			}
		}
		if strings.HasPrefix(upper, "_CONTACT") && ctx.Contact != nil {
			varName := key[8:]
			if val, ok := lookupCustomVar(ctx.Contact.CustomVars, varName); ok {
				return val
			}
		}
		return token
	})
}

func lookupStandard(upper string, ctx Context) (string, bool) {
	switch upper {
	case "HOSTNAME":
		if ctx.Host != nil {
			return ctx.Host.Name, true
		}
		if ctx.HostStatus != nil {
			return ctx.HostStatus.Name, true
		}
	case "HOSTALIAS":
		if ctx.Host != nil {
			return ctx.Host.Alias, true
		}
		if ctx.HostStatus != nil {
			return ctx.HostStatus.Alias, true
		}
	case "HOSTADDRESS":
		if ctx.Host != nil {
			return ctx.Host.Address, true
		}
		if ctx.HostStatus != nil {
			return ctx.HostStatus.Address, true
		}
	case "HOSTSTATE":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.State.String(), true
		}
	case "HOSTSTATEID":
		if ctx.HostStatus != nil {
			return strconv.Itoa(int(ctx.HostStatus.State)), true
		}
	case "HOSTOUTPUT":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.Output, true
		}
	case "HOSTSTATETYPE":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.StateType.String(), true
		}
	case "SERVICEDESC":
		if ctx.Service != nil {
			return ctx.Service.Description, true
		}
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.Description, true
		}
	case "SERVICESTATE":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.State.String(), true
		}
	case "SERVICESTATEID":
		if ctx.ServiceStatus != nil {
			return strconv.Itoa(int(ctx.ServiceStatus.State)), true
		}
	case "SERVICEOUTPUT":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.Output, true
		}
	case "SERVICESTATETYPE":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.StateType.String(), true
		}
	case "CONTACTNAME":
		if ctx.Contact != nil {
			return ctx.Contact.Name, true
		}
	case "CONTACTALIAS":
		if ctx.Contact != nil {
			return ctx.Contact.Alias, true
		}
	case "CONTACTEMAIL":
		if ctx.Contact != nil {
			return ctx.Contact.Email, true
		}
	case "NOTIFICATIONTYPE":
		if ctx.NotificationType != "" {
			return ctx.NotificationType, true
		}
	case "NOTIFICATIONCOMMENT":
		return ctx.NotificationComment, true
	case "NOTIFICATIONAUTHOR":
		return ctx.NotificationAuthor, true
	case "LONGDATETIME":
		if !ctx.Now.IsZero() {
			return ctx.Now.UTC().Format(time.RFC3339), true
		}
	case "SHORTDATETIME":
		if !ctx.Now.IsZero() {
			return ctx.Now.UTC().Format("2006-01-02 15:04:05"), true
		}
	case "TIMET":
		if !ctx.Now.IsZero() {
			return strconv.FormatInt(ctx.Now.Unix(), 10), true
		}
	}
	return "", false
}

func lookupCustomVar(vars map[string]string, name string) (string, bool) {
	if len(vars) == 0 {
		return "", false
	}
	if v, ok := vars[name]; ok {
		return v, true
	}
	if v, ok := vars["_"+name]; ok {
		return v, true
	}
	target := strings.ToLower(strings.TrimPrefix(name, "_"))
	for k, v := range vars {
		if strings.ToLower(strings.TrimPrefix(k, "_")) == target {
			return v, true
		}
	}
	return "", false
}

func lookupCaseInsensitive(m map[string]string, key string) (string, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	lower := strings.ToLower(key)
	for k, v := range m {
		if strings.ToLower(k) == lower {
			return v, true
		}
	}
	return "", false
}

// SplitCommandLine tokenizes a command line respecting single/double quotes and
// POSIX backslash escapes while preserving Windows drive/UNC backslashes
// (e.g., C:\plugins\check_disk.exe, "C:\Program Files\check.exe", drive=C:\),
// avoiding shell invocation completely.
func SplitCommandLine(cmd string) ([]string, error) {
	runes := []rune(cmd)
	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	hasToken := false

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if inSingle {
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
			hasToken = true
			continue
		}
		if inDouble {
			if r == '\\' && i+1 < len(runes) {
				next := runes[i+1]
				if next == '"' {
					// Keep trailing Windows drive/dir backslash literal when closing a token
					// such as "C:\", "drive=C:\", "C:\Program Files\", or "\\server\share\".
					isWinTrailingSlash := looksLikeWindowsPath(cur.String()) &&
						(i+2 >= len(runes) || runes[i+2] == ' ' || runes[i+2] == '\t' || runes[i+2] == '\r' || runes[i+2] == '\n')
					if isWinTrailingSlash {
						cur.WriteRune(r)
						hasToken = true
						continue
					}
					cur.WriteRune('"')
					i++
					hasToken = true
					continue
				}
				if next == '\\' && i+2 < len(runes) && runes[i+2] == '"' {
					cur.WriteRune('\\')
					i++
					hasToken = true
					continue
				}
			}
			if r == '"' {
				inDouble = false
			} else {
				cur.WriteRune(r)
			}
			hasToken = true
			continue
		}

		// Outside quotes: backslash escapes whitespace or single/double quotes,
		// EXCEPT when it is a trailing Windows drive/UNC path separator (e.g.
		// C:\, drive=C:\, C:\Logs\, \\filesrv\ops\) followed by whitespace.
		if r == '\\' && i+1 < len(runes) {
			next := runes[i+1]
			if next == '\'' || next == '"' {
				cur.WriteRune(next)
				i++
				hasToken = true
				continue
			}
			if (next == ' ' || next == '\t') && !looksLikeWindowsPath(cur.String()) {
				cur.WriteRune(next)
				i++
				hasToken = true
				continue
			}
		}
		if r == '\'' {
			inSingle = true
			hasToken = true
			continue
		}
		if r == '"' {
			inDouble = true
			hasToken = true
			continue
		}
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteRune(r)
		hasToken = true
	}

	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in command line")
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args, nil
}

// looksLikeWindowsPath reports whether a partially-built command-line token
// represents a Windows drive path (C:, drive=C:, C:\Dir) or UNC share (\\host\share).
func looksLikeWindowsPath(tok string) bool {
	if strings.HasPrefix(tok, `\\`) {
		return true
	}
	for i := 0; i+1 < len(tok); i++ {
		if tok[i+1] == ':' && ((tok[i] >= 'A' && tok[i] <= 'Z') || (tok[i] >= 'a' && tok[i] <= 'z')) {
			if i == 0 || tok[i-1] == '=' || tok[i-1] == ':' {
				// Either at end of token ("C:", "drive=C:") or followed by backslash ("C:\Program Files")
				if i+2 == len(tok) || tok[i+2] == '\\' {
					return true
				}
			}
		}
	}
	return false
}
