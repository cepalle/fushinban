// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

var macroBuilderPool = sync.Pool{
	New: func() any {
		sb := &strings.Builder{}
		sb.Grow(128)
		return sb
	},
}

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

// SplitCommandCall splits "cmd_name!arg1!arg2" into command name and arguments
// with zero allocations when no arguments are present.
func SplitCommandCall(spec string) (name string, args []string) {
	idx := strings.IndexByte(spec, '!')
	if idx < 0 {
		return strings.TrimSpace(spec), nil
	}
	name = strings.TrimSpace(spec[:idx])
	args = strings.Split(spec[idx+1:], "!")
	return name, args
}

// Resolve expands Nagios/Shinken $MACRO$ tokens in template using ctx.
// Uses a zero-regex single-pass scanner and pooled builder; unknown macros remain untouched.
func Resolve(template string, ctx Context) string {
	return resolvePtr(template, &ctx, true)
}

// ResolveArgs tokenizes commandLine FIRST via SplitCommandLine while $MACRO$
// placeholders are literal tokens, then expands macros independently inside
// each resulting argv element. This structurally prevents untrusted macro
// values (e.g. $SERVICEOUTPUT$, $HOSTOUTPUT$, $NOTIFICATIONCOMMENT$, $ARGn$)
// from splitting arguments, injecting CLI flags, or breaking quote balancing.
func ResolveArgs(commandLine string, ctx Context) ([]string, error) {
	tokens, err := SplitCommandLine(commandLine)
	if err != nil {
		return nil, err
	}
	for i, tok := range tokens {
		if strings.IndexByte(tok, '$') >= 0 {
			tokens[i] = resolvePtr(tok, &ctx, true)
		}
	}
	return tokens, nil
}

func isMacroByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_'
}

func resolvePtr(template string, ctx *Context, allowArgs bool) string {
	first := strings.IndexByte(template, '$')
	if first < 0 {
		return template
	}

	sb := macroBuilderPool.Get().(*strings.Builder)
	sb.Reset()
	defer macroBuilderPool.Put(sb)

	n := len(template)
	i := 0
	for i < n {
		rel := strings.IndexByte(template[i:], '$')
		if rel < 0 {
			sb.WriteString(template[i:])
			break
		}
		dollar := i + rel
		sb.WriteString(template[i:dollar])

		// Nagios/Shinken literal dollar escape: $$ -> $ without expanding following macro tokens.
		if dollar+1 < n && template[dollar+1] == '$' {
			sb.WriteByte('$')
			i = dollar + 2
			continue
		}

		// Scan candidate macro name $[A-Za-z0-9_]+$
		j := dollar + 1
		for j < n && isMacroByte(template[j]) {
			j++
		}
		if j > dollar+1 && j < n && template[j] == '$' {
			token := template[dollar : j+1]
			key := template[dollar+1 : j]
			if repl, ok := expandToken(token, key, ctx, allowArgs); ok {
				sb.WriteString(repl)
			} else {
				sb.WriteString(token)
			}
			i = j + 1
			continue
		}
		sb.WriteByte('$')
		i = dollar + 1
	}
	return sb.String()
}

func toUpperStack(s string, buf *[64]byte) string {
	needsUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'a' && s[i] <= 'z' {
			needsUpper = true
			break
		}
	}
	if !needsUpper {
		return s
	}
	if len(s) <= len(buf) {
		for i := 0; i < len(s); i++ {
			b := s[i]
			if b >= 'a' && b <= 'z' {
				b -= 'a' - 'A'
			}
			buf[i] = b
		}
		return string(buf[:len(s)])
	}
	return strings.ToUpper(s)
}

func expandToken(token, key string, ctx *Context, allowArgs bool) (string, bool) {
	var upperBuf [64]byte
	upper := toUpperStack(key, &upperBuf)

	if val, ok := lookupStandard(upper, ctx); ok {
		return val, true
	}
	if allowArgs && len(upper) > 3 && upper[:3] == "ARG" {
		if idx, err := strconv.Atoi(upper[3:]); err == nil && idx >= 1 && idx <= len(ctx.Args) {
			argVal := ctx.Args[idx-1]
			if strings.IndexByte(argVal, '$') < 0 {
				return argVal, true
			}
			return resolvePtr(argVal, ctx, false), true
		}
	}
	if len(upper) > 4 && upper[:4] == "USER" && ctx.UserMacros != nil {
		if val, ok := lookupUserMacro(ctx.UserMacros, token, upper); ok {
			return val, true
		}
	}
	if len(upper) > 5 && upper[:5] == "_HOST" && ctx.Host != nil {
		if val, ok := lookupCustomVar(ctx.Host.CustomVars, key[5:], upper[5:]); ok {
			return val, true
		}
	}
	if len(upper) > 8 && upper[:8] == "_SERVICE" && ctx.Service != nil {
		if val, ok := lookupCustomVar(ctx.Service.CustomVars, key[8:], upper[8:]); ok {
			return val, true
		}
	}
	if len(upper) > 8 && upper[:8] == "_CONTACT" && ctx.Contact != nil {
		if val, ok := lookupCustomVar(ctx.Contact.CustomVars, key[8:], upper[8:]); ok {
			return val, true
		}
	}
	return "", false
}

func lookupStandard(upper string, ctx *Context) (string, bool) {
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

func lookupCustomVar(vars map[string]string, name, upperName string) (string, bool) {
	if len(vars) == 0 {
		return "", false
	}
	// Fast O(1) stack-buffered lookup for canonical "_UPPER" key (zero heap allocs).
	if len(upperName)+1 <= 64 {
		var buf [64]byte
		buf[0] = '_'
		copy(buf[1:], upperName)
		if v, ok := vars[string(buf[:1+len(upperName)])]; ok {
			return v, true
		}
	} else if v, ok := vars["_"+upperName]; ok {
		return v, true
	}
	if v, ok := vars[upperName]; ok {
		return v, true
	}
	if v, ok := vars[name]; ok {
		return v, true
	}
	target := strings.TrimPrefix(upperName, "_")
	for k, v := range vars {
		if strings.EqualFold(strings.TrimPrefix(k, "_"), target) {
			return v, true
		}
	}
	return "", false
}

func lookupUserMacro(m map[string]string, token, upper string) (string, bool) {
	if v, ok := m[token]; ok {
		return v, true
	}
	// Try canonical "$UPPER$" using a stack buffer (zero heap allocs).
	if len(upper)+2 <= 64 {
		var buf [64]byte
		buf[0] = '$'
		copy(buf[1:], upper)
		buf[1+len(upper)] = '$'
		if v, ok := m[string(buf[:2+len(upper)])]; ok {
			return v, true
		}
	}
	if v, ok := m[upper]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, token) || strings.EqualFold(k, upper) {
			return v, true
		}
	}
	return "", false
}

// SplitCommandLine tokenizes a command line respecting single/double quotes and
// POSIX backslash escapes while preserving Windows drive/UNC backslashes
// (e.g., C:\plugins\check_disk.exe, "C:\Program Files\check.exe", drive=C:\),
// avoiding shell invocation completely. Scans UTF-8 bytes directly (zero []rune copy).
func SplitCommandLine(cmd string) ([]string, error) {
	n := len(cmd)
	args := make([]string, 0, 8)
	var cur []byte
	inSingle := false
	inDouble := false
	hasToken := false

	for i := 0; i < n; i++ {
		b := cmd[i]
		if inSingle {
			if b == '\'' {
				inSingle = false
			} else {
				cur = append(cur, b)
			}
			hasToken = true
			continue
		}
		if inDouble {
			if b == '\\' && i+1 < n {
				next := cmd[i+1]
				if next == '"' {
					isWinTrailingSlash := looksLikeWindowsPathBytes(cur) &&
						(i+2 >= n || cmd[i+2] == ' ' || cmd[i+2] == '\t' || cmd[i+2] == '\r' || cmd[i+2] == '\n')
					if isWinTrailingSlash {
						cur = append(cur, b)
						hasToken = true
						continue
					}
					cur = append(cur, '"')
					i++
					hasToken = true
					continue
				}
				if next == '\\' && i+2 < n && cmd[i+2] == '"' {
					cur = append(cur, '\\')
					i++
					hasToken = true
					continue
				}
			}
			if b == '"' {
				inDouble = false
			} else {
				cur = append(cur, b)
			}
			hasToken = true
			continue
		}

		if b == '\\' && i+1 < n {
			next := cmd[i+1]
			if next == '\'' || next == '"' {
				cur = append(cur, next)
				i++
				hasToken = true
				continue
			}
			if (next == ' ' || next == '\t') && !looksLikeWindowsPathBytes(cur) {
				cur = append(cur, next)
				i++
				hasToken = true
				continue
			}
		}
		if b == '\'' {
			inSingle = true
			hasToken = true
			continue
		}
		if b == '"' {
			inDouble = true
			hasToken = true
			continue
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			if hasToken {
				args = append(args, string(cur))
				cur = cur[:0]
				hasToken = false
			}
			continue
		}
		cur = append(cur, b)
		hasToken = true
	}

	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in command line")
	}
	if hasToken {
		args = append(args, string(cur))
	}
	return args, nil
}

// looksLikeWindowsPathBytes reports whether a partially-built command-line token
// represents a Windows drive path (C:, drive=C:, C:\Dir) or UNC share (\\host\share).
func looksLikeWindowsPathBytes(tok []byte) bool {
	if len(tok) >= 2 && tok[0] == '\\' && tok[1] == '\\' {
		return true
	}
	for i := 0; i+1 < len(tok); i++ {
		if tok[i+1] == ':' && ((tok[i] >= 'A' && tok[i] <= 'Z') || (tok[i] >= 'a' && tok[i] <= 'z')) {
			if i == 0 || tok[i-1] == '=' || tok[i-1] == ':' {
				if i+2 == len(tok) || tok[i+2] == '\\' {
					return true
				}
			}
		}
	}
	return false
}
