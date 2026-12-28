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

// SplitCommandLine tokenizes a command line respecting single/double quotes and backslash escapes,
// avoiding shell invocation completely.
func SplitCommandLine(cmd string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	for _, r := range cmd {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}
		if r == '\\' && !inSingle {
			escaped = true
			hasToken = true
			continue
		}
		if r == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if r == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if (r == ' ' || r == '\t' || r == '\n' || r == '\r') && !inSingle && !inDouble {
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

	if escaped {
		return nil, fmt.Errorf("dangling escape at end of command line")
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in command line")
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args, nil
}
