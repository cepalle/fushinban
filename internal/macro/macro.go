// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

const maxPooledBuilderCap = 64 * 1024

var macroBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 128)
		return &b
	},
}

// Context supplies object values during macro expansion.
type Context struct {
	GlobalSettings          *domain.GlobalSettings
	Host                    *domain.Host
	HostStatus              *domain.HostStatus
	Service                 *domain.Service
	ServiceStatus           *domain.ServiceStatus
	Contact                 *domain.Contact
	HostGroup               *domain.HostGroup
	ServiceGroup            *domain.ServiceGroup
	ContactGroup            *domain.ContactGroup
	ContactGroups           []string
	Summary                 *SummaryStats
	OnDemand                OnDemandLookup
	TimePeriods             *timeperiod.Evaluator
	Location                *time.Location
	DateFormat              string
	KeepUnknownMacros       *bool
	ProgramStartTime        time.Time
	EventStartTime          time.Time
	NotificationType        string
	NotificationComment     string
	NotificationAuthor      string
	NotificationAuthorName  string
	NotificationAuthorAlias string
	AckAuthorName           string
	AckAuthorAlias          string
	NotificationIsEscalated bool
	NotificationRecipients  string
	Args                    []string
	UserMacros              map[string]string
	Now                     time.Time
	// IllegalChars are taken out of what plugins and people wrote.
	IllegalChars string

	inNote    bool // the text is the value of a macro
	encodeURL bool // the values of the macros go in a URL
}

// SplitCommandCall splits "cmd_name!arg1!arg2" into command name and arguments
// with zero allocations when no arguments are present.
func SplitCommandCall(spec string) (name string, args []string) {
	before, after, ok := strings.Cut(spec, "!")
	if !ok {
		return strings.TrimSpace(spec), nil
	}
	name = strings.TrimSpace(before)
	args = strings.Split(after, "!")
	return name, args
}

// Resolve expands Nagios/Shinken $MACRO$ tokens in template using ctx.
// Uses a zero-regex single-pass scanner and pooled builder; unknown macros remain untouched.
func Resolve(template string, ctx Context) string {
	return resolvePtr(template, &ctx, true)
}

// CommandOutputNeeds reports which host/service output macros appear in a command line.
type CommandOutputNeeds struct {
	HostOutput        bool
	HostLongOutput    bool
	ServiceOutput     bool
	ServiceLongOutput bool
	HasOnDemand       bool
}

// CompiledCommand stores a pre-tokenized command line and macro metadata compiled once
// at configuration load so hot check dispatches avoid re-splitting and uppercasing.
type CompiledCommand struct {
	Raw      string
	tokens   []string
	hasMacro []bool
	anyMacro bool
	needs    CommandOutputNeeds
}

// CompileCommand pre-tokenizes cmdLine and analyzes referenced output/on-demand macros.
func CompileCommand(cmdLine string) (*CompiledCommand, error) {
	tokens, err := SplitCommandLine(cmdLine)
	if err != nil {
		return nil, err
	}
	hasMacro := make([]bool, len(tokens))
	anyMacro := false
	for i, tok := range tokens {
		if strings.IndexByte(tok, '$') >= 0 {
			hasMacro[i] = true
			anyMacro = true
		}
	}
	return &CompiledCommand{
		Raw:      cmdLine,
		tokens:   tokens,
		hasMacro: hasMacro,
		anyMacro: anyMacro,
		needs:    scanCommandOutputNeeds(cmdLine),
	}, nil
}

// OutputNeeds returns the precomputed output macro requirements.
func (c *CompiledCommand) OutputNeeds() CommandOutputNeeds {
	if c == nil {
		return CommandOutputNeeds{}
	}
	return c.needs
}

// ResolveArgs expands macros independently inside each pre-tokenized argv slot.
func (c *CompiledCommand) ResolveArgs(ctx *Context) []string {
	out := make([]string, len(c.tokens))
	if !c.anyMacro {
		copy(out, c.tokens)
		return out
	}
	for i, tok := range c.tokens {
		if c.hasMacro[i] {
			out[i] = resolvePtr(tok, ctx, true)
		} else {
			out[i] = tok
		}
	}
	return out
}

func isMacroStartByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func scanCommandOutputNeeds(cmdLine string) CommandOutputNeeds {
	var needs CommandOutputNeeds
	if strings.IndexByte(cmdLine, '$') < 0 {
		return needs
	}
	n := len(cmdLine)
	var upperBuf [64]byte
	recordOutputMacro := func(name string) {
		switch toUpperStack(name, &upperBuf) {
		case "HOSTOUTPUT":
			needs.HostOutput = true
		case "LONGHOSTOUTPUT":
			needs.HostLongOutput = true
		case "SERVICEOUTPUT":
			needs.ServiceOutput = true
		case "LONGSERVICEOUTPUT":
			needs.ServiceLongOutput = true
		}
	}

	for i := 0; i < n; {
		rel := strings.IndexByte(cmdLine[i:], '$')
		if rel < 0 {
			break
		}
		dollar := i + rel
		// Escaped literal dollar ($$) is not a macro delimiter.
		if dollar+1 < n && cmdLine[dollar+1] == '$' {
			i = dollar + 2
			continue
		}
		if dollar+1 >= n || !isMacroStartByte(cmdLine[dollar+1]) {
			i = dollar + 1
			continue
		}
		j := dollar + 1
		for j < n && isMacroByte(cmdLine[j]) {
			j++
		}
		if j < n && cmdLine[j] == ':' {
			colon := j
			end := scanOnDemandArg(cmdLine, colon+1)
			if end > colon+1 && end < n && cmdLine[end] == '$' {
				needs.HasOnDemand = true
				recordOutputMacro(cmdLine[dollar+1 : colon])
				i = end + 1
				continue
			}
		} else if j < n && cmdLine[j] == '$' {
			recordOutputMacro(cmdLine[dollar+1 : j])
			i = j + 1
			continue
		}
		i = dollar + 1
	}
	return needs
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

func scanOnDemandArg(s string, start int) int {
	j := start
	for j < len(s) {
		b := s[j]
		if b < utf8.RuneSelf {
			if b < 0x20 || b == 0x7f || b == '$' {
				break
			}
			j++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[j:])
		if r == utf8.RuneError && size == 1 {
			break
		}
		j += size
	}
	return j
}

func resolvePtr(template string, ctx *Context, allowArgs bool) string {
	first := strings.IndexByte(template, '$')
	if first < 0 {
		return template
	}
	n := len(template)
	// Zero-alloc fast path for exact single-macro tokens like "$HOSTADDRESS$" or "$ARG1$".
	if first == 0 && n >= 3 && template[n-1] == '$' && template[1] != '$' {
		j := 1
		for j < n && isMacroByte(template[j]) {
			j++
		}
		if j > 1 && j < n && template[j] == ':' {
			j = scanOnDemandArg(template, j+1)
		}
		if j == n-1 && template[j] == '$' {
			key := template[1:j]
			if repl, ok := expandToken(template, key, ctx, allowArgs); ok {
				return repl
			}
			if !shouldKeepUnknownMacros(ctx) {
				return ""
			}
			return template
		}
	}

	bp := macroBufPool.Get().(*[]byte)
	buf := (*bp)[:0]

	i := 0
	for i < n {
		rel := strings.IndexByte(template[i:], '$')
		if rel < 0 {
			buf = append(buf, template[i:]...)
			break
		}
		dollar := i + rel
		buf = append(buf, template[i:dollar]...)

		// Nagios/Shinken literal dollar escape: $$ -> $ without expanding following macro tokens.
		if dollar+1 < n && template[dollar+1] == '$' {
			buf = append(buf, '$')
			i = dollar + 2
			continue
		}

		// Scan candidate macro name $[A-Za-z0-9_]+$ or on-demand $[A-Za-z0-9_]+:[^ws/ctrl/$]+$
		j := dollar + 1
		for j < n && isMacroByte(template[j]) {
			j++
		}
		if j > dollar+1 && j < n && template[j] == ':' {
			j = scanOnDemandArg(template, j+1)
		}
		if j > dollar+1 && j < n && template[j] == '$' {
			token := template[dollar : j+1]
			key := template[dollar+1 : j]
			if repl, ok := expandToken(token, key, ctx, allowArgs); ok {
				buf = append(buf, repl...)
				i = j + 1
			} else if !shouldKeepUnknownMacros(ctx) {
				// Nagios keep_unknown_macros=0: strip unresolved macro tokens.
				i = j + 1
			} else {
				// Leave the closing '$' unconsumed so adjacent macros like $UNKNOWN$HOSTNAME$ still expand.
				buf = append(buf, template[dollar:j]...)
				i = j
			}
			continue
		}
		buf = append(buf, '$')
		i = dollar + 1
	}
	out := string(buf)
	if cap(buf) <= maxPooledBuilderCap {
		*bp = buf[:0]
		macroBufPool.Put(bp)
	}
	return out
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
	value, ok := expandKey(token, key, ctx, allowArgs)
	if ok && ctx.encodeURL {
		value = encodeURL(value)
	}
	return value, ok
}

func expandKey(token, key string, ctx *Context, allowArgs bool) (string, bool) {
	if before, after, ok := strings.Cut(key, ":"); ok {
		return expandOnDemand(before, after, ctx)
	}

	var upperBuf [64]byte
	upper := toUpperStack(key, &upperBuf)

	if upper[0] == '_' {
		return lookupCustom(key, upper, ctx)
	}
	if allowArgs && len(upper) > 3 && upper[:3] == "ARG" {
		if n, err := strconv.Atoi(upper[3:]); err == nil && n >= 1 {
			if n > len(ctx.Args) {
				return "", n <= maxArgs // as Nagios does with an argument that is not given
			}
			arg := ctx.Args[n-1]
			if strings.IndexByte(arg, '$') < 0 {
				return arg, true
			}
			return resolvePtr(arg, ctx, false), true
		}
	}
	if len(upper) > 4 && upper[:4] == "USER" && ctx.UserMacros != nil {
		if val, ok := lookupUserMacro(ctx.UserMacros, token, upper); ok {
			return val, true
		}
	}
	return lookupStandard(upper, ctx)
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

func shouldKeepUnknownMacros(ctx *Context) bool {
	if ctx == nil {
		return true
	}
	if ctx.KeepUnknownMacros != nil {
		return *ctx.KeepUnknownMacros
	}
	if ctx.GlobalSettings != nil && ctx.GlobalSettings.KeepUnknownMacros != nil {
		return *ctx.GlobalSettings.KeepUnknownMacros
	}
	return true
}

func effectiveLocation(ctx *Context) *time.Location {
	if ctx != nil {
		if ctx.Location != nil {
			return ctx.Location
		}
		if ctx.GlobalSettings != nil && strings.TrimSpace(ctx.GlobalSettings.UseTimezone) != "" {
			if loc, err := timeperiod.ResolveTimezone(ctx.GlobalSettings.UseTimezone); err == nil {
				return loc
			}
		}
	}
	return time.UTC
}

func effectiveDateFormat(ctx *Context) string {
	if ctx != nil {
		if s := strings.ToLower(strings.TrimSpace(ctx.DateFormat)); s != "" {
			return s
		}
		if ctx.GlobalSettings != nil {
			if s := strings.ToLower(strings.TrimSpace(ctx.GlobalSettings.DateFormat)); s != "" {
				return s
			}
		}
	}
	return ""
}

// formatDate returns $LONGDATETIME$, $SHORTDATETIME$, $DATE$ or $TIME$. A date_format makes them
// what they are in Nagios.
func formatDate(ctx *Context, upper string) string {
	t := ctx.Now.In(effectiveLocation(ctx))
	format := effectiveDateFormat(ctx)
	date := time.DateOnly
	switch format {
	case "us":
		date = "01-02-2006"
	case "euro":
		date = "02-01-2006"
	}
	switch upper {
	case "LONGDATETIME":
		if format == "" {
			return t.Format(time.RFC3339)
		}
		return t.Format("Mon Jan 2 15:04:05 MST 2006")
	case "SHORTDATETIME":
		if format == "strict-iso8601" {
			return t.Format("2006-01-02T15:04:05")
		}
		return t.Format(date + " " + time.TimeOnly)
	case "DATE":
		return t.Format(date)
	default:
		return t.Format(time.TimeOnly)
	}
}

// StripIllegalChars removes any byte/rune appearing in illegal (e.g.
// illegal_macro_output_chars) from s. Fast-paths when illegal is empty or s
// contains none of the forbidden characters.
func StripIllegalChars(s, illegal string) string {
	if s == "" || illegal == "" {
		return s
	}
	if !strings.ContainsAny(s, illegal) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !strings.ContainsRune(illegal, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
