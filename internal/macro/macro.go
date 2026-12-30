// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"fmt"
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

// OnDemandLookup optionally resolves cross-object Nagios on-demand macros
// such as $HOSTSTATE:other$ or $SERVICESTATE:host:svc$.
type OnDemandLookup interface {
	LookupHost(name string) (*domain.Host, *domain.HostStatus)
	LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus)
}

// GroupLookup is optionally implemented by OnDemandLookup providers to support
// group macros and on-demand group aggregation ($HOSTSTATE:group$, $SERVICESTATE:group:svc$).
type GroupLookup interface {
	LookupHostGroup(name string) (*domain.HostGroup, []*domain.HostStatus)
	LookupServiceGroup(name string) (*domain.ServiceGroup, []*domain.ServiceStatus)
}

// SummaryProvider is optionally implemented by OnDemandLookup providers to supply
// global summary macros ($TOTALHOSTSUP$, $TOTALSERVICESOK$, etc.).
type SummaryProvider interface {
	GetSummary() *SummaryStats
}

// SummaryStats holds aggregate host/service counts for Nagios summary macros.
type SummaryStats struct {
	TotalHostsUp                   int
	TotalHostsDown                 int
	TotalHostsUnreachable          int
	TotalHostProblems              int
	TotalHostProblemsUnhandled     int
	TotalHostsDownUnhandled        int
	TotalHostsUnreachableUnhandled int
	TotalServicesOK                int
	TotalServicesWarning           int
	TotalServicesCritical          int
	TotalServicesUnknown           int
	TotalServiceProblems           int
	TotalServiceProblemsUnhandled  int
	TotalServicesWarningUnhandled  int
	TotalServicesCriticalUnhandled int
	TotalServicesUnknownUnhandled  int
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
	if colon := strings.IndexByte(key, ':'); colon >= 0 {
		return expandOnDemand(key[:colon], key[colon+1:], ctx)
	}

	var upperBuf [64]byte
	upper := toUpperStack(key, &upperBuf)

	if len(upper) > 5 && upper[0] == '_' {
		if upper[:5] == "_HOST" && ctx.Host != nil {
			if val, ok := lookupCustomVar(ctx.Host.CustomVars, key[5:], upper[5:]); ok {
				return val, true
			}
			return "", false
		}
		if len(upper) > 8 && upper[:8] == "_SERVICE" && ctx.Service != nil {
			if val, ok := lookupCustomVar(ctx.Service.CustomVars, key[8:], upper[8:]); ok {
				return val, true
			}
			return "", false
		}
		if len(upper) > 8 && upper[:8] == "_CONTACT" && ctx.Contact != nil {
			if val, ok := lookupCustomVar(ctx.Contact.CustomVars, key[8:], upper[8:]); ok {
				return val, true
			}
			return "", false
		}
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
	if val, ok := lookupStandard(upper, ctx); ok {
		return val, true
	}
	return "", false
}

func expandOnDemand(prefix, target string, ctx *Context) (string, bool) {
	if target == "" {
		return "", false
	}
	var upperBuf [64]byte
	upper := toUpperStack(prefix, &upperBuf)

	if upper == "ISVALIDTIME" || upper == "NEXTVALIDTIME" {
		if ctx.TimePeriods == nil {
			return "", false
		}
		tpName, tsStr, hasTS := strings.Cut(target, ":")
		tpName = strings.TrimSpace(tpName)
		if tpName == "" {
			return "", false
		}
		ref := ctx.Now
		if hasTS && strings.TrimSpace(tsStr) != "" {
			if sec, err := strconv.ParseInt(strings.TrimSpace(tsStr), 10, 64); err == nil && sec > 0 {
				ref = time.Unix(sec, 0).UTC()
			}
		}
		if ref.IsZero() {
			return "", false
		}
		loc := effectiveLocation(ctx)
		if upper == "ISVALIDTIME" {
			if ctx.TimePeriods.IsActiveInLocation(tpName, ref, loc) {
				return "1", true
			}
			return "0", true
		}
		next, ok := ctx.TimePeriods.NextValidTimeInLocation(tpName, ref, loc)
		if !ok {
			return "0", true
		}
		return strconv.FormatInt(next.Unix(), 10), true
	}

	if ctx.OnDemand == nil {
		return "", false
	}

	if strings.HasPrefix(upper, "_SERVICE") && len(upper) > 8 {
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		svc, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if svc != nil {
			if val, found := lookupCustomVar(svc.CustomVars, prefix[8:], upper[8:]); found {
				return val, true
			}
		}
		if st != nil {
			if val, found := lookupCustomVar(st.CustomVars, prefix[8:], upper[8:]); found {
				return val, true
			}
		}
		return "", false
	}

	if strings.HasPrefix(upper, "_HOST") && len(upper) > 5 {
		h, st := ctx.OnDemand.LookupHost(target)
		if h != nil {
			if val, found := lookupCustomVar(h.CustomVars, prefix[5:], upper[5:]); found {
				return val, true
			}
		}
		if st != nil {
			if val, found := lookupCustomVar(st.CustomVars, prefix[5:], upper[5:]); found {
				return val, true
			}
		}
		return "", false
	}

	switch upper {
	case "HOSTSTATE":
		_, st := ctx.OnDemand.LookupHost(target)
		if st != nil {
			return st.State.String(), true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if _, members := gl.LookupHostGroup(target); len(members) > 0 {
				return worstHostState(members).String(), true
			}
		}
	case "HOSTSTATEID":
		_, st := ctx.OnDemand.LookupHost(target)
		if st != nil {
			return strconv.Itoa(int(st.State)), true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if _, members := gl.LookupHostGroup(target); len(members) > 0 {
				return strconv.Itoa(int(worstHostState(members))), true
			}
		}
	case "HOSTADDRESS":
		h, st := ctx.OnDemand.LookupHost(target)
		if h != nil {
			return h.Address, true
		}
		if st != nil {
			return st.Address, true
		}
	case "HOSTALIAS":
		h, st := ctx.OnDemand.LookupHost(target)
		if h != nil {
			return h.Alias, true
		}
		if st != nil {
			return st.Alias, true
		}
	case "HOSTDISPLAYNAME":
		h, st := ctx.OnDemand.LookupHost(target)
		if h != nil {
			if h.DisplayName != "" {
				return h.DisplayName, true
			}
			if h.Alias != "" {
				return h.Alias, true
			}
			return h.Name, true
		}
		if st != nil {
			if st.DisplayName != "" {
				return st.DisplayName, true
			}
			if st.Alias != "" {
				return st.Alias, true
			}
			return st.Name, true
		}
	case "HOSTOUTPUT":
		_, st := ctx.OnDemand.LookupHost(target)
		if st != nil {
			return st.Output, true
		}
	case "LONGHOSTOUTPUT":
		_, st := ctx.OnDemand.LookupHost(target)
		if st != nil {
			return st.LongOutput, true
		}
	case "HOSTPERFDATA":
		_, st := ctx.OnDemand.LookupHost(target)
		if st != nil {
			return st.PerfdataRaw, true
		}
	case "HOSTNOTES":
		h, st := ctx.OnDemand.LookupHost(target)
		if h != nil && h.Notes != "" {
			return h.Notes, true
		}
		if st != nil && st.Notes != "" {
			return st.Notes, true
		}
		if h != nil || st != nil {
			return "", true
		}
	case "HOSTNOTESURL":
		h, st := ctx.OnDemand.LookupHost(target)
		if h != nil && h.NotesURL != "" {
			return h.NotesURL, true
		}
		if st != nil && st.NotesURL != "" {
			return st.NotesURL, true
		}
		if h != nil || st != nil {
			return "", true
		}
	case "HOSTACTIONURL":
		h, st := ctx.OnDemand.LookupHost(target)
		if h != nil && h.ActionURL != "" {
			return h.ActionURL, true
		}
		if st != nil && st.ActionURL != "" {
			return st.ActionURL, true
		}
		if h != nil || st != nil {
			return "", true
		}
	case "SERVICESTATE":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		_, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if st != nil {
			return st.State.String(), true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if st, found := aggregateGroupServiceState(gl, ctx.OnDemand, hostName, svcDesc); found {
				return st.String(), true
			}
		}
	case "SERVICESTATEID":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		_, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if st != nil {
			return strconv.Itoa(int(st.State)), true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if st, found := aggregateGroupServiceState(gl, ctx.OnDemand, hostName, svcDesc); found {
				return strconv.Itoa(int(st)), true
			}
		}
	case "SERVICEDISPLAYNAME":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		svc, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if svc != nil {
			if svc.DisplayName != "" {
				return svc.DisplayName, true
			}
			return svc.Description, true
		}
		if st != nil {
			if st.DisplayName != "" {
				return st.DisplayName, true
			}
			return st.Description, true
		}
	case "SERVICEOUTPUT":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		_, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if st != nil {
			return st.Output, true
		}
	case "LONGSERVICEOUTPUT":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		_, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if st != nil {
			return st.LongOutput, true
		}
	case "SERVICEPERFDATA":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		_, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if st != nil {
			return st.PerfdataRaw, true
		}
	case "SERVICENOTES":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		svc, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if svc != nil && svc.Notes != "" {
			return svc.Notes, true
		}
		if st != nil && st.Notes != "" {
			return st.Notes, true
		}
		if svc != nil || st != nil {
			return "", true
		}
	case "SERVICENOTESURL":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		svc, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if svc != nil && svc.NotesURL != "" {
			return svc.NotesURL, true
		}
		if st != nil && st.NotesURL != "" {
			return st.NotesURL, true
		}
		if svc != nil || st != nil {
			return "", true
		}
	case "SERVICEACTIONURL":
		hostName, svcDesc, ok := strings.Cut(target, ":")
		if !ok || hostName == "" || svcDesc == "" {
			return "", false
		}
		svc, st := ctx.OnDemand.LookupService(hostName, svcDesc)
		if svc != nil && svc.ActionURL != "" {
			return svc.ActionURL, true
		}
		if st != nil && st.ActionURL != "" {
			return st.ActionURL, true
		}
		if svc != nil || st != nil {
			return "", true
		}
	}
	return "", false
}

func worstHostState(members []*domain.HostStatus) domain.HostState {
	worst := domain.HostUp
	for _, st := range members {
		if st == nil {
			continue
		}
		switch st.State {
		case domain.HostDown:
			return domain.HostDown
		case domain.HostUnreachable:
			worst = domain.HostUnreachable
		case domain.HostPending:
			if worst == domain.HostUp {
				worst = domain.HostPending
			}
		case domain.HostUp:
		}
	}
	return worst
}

func aggregateGroupServiceState(gl GroupLookup, od OnDemandLookup, hgName, svcDesc string) (domain.ServiceState, bool) {
	hg, _ := gl.LookupHostGroup(hgName)
	if hg == nil || len(hg.Members) == 0 {
		return domain.ServicePending, false
	}
	found := false
	worst := domain.ServiceOK
	for _, hostName := range hg.Members {
		_, st := od.LookupService(hostName, svcDesc)
		if st == nil {
			continue
		}
		if !found || st.State.Severity() > worst.Severity() {
			worst = st.State
			found = true
		}
	}
	return worst, found
}

func formatNagiosDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSec := int64(d / time.Second)
	days := totalSec / 86400
	rem := totalSec % 86400
	hours := rem / 3600
	rem %= 3600
	mins := rem / 60
	secs := rem % 60
	var buf [48]byte
	b := strconv.AppendInt(buf[:0], days, 10)
	b = append(b, 'd', ' ')
	b = strconv.AppendInt(b, hours, 10)
	b = append(b, 'h', ' ')
	b = strconv.AppendInt(b, mins, 10)
	b = append(b, 'm', ' ')
	b = strconv.AppendInt(b, secs, 10)
	b = append(b, 's')
	return string(b)
}

func lookupSummary(ctx *Context) *SummaryStats {
	if ctx.Summary != nil {
		return ctx.Summary
	}
	if sp, ok := ctx.OnDemand.(SummaryProvider); ok {
		return sp.GetSummary()
	}
	return nil
}

func lookupStandard(upper string, ctx *Context) (string, bool) {
	if strings.HasPrefix(upper, "TOTAL") {
		if val, ok := lookupSummaryMacro(upper, ctx); ok {
			return val, true
		}
	}
	if strings.Contains(upper, "HOST") {
		return lookupHostMacro(upper, ctx)
	}
	if strings.Contains(upper, "SERVICE") {
		return lookupServiceMacro(upper, ctx)
	}
	return lookupContactOrMiscMacro(upper, ctx)
}

func lookupSummaryMacro(upper string, ctx *Context) (string, bool) {
	s := lookupSummary(ctx)
	if s == nil {
		return "", false
	}
	switch upper {
	case "TOTALHOSTSUP":
		return strconv.Itoa(s.TotalHostsUp), true
	case "TOTALHOSTSDOWN":
		return strconv.Itoa(s.TotalHostsDown), true
	case "TOTALHOSTSUNREACHABLE":
		return strconv.Itoa(s.TotalHostsUnreachable), true
	case "TOTALHOSTPROBLEMS":
		return strconv.Itoa(s.TotalHostProblems), true
	case "TOTALHOSTPROBLEMSUNHANDLED":
		return strconv.Itoa(s.TotalHostProblemsUnhandled), true
	case "TOTALHOSTSDOWNUNHANDLED":
		return strconv.Itoa(s.TotalHostsDownUnhandled), true
	case "TOTALHOSTSUNREACHABLEUNHANDLED":
		return strconv.Itoa(s.TotalHostsUnreachableUnhandled), true
	case "TOTALSERVICESOK":
		return strconv.Itoa(s.TotalServicesOK), true
	case "TOTALSERVICESWARNING":
		return strconv.Itoa(s.TotalServicesWarning), true
	case "TOTALSERVICESCRITICAL":
		return strconv.Itoa(s.TotalServicesCritical), true
	case "TOTALSERVICESUNKNOWN":
		return strconv.Itoa(s.TotalServicesUnknown), true
	case "TOTALSERVICEPROBLEMS":
		return strconv.Itoa(s.TotalServiceProblems), true
	case "TOTALSERVICEPROBLEMSUNHANDLED":
		return strconv.Itoa(s.TotalServiceProblemsUnhandled), true
	case "TOTALSERVICESWARNINGUNHANDLED":
		return strconv.Itoa(s.TotalServicesWarningUnhandled), true
	case "TOTALSERVICESCRITICALUNHANDLED":
		return strconv.Itoa(s.TotalServicesCriticalUnhandled), true
	case "TOTALSERVICESUNKNOWNUNHANDLED":
		return strconv.Itoa(s.TotalServicesUnknownUnhandled), true
	}
	return "", false
}

func lookupHostMacro(upper string, ctx *Context) (string, bool) {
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
	case "LASTHOSTSTATE":
		if ctx.HostStatus != nil {
			if ctx.HostStatus.LastState != domain.HostUp && ctx.HostStatus.LastState != domain.HostPending {
				return ctx.HostStatus.LastState.String(), true
			}
			return ctx.HostStatus.LastHardState.String(), true
		}
	case "LASTHOSTSTATEID":
		if ctx.HostStatus != nil {
			if ctx.HostStatus.LastState != domain.HostUp && ctx.HostStatus.LastState != domain.HostPending {
				return strconv.Itoa(int(ctx.HostStatus.LastState)), true
			}
			return strconv.Itoa(int(ctx.HostStatus.LastHardState)), true
		}
	case "LASTHOSTHARDSTATE":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.LastHardState.String(), true
		}
	case "LASTHOSTHARDSTATEID":
		if ctx.HostStatus != nil {
			return strconv.Itoa(int(ctx.HostStatus.LastHardState)), true
		}
	case "HOSTEVENTID":
		if ctx.HostStatus != nil {
			return strconv.FormatUint(ctx.HostStatus.EventID, 10), true
		}
	case "LASTHOSTEVENTID":
		if ctx.HostStatus != nil {
			return strconv.FormatUint(ctx.HostStatus.LastEventID, 10), true
		}
	case "HOSTPROBLEMID":
		if ctx.HostStatus != nil {
			return strconv.FormatUint(ctx.HostStatus.ProblemID, 10), true
		}
	case "LASTHOSTPROBLEMID":
		if ctx.HostStatus != nil {
			return strconv.FormatUint(ctx.HostStatus.LastProblemID, 10), true
		}
	case "HOSTCHECKCOMMAND":
		if ctx.Host != nil && ctx.Host.CheckCommand != "" {
			return ctx.Host.CheckCommand, true
		}
		if ctx.HostStatus != nil {
			return ctx.HostStatus.CheckCommand, true
		}
	case "HOSTCHECKTYPE":
		if ctx.HostStatus != nil {
			if ctx.HostStatus.CheckType == 1 {
				return "PASSIVE", true
			}
			return "ACTIVE", true
		}
	case "HOSTPERCENTCHANGE":
		if ctx.HostStatus != nil {
			return strconv.FormatFloat(ctx.HostStatus.PercentStateChange, 'f', 2, 64), true
		}
	case "HOSTVALUE":
		if ctx.Host != nil {
			return strconv.Itoa(ctx.Host.Importance), true
		}
	case "HOSTACKAUTHORNAME":
		if ctx.AckAuthorName != "" {
			return ctx.AckAuthorName, true
		}
		if ctx.HostStatus != nil {
			return ctx.HostStatus.AckAuthor, true
		}
	case "HOSTACKAUTHORALIAS":
		if ctx.AckAuthorAlias != "" {
			return ctx.AckAuthorAlias, true
		}
		if ctx.HostStatus != nil {
			return ctx.HostStatus.AckAuthor, true
		}
	case "HOSTDURATION":
		if ctx.HostStatus != nil && ctx.HostStatus.LastStateChange != nil && !ctx.Now.IsZero() {
			return formatNagiosDuration(ctx.Now.Sub(*ctx.HostStatus.LastStateChange)), true
		}
	case "HOSTDURATIONSEC":
		if ctx.HostStatus != nil && ctx.HostStatus.LastStateChange != nil && !ctx.Now.IsZero() {
			dur := ctx.Now.Sub(*ctx.HostStatus.LastStateChange)
			if dur < 0 {
				dur = 0
			}
			return strconv.FormatInt(int64(dur/time.Second), 10), true
		}
	case "HOSTLASTCHECK", "LASTHOSTCHECK":
		if ctx.HostStatus != nil {
			if ctx.HostStatus.LastCheck != nil && !ctx.HostStatus.LastCheck.IsZero() {
				return strconv.FormatInt(ctx.HostStatus.LastCheck.Unix(), 10), true
			}
			return "0", true
		}
	case "LASTHOSTSTATECHANGE":
		if ctx.HostStatus != nil {
			if ctx.HostStatus.LastStateChange != nil && !ctx.HostStatus.LastStateChange.IsZero() {
				return strconv.FormatInt(ctx.HostStatus.LastStateChange.Unix(), 10), true
			}
			return "0", true
		}
	case "HOSTEXECUTIONTIME":
		if ctx.HostStatus != nil {
			return strconv.FormatFloat(ctx.HostStatus.ExecutionTimeMs/1000.0, 'f', 3, 64), true
		}
	case "HOSTLATENCY":
		if ctx.HostStatus != nil {
			return strconv.FormatFloat(ctx.HostStatus.LatencyMs/1000.0, 'f', 3, 64), true
		}
	case "HOSTACKAUTHOR":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.AckAuthor, true
		}
	case "HOSTACKCOMMENT":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.AckComment, true
		}
	case "HOSTNOTES":
		if ctx.Host != nil && ctx.Host.Notes != "" {
			return ctx.Host.Notes, true
		}
		if ctx.HostStatus != nil && ctx.HostStatus.Notes != "" {
			return ctx.HostStatus.Notes, true
		}
		if ctx.Host != nil || ctx.HostStatus != nil {
			return "", true
		}
	case "HOSTNOTESURL":
		if ctx.Host != nil && ctx.Host.NotesURL != "" {
			return ctx.Host.NotesURL, true
		}
		if ctx.HostStatus != nil && ctx.HostStatus.NotesURL != "" {
			return ctx.HostStatus.NotesURL, true
		}
		if ctx.Host != nil || ctx.HostStatus != nil {
			return "", true
		}
	case "HOSTACTIONURL":
		if ctx.Host != nil && ctx.Host.ActionURL != "" {
			return ctx.Host.ActionURL, true
		}
		if ctx.HostStatus != nil && ctx.HostStatus.ActionURL != "" {
			return ctx.HostStatus.ActionURL, true
		}
		if ctx.Host != nil || ctx.HostStatus != nil {
			return "", true
		}
	case "HOSTOUTPUT":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.Output, true
		}
	case "LONGHOSTOUTPUT":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.LongOutput, true
		}
	case "HOSTPERFDATA":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.PerfdataRaw, true
		}
	case "HOSTATTEMPT":
		if ctx.HostStatus != nil {
			return strconv.Itoa(ctx.HostStatus.Attempt), true
		}
	case "MAXHOSTATTEMPTS":
		if ctx.Host != nil && ctx.Host.MaxCheckAttempts > 0 {
			return strconv.Itoa(ctx.Host.MaxCheckAttempts), true
		}
		if ctx.HostStatus != nil {
			return strconv.Itoa(ctx.HostStatus.MaxAttempts), true
		}
	case "HOSTDISPLAYNAME":
		if ctx.Host != nil {
			if ctx.Host.DisplayName != "" {
				return ctx.Host.DisplayName, true
			}
			if ctx.Host.Alias != "" {
				return ctx.Host.Alias, true
			}
			return ctx.Host.Name, true
		}
		if ctx.HostStatus != nil {
			if ctx.HostStatus.DisplayName != "" {
				return ctx.HostStatus.DisplayName, true
			}
			if ctx.HostStatus.Alias != "" {
				return ctx.HostStatus.Alias, true
			}
			return ctx.HostStatus.Name, true
		}
	case "HOSTNOTIFICATIONNUMBER":
		if ctx.HostStatus != nil {
			return strconv.Itoa(ctx.HostStatus.NotificationNumber), true
		}
	case "HOSTDOWNTIME":
		if ctx.HostStatus != nil {
			if ctx.HostStatus.DowntimeDepth > 0 {
				return strconv.Itoa(ctx.HostStatus.DowntimeDepth), true
			}
			if ctx.HostStatus.InDowntime {
				return "1", true
			}
			return "0", true
		}
	case "HOSTGROUPNAME":
		if ctx.HostGroup != nil {
			return ctx.HostGroup.Name, true
		}
		if ctx.Host != nil {
			if len(ctx.Host.HostGroups) > 0 {
				return ctx.Host.HostGroups[0], true
			}
			return "", true
		}
		if ctx.HostStatus != nil {
			if len(ctx.HostStatus.HostGroups) > 0 {
				return ctx.HostStatus.HostGroups[0], true
			}
			return "", true
		}
	case "HOSTGROUPNAMES":
		if ctx.Host != nil {
			return strings.Join(ctx.Host.HostGroups, ","), true
		}
		if ctx.HostStatus != nil {
			return strings.Join(ctx.HostStatus.HostGroups, ","), true
		}
	case "HOSTGROUPALIAS":
		if ctx.HostGroup != nil {
			return ctx.HostGroup.Alias, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if hgName, okName := firstHostGroup(ctx); okName {
				if hg, _ := gl.LookupHostGroup(hgName); hg != nil {
					return hg.Alias, true
				}
			}
		}
	case "HOSTGROUPMEMBERS":
		if ctx.HostGroup != nil {
			return strings.Join(ctx.HostGroup.Members, ","), true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if hgName, okName := firstHostGroup(ctx); okName {
				if hg, _ := gl.LookupHostGroup(hgName); hg != nil {
					return strings.Join(hg.Members, ","), true
				}
			}
		}
	case "HOSTGROUPNOTES":
		if ctx.HostGroup != nil {
			return ctx.HostGroup.Notes, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if hgName, okName := firstHostGroup(ctx); okName {
				if hg, _ := gl.LookupHostGroup(hgName); hg != nil {
					return hg.Notes, true
				}
			}
		}
	case "HOSTGROUPNOTESURL":
		if ctx.HostGroup != nil {
			return ctx.HostGroup.NotesURL, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if hgName, okName := firstHostGroup(ctx); okName {
				if hg, _ := gl.LookupHostGroup(hgName); hg != nil {
					return hg.NotesURL, true
				}
			}
		}
	case "HOSTGROUPACTIONURL":
		if ctx.HostGroup != nil {
			return ctx.HostGroup.ActionURL, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if hgName, okName := firstHostGroup(ctx); okName {
				if hg, _ := gl.LookupHostGroup(hgName); hg != nil {
					return hg.ActionURL, true
				}
			}
		}
	case "HOSTSTATETYPE":
		if ctx.HostStatus != nil {
			return ctx.HostStatus.StateType.String(), true
		}
	}
	return "", false
}

func lookupServiceMacro(upper string, ctx *Context) (string, bool) {
	switch upper {
	case "SERVICEDESC":
		if ctx.Service != nil {
			return ctx.Service.Description, true
		}
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.Description, true
		}
	case "SERVICEDISPLAYNAME":
		if ctx.Service != nil {
			if ctx.Service.DisplayName != "" {
				return ctx.Service.DisplayName, true
			}
			return ctx.Service.Description, true
		}
		if ctx.ServiceStatus != nil {
			if ctx.ServiceStatus.DisplayName != "" {
				return ctx.ServiceStatus.DisplayName, true
			}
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
	case "LASTSERVICESTATE":
		if ctx.ServiceStatus != nil {
			if ctx.ServiceStatus.LastState != domain.ServiceOK && ctx.ServiceStatus.LastState != domain.ServicePending {
				return ctx.ServiceStatus.LastState.String(), true
			}
			return ctx.ServiceStatus.LastHardState.String(), true
		}
	case "LASTSERVICESTATEID":
		if ctx.ServiceStatus != nil {
			if ctx.ServiceStatus.LastState != domain.ServiceOK && ctx.ServiceStatus.LastState != domain.ServicePending {
				return strconv.Itoa(int(ctx.ServiceStatus.LastState)), true
			}
			return strconv.Itoa(int(ctx.ServiceStatus.LastHardState)), true
		}
	case "LASTSERVICEHARDSTATE":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.LastHardState.String(), true
		}
	case "LASTSERVICEHARDSTATEID":
		if ctx.ServiceStatus != nil {
			return strconv.Itoa(int(ctx.ServiceStatus.LastHardState)), true
		}
	case "SERVICEEVENTID":
		if ctx.ServiceStatus != nil {
			return strconv.FormatUint(ctx.ServiceStatus.EventID, 10), true
		}
	case "LASTSERVICEEVENTID":
		if ctx.ServiceStatus != nil {
			return strconv.FormatUint(ctx.ServiceStatus.LastEventID, 10), true
		}
	case "SERVICEPROBLEMID":
		if ctx.ServiceStatus != nil {
			return strconv.FormatUint(ctx.ServiceStatus.ProblemID, 10), true
		}
	case "LASTSERVICEPROBLEMID":
		if ctx.ServiceStatus != nil {
			return strconv.FormatUint(ctx.ServiceStatus.LastProblemID, 10), true
		}
	case "SERVICECHECKCOMMAND":
		if ctx.Service != nil && ctx.Service.CheckCommand != "" {
			return ctx.Service.CheckCommand, true
		}
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.CheckCommand, true
		}
	case "SERVICECHECKTYPE":
		if ctx.ServiceStatus != nil {
			if ctx.ServiceStatus.CheckType == 1 {
				return "PASSIVE", true
			}
			return "ACTIVE", true
		}
	case "SERVICEISVOLATILE":
		if ctx.Service != nil {
			if ctx.Service.IsVolatile {
				return "1", true
			}
			return "0", true
		}
	case "SERVICEPERCENTCHANGE":
		if ctx.ServiceStatus != nil {
			return strconv.FormatFloat(ctx.ServiceStatus.PercentStateChange, 'f', 2, 64), true
		}
	case "SERVICEVALUE":
		if ctx.Service != nil {
			return strconv.Itoa(ctx.Service.Importance), true
		}
	case "SERVICEACKAUTHORNAME":
		if ctx.AckAuthorName != "" {
			return ctx.AckAuthorName, true
		}
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.AckAuthor, true
		}
	case "SERVICEACKAUTHORALIAS":
		if ctx.AckAuthorAlias != "" {
			return ctx.AckAuthorAlias, true
		}
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.AckAuthor, true
		}
	case "SERVICEDURATION":
		if ctx.ServiceStatus != nil && ctx.ServiceStatus.LastStateChange != nil && !ctx.Now.IsZero() {
			return formatNagiosDuration(ctx.Now.Sub(*ctx.ServiceStatus.LastStateChange)), true
		}
	case "SERVICEDURATIONSEC":
		if ctx.ServiceStatus != nil && ctx.ServiceStatus.LastStateChange != nil && !ctx.Now.IsZero() {
			dur := ctx.Now.Sub(*ctx.ServiceStatus.LastStateChange)
			if dur < 0 {
				dur = 0
			}
			return strconv.FormatInt(int64(dur/time.Second), 10), true
		}
	case "SERVICELASTCHECK", "LASTSERVICECHECK":
		if ctx.ServiceStatus != nil {
			if ctx.ServiceStatus.LastCheck != nil && !ctx.ServiceStatus.LastCheck.IsZero() {
				return strconv.FormatInt(ctx.ServiceStatus.LastCheck.Unix(), 10), true
			}
			return "0", true
		}
	case "LASTSERVICESTATECHANGE":
		if ctx.ServiceStatus != nil {
			if ctx.ServiceStatus.LastStateChange != nil && !ctx.ServiceStatus.LastStateChange.IsZero() {
				return strconv.FormatInt(ctx.ServiceStatus.LastStateChange.Unix(), 10), true
			}
			return "0", true
		}
	case "SERVICEEXECUTIONTIME":
		if ctx.ServiceStatus != nil {
			return strconv.FormatFloat(ctx.ServiceStatus.ExecutionTimeMs/1000.0, 'f', 3, 64), true
		}
	case "SERVICELATENCY":
		if ctx.ServiceStatus != nil {
			return strconv.FormatFloat(ctx.ServiceStatus.LatencyMs/1000.0, 'f', 3, 64), true
		}
	case "SERVICEACKAUTHOR":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.AckAuthor, true
		}
	case "SERVICEACKCOMMENT":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.AckComment, true
		}
	case "SERVICENOTES":
		if ctx.Service != nil && ctx.Service.Notes != "" {
			return ctx.Service.Notes, true
		}
		if ctx.ServiceStatus != nil && ctx.ServiceStatus.Notes != "" {
			return ctx.ServiceStatus.Notes, true
		}
		if ctx.Service != nil || ctx.ServiceStatus != nil {
			return "", true
		}
	case "SERVICENOTESURL":
		if ctx.Service != nil && ctx.Service.NotesURL != "" {
			return ctx.Service.NotesURL, true
		}
		if ctx.ServiceStatus != nil && ctx.ServiceStatus.NotesURL != "" {
			return ctx.ServiceStatus.NotesURL, true
		}
		if ctx.Service != nil || ctx.ServiceStatus != nil {
			return "", true
		}
	case "SERVICEACTIONURL":
		if ctx.Service != nil && ctx.Service.ActionURL != "" {
			return ctx.Service.ActionURL, true
		}
		if ctx.ServiceStatus != nil && ctx.ServiceStatus.ActionURL != "" {
			return ctx.ServiceStatus.ActionURL, true
		}
		if ctx.Service != nil || ctx.ServiceStatus != nil {
			return "", true
		}
	case "SERVICEOUTPUT":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.Output, true
		}
	case "LONGSERVICEOUTPUT":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.LongOutput, true
		}
	case "SERVICEPERFDATA":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.PerfdataRaw, true
		}
	case "SERVICEATTEMPT":
		if ctx.ServiceStatus != nil {
			return strconv.Itoa(ctx.ServiceStatus.Attempt), true
		}
	case "MAXSERVICEATTEMPTS":
		if ctx.Service != nil && ctx.Service.MaxCheckAttempts > 0 {
			return strconv.Itoa(ctx.Service.MaxCheckAttempts), true
		}
		if ctx.ServiceStatus != nil {
			return strconv.Itoa(ctx.ServiceStatus.MaxAttempts), true
		}
	case "SERVICENOTIFICATIONNUMBER":
		if ctx.ServiceStatus != nil {
			return strconv.Itoa(ctx.ServiceStatus.NotificationNumber), true
		}
	case "SERVICEDOWNTIME":
		if ctx.ServiceStatus != nil {
			if ctx.ServiceStatus.DowntimeDepth > 0 {
				return strconv.Itoa(ctx.ServiceStatus.DowntimeDepth), true
			}
			if ctx.ServiceStatus.InDowntime {
				return "1", true
			}
			return "0", true
		}
	case "SERVICEGROUPNAME":
		if ctx.ServiceGroup != nil {
			return ctx.ServiceGroup.Name, true
		}
		if ctx.Service != nil {
			if len(ctx.Service.ServiceGroups) > 0 {
				return ctx.Service.ServiceGroups[0], true
			}
			return "", true
		}
		if ctx.ServiceStatus != nil {
			if len(ctx.ServiceStatus.ServiceGroups) > 0 {
				return ctx.ServiceStatus.ServiceGroups[0], true
			}
			return "", true
		}
	case "SERVICEGROUPNAMES":
		if ctx.Service != nil {
			return strings.Join(ctx.Service.ServiceGroups, ","), true
		}
		if ctx.ServiceStatus != nil {
			return strings.Join(ctx.ServiceStatus.ServiceGroups, ","), true
		}
	case "SERVICEGROUPALIAS":
		if ctx.ServiceGroup != nil {
			return ctx.ServiceGroup.Alias, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if sgName, okName := firstServiceGroup(ctx); okName {
				if sg, _ := gl.LookupServiceGroup(sgName); sg != nil {
					return sg.Alias, true
				}
			}
		}
	case "SERVICEGROUPMEMBERS":
		if ctx.ServiceGroup != nil {
			return formatServiceGroupMembers(ctx.ServiceGroup.Members), true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if sgName, okName := firstServiceGroup(ctx); okName {
				if sg, _ := gl.LookupServiceGroup(sgName); sg != nil {
					return formatServiceGroupMembers(sg.Members), true
				}
			}
		}
	case "SERVICEGROUPNOTES":
		if ctx.ServiceGroup != nil {
			return ctx.ServiceGroup.Notes, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if sgName, okName := firstServiceGroup(ctx); okName {
				if sg, _ := gl.LookupServiceGroup(sgName); sg != nil {
					return sg.Notes, true
				}
			}
		}
	case "SERVICEGROUPNOTESURL":
		if ctx.ServiceGroup != nil {
			return ctx.ServiceGroup.NotesURL, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if sgName, okName := firstServiceGroup(ctx); okName {
				if sg, _ := gl.LookupServiceGroup(sgName); sg != nil {
					return sg.NotesURL, true
				}
			}
		}
	case "SERVICEGROUPACTIONURL":
		if ctx.ServiceGroup != nil {
			return ctx.ServiceGroup.ActionURL, true
		}
		if gl, ok := ctx.OnDemand.(GroupLookup); ok {
			if sgName, okName := firstServiceGroup(ctx); okName {
				if sg, _ := gl.LookupServiceGroup(sgName); sg != nil {
					return sg.ActionURL, true
				}
			}
		}
	case "SERVICESTATETYPE":
		if ctx.ServiceStatus != nil {
			return ctx.ServiceStatus.StateType.String(), true
		}
	}
	return "", false
}

func lookupContactOrMiscMacro(upper string, ctx *Context) (string, bool) {
	switch upper {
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
	case "CONTACTPAGER":
		if ctx.Contact != nil {
			return ctx.Contact.Pager, true
		}
	case "CONTACTADDRESS1", "CONTACTADDRESS2", "CONTACTADDRESS3", "CONTACTADDRESS4", "CONTACTADDRESS5", "CONTACTADDRESS6":
		if ctx.Contact != nil {
			idx := int(upper[len(upper)-1] - '1')
			if idx >= 0 && idx < len(ctx.Contact.Addresses) {
				return ctx.Contact.Addresses[idx], true
			}
			return "", true
		}
	case "ADMINEMAIL":
		if ctx.GlobalSettings != nil {
			return ctx.GlobalSettings.AdminEmail, true
		}
	case "ADMINPAGER":
		if ctx.GlobalSettings != nil {
			return ctx.GlobalSettings.AdminPager, true
		}
	case "CONTACTGROUPNAME":
		if ctx.ContactGroup != nil {
			return ctx.ContactGroup.Name, true
		}
		if len(ctx.ContactGroups) > 0 {
			return ctx.ContactGroups[0], true
		}
		if ctx.Contact != nil {
			if len(ctx.Contact.ContactGroups) > 0 {
				return ctx.Contact.ContactGroups[0], true
			}
			return "", true
		}
	case "CONTACTGROUPNAMES":
		if len(ctx.ContactGroups) > 0 {
			return strings.Join(ctx.ContactGroups, ","), true
		}
		if ctx.Contact != nil {
			return strings.Join(ctx.Contact.ContactGroups, ","), true
		}
		if ctx.ContactGroup != nil {
			return ctx.ContactGroup.Name, true
		}
	case "CONTACTGROUPALIAS":
		if ctx.ContactGroup != nil {
			return ctx.ContactGroup.Alias, true
		}
	case "NOTIFICATIONTYPE":
		if ctx.NotificationType != "" {
			return ctx.NotificationType, true
		}
	case "NOTIFICATIONCOMMENT":
		return ctx.NotificationComment, true
	case "NOTIFICATIONAUTHOR":
		return ctx.NotificationAuthor, true
	case "NOTIFICATIONAUTHORNAME":
		if ctx.NotificationAuthorName != "" {
			return ctx.NotificationAuthorName, true
		}
		return ctx.NotificationAuthor, true
	case "NOTIFICATIONAUTHORALIAS":
		if ctx.NotificationAuthorAlias != "" {
			return ctx.NotificationAuthorAlias, true
		}
		return ctx.NotificationAuthor, true
	case "NOTIFICATIONNUMBER":
		if ctx.ServiceStatus != nil {
			return strconv.Itoa(ctx.ServiceStatus.NotificationNumber), true
		}
		if ctx.HostStatus != nil {
			return strconv.Itoa(ctx.HostStatus.NotificationNumber), true
		}
	case "NOTIFICATIONISESCALATED":
		if ctx.NotificationIsEscalated {
			return "1", true
		}
		return "0", true
	case "NOTIFICATIONRECIPIENTS":
		return ctx.NotificationRecipients, true
	case "PROCESSSTARTTIME":
		if !ctx.ProgramStartTime.IsZero() {
			return strconv.FormatInt(ctx.ProgramStartTime.Unix(), 10), true
		}
	case "EVENTSTARTTIME":
		if !ctx.EventStartTime.IsZero() {
			return strconv.FormatInt(ctx.EventStartTime.Unix(), 10), true
		}
	case "LONGDATETIME":
		if !ctx.Now.IsZero() {
			return formatDate(ctx, "long"), true
		}
	case "SHORTDATETIME":
		if !ctx.Now.IsZero() {
			return formatDate(ctx, "short"), true
		}
	case "DATE":
		if !ctx.Now.IsZero() {
			return formatDate(ctx, "date"), true
		}
	case "TIME":
		if !ctx.Now.IsZero() {
			return formatDate(ctx, "time"), true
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
	var stackBuf [128]byte
	cur := stackBuf[:0]
	inSingle := false
	inDouble := false
	hasToken := false
	tokStart := -1
	dirty := false

	materialize := func(end int) {
		if !dirty && tokStart >= 0 {
			cur = append(cur[:0], cmd[tokStart:end]...)
			dirty = true
		}
	}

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
				materialize(i)
				cur = append(cur, next)
				i++
				hasToken = true
				continue
			}
			if next == '\\' {
				isWin := (!dirty && tokStart >= 0 && looksLikeWindowsPathBytes([]byte(cmd[tokStart:i]))) ||
					(dirty && looksLikeWindowsPathBytes(cur))
				if !isWin && (i+2 >= n || cmd[i+2] == ' ' || cmd[i+2] == '\t' || cmd[i+2] == '\r' || cmd[i+2] == '\n' || cmd[i+2] == '\\') {
					materialize(i)
					cur = append(cur, '\\')
					i++
					hasToken = true
					continue
				}
			}
			if next == ' ' || next == '\t' {
				isWin := (!dirty && tokStart >= 0 && looksLikeWindowsPathBytes([]byte(cmd[tokStart:i]))) ||
					(dirty && looksLikeWindowsPathBytes(cur))
				if !isWin {
					materialize(i)
					cur = append(cur, next)
					i++
					hasToken = true
					continue
				}
			}
		}
		if b == '\'' {
			materialize(i)
			inSingle = true
			hasToken = true
			continue
		}
		if b == '"' {
			materialize(i)
			inDouble = true
			hasToken = true
			continue
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			if hasToken {
				if !dirty && tokStart >= 0 {
					args = append(args, cmd[tokStart:i])
				} else {
					args = append(args, string(cur))
				}
				cur = cur[:0]
				hasToken = false
				tokStart = -1
				dirty = false
			}
			continue
		}
		if !hasToken {
			tokStart = i
			hasToken = true
			dirty = false
		} else if dirty {
			cur = append(cur, b)
		}
	}

	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in command line")
	}
	if hasToken {
		if !dirty && tokStart >= 0 {
			args = append(args, cmd[tokStart:n])
		} else {
			args = append(args, string(cur))
		}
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

func formatDate(ctx *Context, kind string) string {
	t := ctx.Now.In(effectiveLocation(ctx))
	df := effectiveDateFormat(ctx)
	switch kind {
	case "long":
		switch df {
		case "us":
			return t.Format("Mon Jan 2 15:04:05 MST 2006")
		case "euro":
			return t.Format("Mon 2 Jan 15:04:05 MST 2006")
		case "iso8601":
			return t.Format("2006-01-02 15:04:05")
		case "strict-iso8601":
			return t.Format(time.RFC3339)
		default:
			return t.Format(time.RFC3339)
		}
	case "short":
		switch df {
		case "us":
			return t.Format("01-02-2006 15:04:05")
		case "euro":
			return t.Format("02-01-2006 15:04:05")
		case "strict-iso8601":
			return t.Format(time.RFC3339)
		default:
			return t.Format("2006-01-02 15:04:05")
		}
	case "date":
		switch df {
		case "us":
			return t.Format("01-02-2006")
		case "euro":
			return t.Format("02-01-2006")
		default:
			return t.Format("2006-01-02")
		}
	case "time":
		return t.Format("15:04:05")
	default:
		return t.Format(time.RFC3339)
	}
}

func firstHostGroup(ctx *Context) (string, bool) {
	if ctx.Host != nil && len(ctx.Host.HostGroups) > 0 {
		return ctx.Host.HostGroups[0], true
	}
	if ctx.HostStatus != nil && len(ctx.HostStatus.HostGroups) > 0 {
		return ctx.HostStatus.HostGroups[0], true
	}
	return "", false
}

func firstServiceGroup(ctx *Context) (string, bool) {
	if ctx.Service != nil && len(ctx.Service.ServiceGroups) > 0 {
		return ctx.Service.ServiceGroups[0], true
	}
	if ctx.ServiceStatus != nil && len(ctx.ServiceStatus.ServiceGroups) > 0 {
		return ctx.ServiceStatus.ServiceGroups[0], true
	}
	return "", false
}

func formatServiceGroupMembers(members []domain.ServiceKey) string {
	if len(members) == 0 {
		return ""
	}
	var b strings.Builder
	for i, m := range members {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(m.HostName)
		b.WriteByte(',')
		b.WriteString(m.Description)
	}
	return b.String()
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

var envStandardMacros = []string{
	"HOSTNAME", "HOSTDISPLAYNAME", "HOSTALIAS", "HOSTADDRESS",
	"HOSTSTATE", "HOSTSTATEID", "HOSTSTATETYPE",
	"LASTHOSTSTATE", "LASTHOSTSTATEID", "LASTHOSTCHECK", "LASTHOSTSTATECHANGE",
	"HOSTDURATION", "HOSTDURATIONSEC", "HOSTLASTCHECK",
	"HOSTOUTPUT", "LONGHOSTOUTPUT", "HOSTPERFDATA",
	"HOSTATTEMPT", "MAXHOSTATTEMPTS", "HOSTNOTIFICATIONNUMBER", "HOSTDOWNTIME",
	"HOSTEXECUTIONTIME", "HOSTLATENCY", "HOSTACKAUTHOR", "HOSTACKCOMMENT",
	"HOSTNOTES", "HOSTNOTESURL", "HOSTACTIONURL",
	"HOSTGROUPNAME", "HOSTGROUPNAMES", "HOSTGROUPALIAS", "HOSTGROUPMEMBERS",
	"SERVICEDESC", "SERVICEDISPLAYNAME",
	"SERVICESTATE", "SERVICESTATEID", "SERVICESTATETYPE",
	"LASTSERVICESTATE", "LASTSERVICESTATEID", "LASTSERVICECHECK", "LASTSERVICESTATECHANGE",
	"SERVICEDURATION", "SERVICEDURATIONSEC", "SERVICELASTCHECK",
	"SERVICEOUTPUT", "LONGSERVICEOUTPUT", "SERVICEPERFDATA",
	"SERVICEATTEMPT", "MAXSERVICEATTEMPTS", "SERVICENOTIFICATIONNUMBER", "SERVICEDOWNTIME",
	"SERVICEEXECUTIONTIME", "SERVICELATENCY", "SERVICEACKAUTHOR", "SERVICEACKCOMMENT",
	"SERVICENOTES", "SERVICENOTESURL", "SERVICEACTIONURL",
	"SERVICEGROUPNAME", "SERVICEGROUPNAMES", "SERVICEGROUPALIAS", "SERVICEGROUPMEMBERS",
	"CONTACTNAME", "CONTACTALIAS", "CONTACTEMAIL", "CONTACTPAGER",
	"CONTACTGROUPNAME", "CONTACTGROUPNAMES", "CONTACTGROUPALIAS",
	"NOTIFICATIONTYPE", "NOTIFICATIONCOMMENT", "NOTIFICATIONAUTHOR",
	"NOTIFICATIONISESCALATED", "NOTIFICATIONRECIPIENTS",
	"LONGDATETIME", "SHORTDATETIME", "DATE", "TIME", "TIMET",
	"TOTALHOSTSUP", "TOTALHOSTSDOWN", "TOTALHOSTSUNREACHABLE", "TOTALHOSTPROBLEMS",
	"TOTALSERVICESOK", "TOTALSERVICESWARNING", "TOTALSERVICESCRITICAL", "TOTALSERVICESUNKNOWN", "TOTALSERVICEPROBLEMS",
}

// BuildEnvMacros materializes standard and custom macros as environment variables prefixed with
// prefix (defaults to "NAGIOS_" when empty; e.g. "SHINKEN_"). As in Nagios, $USERn$ macros are
// left out: they hold passwords, and commands get those they use on their command line.
func BuildEnvMacros(ctx Context, prefix string) map[string]string {
	if prefix == "" {
		prefix = "NAGIOS_"
	} else if !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}
	env := make(map[string]string, len(envStandardMacros))
	for _, name := range envStandardMacros {
		if val, ok := lookupStandard(name, &ctx); ok {
			env[prefix+name] = val
		}
	}
	if ctx.Host != nil {
		for k, v := range ctx.Host.CustomVars {
			clean := strings.TrimPrefix(strings.ToUpper(k), "_")
			if clean != "" {
				env[prefix+"_HOST"+clean] = v
			}
		}
	}
	if ctx.Service != nil {
		for k, v := range ctx.Service.CustomVars {
			clean := strings.TrimPrefix(strings.ToUpper(k), "_")
			if clean != "" {
				env[prefix+"_SERVICE"+clean] = v
			}
		}
	}
	if ctx.Contact != nil {
		for k, v := range ctx.Contact.CustomVars {
			clean := strings.TrimPrefix(strings.ToUpper(k), "_")
			if clean != "" {
				env[prefix+"_CONTACT"+clean] = v
			}
		}
	}
	return env
}
