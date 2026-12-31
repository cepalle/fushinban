// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

// subject is the kind of object that a macro is about.
type subject int

const (
	subjectNone subject = iota
	subjectHost
	subjectHostGroup
	subjectService
	subjectServiceGroup
	subjectContact
	subjectContactGroup
)

// subjectOf returns the kind of object that a macro is about, from its name.
func subjectOf(upper string) subject {
	switch {
	case upper == "":
		return subjectNone
	case upper[0] == '_':
		switch {
		case strings.HasPrefix(upper, "_HOST"):
			return subjectHost
		case strings.HasPrefix(upper, "_SERVICE"):
			return subjectService
		case strings.HasPrefix(upper, "_CONTACT"):
			return subjectContact
		}
		return subjectNone
	case strings.HasPrefix(upper, "TOTAL"):
		if strings.HasPrefix(upper, "TOTALHOSTSERVICES") {
			return subjectHost
		}
		return subjectNone
	case strings.HasPrefix(upper, "NOTIFICATION"), strings.HasSuffix(upper, "PERFDATAFILE"):
		return subjectNone
	case strings.HasPrefix(upper, "HOSTGROUP") && upper != "HOSTGROUPNAMES":
		return subjectHostGroup
	case strings.HasPrefix(upper, "SERVICEGROUP") && upper != "SERVICEGROUPNAMES":
		return subjectServiceGroup
	case strings.HasPrefix(upper, "CONTACTGROUP") && upper != "CONTACTGROUPNAMES":
		return subjectContactGroup
	case strings.HasPrefix(upper, "CONTACT"):
		return subjectContact
	case strings.Contains(upper, "HOST"):
		return subjectHost
	case strings.Contains(upper, "SERVICE"):
		return subjectService
	}
	return subjectNone
}

// lookupStandard returns the value of a macro that has no target, and whether it has one here.
func lookupStandard(upper string, ctx *Context) (value string, ok bool) {
	switch subjectOf(upper) {
	case subjectHost:
		value, ok = lookupHost(upper, ctx)
	case subjectHostGroup:
		value, ok = lookupHostGroup(upper, ctx)
	case subjectService:
		value, ok = lookupService(upper, ctx)
	case subjectServiceGroup:
		value, ok = lookupServiceGroup(upper, ctx)
	case subjectContact:
		value, ok = lookupContact(upper, ctx)
	case subjectContactGroup:
		value, ok = lookupContactGroup(upper, ctx)
	case subjectNone:
		value, ok = lookupMisc(upper, ctx)
	}
	if ok && ctx.IllegalChars != "" && fromOutside(upper) {
		value = StripIllegalChars(value, ctx.IllegalChars)
	}
	return value, ok
}

// fromOutside reports whether a macro holds what a plugin or a person wrote. Those are the ones
// that illegal_macro_output_chars applies to.
func fromOutside(upper string) bool {
	switch upper {
	case "HOSTOUTPUT", "LONGHOSTOUTPUT", "HOSTPERFDATA",
		"HOSTACKAUTHOR", "HOSTACKAUTHORNAME", "HOSTACKAUTHORALIAS", "HOSTACKCOMMENT",
		"SERVICEOUTPUT", "LONGSERVICEOUTPUT", "SERVICEPERFDATA",
		"SERVICEACKAUTHOR", "SERVICEACKAUTHORNAME", "SERVICEACKAUTHORALIAS", "SERVICEACKCOMMENT",
		"NOTIFICATIONAUTHOR", "NOTIFICATIONAUTHORNAME", "NOTIFICATIONAUTHORALIAS", "NOTIFICATIONCOMMENT":
		return true
	}
	return false
}

// lookupCustom returns the value of $_HOSTNAME$, $_SERVICENAME$ or $_CONTACTNAME$: "" when the
// object does not have the variable NAME.
func lookupCustom(name, upper string, ctx *Context) (string, bool) {
	var vars, live map[string]string
	var skip int
	switch subjectOf(upper) {
	case subjectHost:
		if ctx.Host == nil && ctx.HostStatus == nil {
			return "", false
		}
		if skip = len("_HOST"); ctx.Host != nil {
			vars = ctx.Host.CustomVars
		}
		if ctx.HostStatus != nil {
			live = ctx.HostStatus.CustomVars
		}
	case subjectService:
		if ctx.Service == nil && ctx.ServiceStatus == nil {
			return "", false
		}
		if skip = len("_SERVICE"); ctx.Service != nil {
			vars = ctx.Service.CustomVars
		}
		if ctx.ServiceStatus != nil {
			live = ctx.ServiceStatus.CustomVars
		}
	case subjectContact:
		if ctx.Contact == nil {
			return "", false
		}
		skip, vars = len("_CONTACT"), ctx.Contact.CustomVars
	default:
		return "", false
	}
	if len(upper) == skip {
		return "", false
	}
	if val, ok := lookupCustomVar(vars, name[skip:], upper[skip:]); ok {
		return val, true
	}
	val, _ := lookupCustomVar(live, name[skip:], upper[skip:])
	return val, true
}

func number(n int) string { return strconv.Itoa(n) }

// stateID returns the code of a state. As with Nagios and Shinken, an object never checked has the
// code of a healthy one.
func stateID(state, pending int) string {
	if state == pending {
		state = 0
	}
	return number(state)
}

func stateType(t domain.StateType, pending bool) string {
	if pending {
		t = domain.StateHard
	}
	return t.String()
}

func identifier(n uint64) string { return strconv.FormatUint(n, 10) }

func seconds(ms float64) string { return strconv.FormatFloat(ms/1000, 'f', 3, 64) }

func percent(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

func yesNo(b bool) string {
	if b {
		return "YES"
	}
	return "NO"
}

func flag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func stamp(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "0"
	}
	return strconv.FormatInt(t.Unix(), 10)
}

func checkType(passive int) string {
	if passive == 1 {
		return "PASSIVE"
	}
	return "ACTIVE"
}

func downtimeDepth(depth int, in bool) string {
	if depth == 0 && in {
		depth = 1
	}
	return number(depth)
}

// since returns how long an object has been in its state.
func (ctx *Context) since(change *time.Time) time.Duration {
	if change == nil || change.IsZero() || ctx.Now.IsZero() {
		return 0
	}
	return max(ctx.Now.Sub(*change), 0)
}

func formatNagiosDuration(d time.Duration) string {
	total := int64(d / time.Second)
	var buf [48]byte
	b := strconv.AppendInt(buf[:0], total/86400, 10)
	b = append(b, 'd', ' ')
	b = strconv.AppendInt(b, total%86400/3600, 10)
	b = append(b, 'h', ' ')
	b = strconv.AppendInt(b, total%3600/60, 10)
	b = append(b, 'm', ' ')
	b = strconv.AppendInt(b, total%60, 10)
	b = append(b, 's')
	return string(b)
}

// note returns notes, which may contain macros themselves.
func (ctx *Context) note(text string) (string, bool) { return ctx.nested(text, false), true }

// noteURL is note for a URL: the values of the macros in it are encoded.
func (ctx *Context) noteURL(text string) (string, bool) { return ctx.nested(text, true), true }

func (ctx *Context) nested(text string, url bool) string {
	if ctx.inNote || strings.IndexByte(text, '$') < 0 {
		return text
	}
	in := *ctx
	in.inNote, in.encodeURL = true, url
	return resolvePtr(text, &in, true)
}

// encodeURL encodes everything but the characters that RFC 3986 calls unreserved.
func encodeURL(s string) string {
	const hex = "0123456789ABCDEF"
	plain := func(c byte) bool {
		return isMacroByte(c) || c == '.' || c == '-' || c == '~'
	}
	var b strings.Builder
	for i := range len(s) {
		if c := s[i]; plain(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func (ctx *Context) websiteURL() string {
	if ctx.GlobalSettings != nil && ctx.GlobalSettings.WebsiteURL != "" {
		return ctx.GlobalSettings.WebsiteURL
	}
	return "website_url not set"
}

// authorAlias returns the alias of the contact who wrote something, or the name of who did.
func (ctx *Context) authorAlias(given, author string) string {
	if given != "" {
		return given
	}
	if c := ctx.contact(author); c != nil && c.Alias != "" {
		return c.Alias
	}
	return author
}

func hostName(h *domain.Host, st *domain.HostStatus) string {
	if h != nil {
		return h.Name
	}
	if st != nil {
		return st.Name
	}
	return ""
}

func lookupHost(upper string, ctx *Context) (string, bool) {
	h, st := ctx.Host, ctx.HostStatus
	if h == nil && st == nil {
		return "", false
	}
	// What the configuration says comes first: the status only has a copy of it.
	if h == nil {
		h = &domain.Host{
			Name: st.Name, Alias: st.Alias, Address: st.Address, DisplayName: st.DisplayName, HostGroups: st.HostGroups,
			CheckCommand: st.CheckCommand, MaxCheckAttempts: st.MaxAttempts,
			Notes: st.Notes, NotesURL: st.NotesURL, ActionURL: st.ActionURL,
		}
	}
	switch upper {
	case "HOSTADDRESS":
		return h.Address, true
	case "HOSTNAME":
		return h.Name, true
	case "HOSTALIAS":
		return h.Alias, true
	case "HOSTDISPLAYNAME":
		return cmp.Or(h.DisplayName, h.Alias, h.Name), true
	case "HOSTGROUPNAMES":
		return strings.Join(h.HostGroups, ","), true
	case "HOSTIMPORTANCE", "HOSTVALUE":
		return number(h.Importance), true
	case "HOSTANDSERVICESIMPORTANCE":
		return number(h.Importance + ctx.hostServices(h.Name).Importance), true
	case "TOTALHOSTSERVICES":
		return number(ctx.hostServices(h.Name).Total), true
	case "TOTALHOSTSERVICESOK":
		return number(ctx.hostServices(h.Name).OK), true
	case "TOTALHOSTSERVICESWARNING":
		return number(ctx.hostServices(h.Name).Warning), true
	case "TOTALHOSTSERVICESUNKNOWN":
		return number(ctx.hostServices(h.Name).Unknown), true
	case "TOTALHOSTSERVICESCRITICAL":
		return number(ctx.hostServices(h.Name).Critical), true
	case "HOSTINFOURL":
		return ctx.websiteURL() + "/cgi-bin/extinfo.cgi?type=1&host=" + encodeURL(h.Name), true
	case "HOSTNOTIFICATIONPERIOD":
		return h.NotificationPeriod, true
	case "HOSTNOTES":
		return ctx.note(h.Notes)
	case "HOSTNOTESURL":
		return ctx.noteURL(h.NotesURL)
	case "HOSTACTIONURL":
		return ctx.noteURL(h.ActionURL)
	case "HOSTCHECKCOMMAND":
		if h.CheckCommand != "" || st == nil {
			return h.CheckCommand, true
		}
		return st.CheckCommand, true
	case "MAXHOSTATTEMPTS":
		if h.MaxCheckAttempts > 0 || st == nil {
			return number(h.MaxCheckAttempts), true
		}
		return number(st.MaxAttempts), true
	}
	if st == nil {
		return "", false
	}
	const pending = int(domain.HostPending)
	switch upper {
	case "HOSTSTATE":
		return st.State.String(), true
	case "HOSTSTATEID":
		return stateID(int(st.State), pending), true
	case "HOSTSTATETYPE":
		return stateType(st.StateType, int(st.State) == pending), true
	case "LASTHOSTSTATE":
		return st.LastState.String(), true
	case "LASTHOSTSTATEID":
		return stateID(int(st.LastState), pending), true
	case "LASTHOSTHARDSTATE":
		return st.LastHardState.String(), true
	case "LASTHOSTHARDSTATEID":
		return stateID(int(st.LastHardState), pending), true
	case "HOSTOUTPUT":
		return st.Output, true
	case "LONGHOSTOUTPUT":
		return st.LongOutput, true
	case "HOSTPERFDATA":
		return st.PerfdataRaw, true
	case "HOSTATTEMPT":
		return number(st.Attempt), true
	case "HOSTCHECKTYPE":
		return checkType(st.CheckType), true
	case "HOSTCHECKSOURCE":
		return st.CheckSource, true
	case "HOSTPERCENTCHANGE":
		return percent(st.PercentStateChange), true
	case "HOSTEXECUTIONTIME":
		return seconds(st.ExecutionTimeMs), true
	case "HOSTLATENCY":
		return seconds(st.LatencyMs), true
	case "HOSTDURATION":
		return formatNagiosDuration(ctx.since(st.LastStateChange)), true
	case "HOSTDURATIONSEC":
		return number(int(ctx.since(st.LastStateChange) / time.Second)), true
	case "HOSTDOWNTIME":
		return downtimeDepth(st.DowntimeDepth, st.InDowntime), true
	case "LASTHOSTCHECK", "HOSTLASTCHECK":
		return stamp(st.LastCheck), true
	case "LASTHOSTSTATECHANGE":
		return stamp(st.LastStateChange), true
	case "LASTHOSTUP":
		return strconv.FormatInt(st.StateTimes[domain.HostUp], 10), true
	case "LASTHOSTDOWN":
		return strconv.FormatInt(st.StateTimes[domain.HostDown], 10), true
	case "LASTHOSTUNREACHABLE":
		return strconv.FormatInt(st.StateTimes[domain.HostUnreachable], 10), true
	case "HOSTNOTIFICATIONNUMBER":
		return number(st.NotificationNumber), true
	case "HOSTNOTIFICATIONID":
		return identifier(st.NotificationID), true
	case "HOSTNOTIFICATIONENABLED":
		return yesNo(st.NotificationsEnabled), true
	case "HOSTEVENTID":
		return identifier(st.EventID), true
	case "LASTHOSTEVENTID":
		return identifier(st.LastEventID), true
	case "HOSTPROBLEMID":
		return identifier(st.ProblemID), true
	case "LASTHOSTPROBLEMID":
		return identifier(st.LastProblemID), true
	case "HOSTACKAUTHOR":
		return st.AckAuthor, true
	case "HOSTACKAUTHORNAME":
		return cmp.Or(ctx.AckAuthorName, st.AckAuthor), true
	case "HOSTACKAUTHORALIAS":
		return ctx.authorAlias(ctx.AckAuthorAlias, st.AckAuthor), true
	case "HOSTACKCOMMENT":
		return st.AckComment, true
	}
	return "", false
}

func (ctx *Context) hostServices(host string) HostServices {
	if hp, ok := ctx.OnDemand.(HostServicesProvider); ok {
		return hp.HostServices(host)
	}
	return HostServices{}
}

func lookupService(upper string, ctx *Context) (string, bool) {
	s, st := ctx.Service, ctx.ServiceStatus
	if s == nil && st == nil {
		return "", false
	}
	if s == nil {
		s = &domain.Service{
			HostName: st.HostName, Description: st.Description, DisplayName: st.DisplayName, ServiceGroups: st.ServiceGroups,
			CheckCommand: st.CheckCommand, MaxCheckAttempts: st.MaxAttempts,
			Notes: st.Notes, NotesURL: st.NotesURL, ActionURL: st.ActionURL,
		}
	}
	switch upper {
	case "SERVICEDESC":
		return s.Description, true
	case "SERVICEDISPLAYNAME":
		return cmp.Or(s.DisplayName, s.Description), true
	case "SERVICEGROUPNAMES":
		return strings.Join(s.ServiceGroups, ","), true
	case "SERVICEISVOLATILE":
		return flag(s.IsVolatile), true
	case "SERVICEIMPORTANCE", "SERVICEVALUE":
		return number(s.Importance), true
	case "SERVICEINFOURL":
		return ctx.websiteURL() + "/cgi-bin/extinfo.cgi?type=2&host=" + encodeURL(s.HostName) + "&service=" + encodeURL(s.Description), true
	case "SERVICENOTIFICATIONPERIOD":
		return s.NotificationPeriod, true
	case "SERVICENOTES":
		return ctx.note(s.Notes)
	case "SERVICENOTESURL":
		return ctx.noteURL(s.NotesURL)
	case "SERVICEACTIONURL":
		return ctx.noteURL(s.ActionURL)
	case "SERVICECHECKCOMMAND":
		if s.CheckCommand != "" || st == nil {
			return s.CheckCommand, true
		}
		return st.CheckCommand, true
	case "MAXSERVICEATTEMPTS":
		if s.MaxCheckAttempts > 0 || st == nil {
			return number(s.MaxCheckAttempts), true
		}
		return number(st.MaxAttempts), true
	}
	if st == nil {
		return "", false
	}
	const pending = int(domain.ServicePending)
	switch upper {
	case "SERVICESTATE":
		return st.State.String(), true
	case "SERVICESTATEID":
		return stateID(int(st.State), pending), true
	case "SERVICESTATETYPE":
		return stateType(st.StateType, int(st.State) == pending), true
	case "LASTSERVICESTATE":
		return st.LastState.String(), true
	case "LASTSERVICESTATEID":
		return stateID(int(st.LastState), pending), true
	case "LASTSERVICEHARDSTATE":
		return st.LastHardState.String(), true
	case "LASTSERVICEHARDSTATEID":
		return stateID(int(st.LastHardState), pending), true
	case "SERVICEOUTPUT":
		return st.Output, true
	case "LONGSERVICEOUTPUT":
		return st.LongOutput, true
	case "SERVICEPERFDATA":
		return st.PerfdataRaw, true
	case "SERVICEATTEMPT":
		return number(st.Attempt), true
	case "SERVICECHECKTYPE":
		return checkType(st.CheckType), true
	case "SERVICECHECKSOURCE":
		return st.CheckSource, true
	case "SERVICEPERCENTCHANGE":
		return percent(st.PercentStateChange), true
	case "SERVICEEXECUTIONTIME":
		return seconds(st.ExecutionTimeMs), true
	case "SERVICELATENCY":
		return seconds(st.LatencyMs), true
	case "SERVICEDURATION":
		return formatNagiosDuration(ctx.since(st.LastStateChange)), true
	case "SERVICEDURATIONSEC":
		return number(int(ctx.since(st.LastStateChange) / time.Second)), true
	case "SERVICEDOWNTIME":
		return downtimeDepth(st.DowntimeDepth, st.InDowntime), true
	case "LASTSERVICECHECK", "SERVICELASTCHECK":
		return stamp(st.LastCheck), true
	case "LASTSERVICESTATECHANGE":
		return stamp(st.LastStateChange), true
	case "LASTSERVICEOK":
		return strconv.FormatInt(st.StateTimes[domain.ServiceOK], 10), true
	case "LASTSERVICEWARNING":
		return strconv.FormatInt(st.StateTimes[domain.ServiceWarning], 10), true
	case "LASTSERVICECRITICAL":
		return strconv.FormatInt(st.StateTimes[domain.ServiceCritical], 10), true
	case "LASTSERVICEUNKNOWN":
		return strconv.FormatInt(st.StateTimes[domain.ServiceUnknown], 10), true
	case "SERVICENOTIFICATIONNUMBER":
		return number(st.NotificationNumber), true
	case "SERVICENOTIFICATIONID":
		return identifier(st.NotificationID), true
	case "SERVICENOTIFICATIONENABLED":
		return yesNo(st.NotificationsEnabled), true
	case "SERVICEEVENTID":
		return identifier(st.EventID), true
	case "LASTSERVICEEVENTID":
		return identifier(st.LastEventID), true
	case "SERVICEPROBLEMID":
		return identifier(st.ProblemID), true
	case "LASTSERVICEPROBLEMID":
		return identifier(st.LastProblemID), true
	case "SERVICEACKAUTHOR":
		return st.AckAuthor, true
	case "SERVICEACKAUTHORNAME":
		return cmp.Or(ctx.AckAuthorName, st.AckAuthor), true
	case "SERVICEACKAUTHORALIAS":
		return ctx.authorAlias(ctx.AckAuthorAlias, st.AckAuthor), true
	case "SERVICEACKCOMMENT":
		return st.AckComment, true
	}
	return "", false
}

// first returns the first name of a list, "" when there is none.
func first(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

func lookupHostGroup(upper string, ctx *Context) (string, bool) {
	hg := ctx.HostGroup
	if hg == nil {
		var name string
		switch {
		case ctx.Host != nil:
			name = first(ctx.Host.HostGroups)
		case ctx.HostStatus != nil:
			name = first(ctx.HostStatus.HostGroups)
		default:
			return "", false
		}
		if upper == "HOSTGROUPNAME" {
			return name, true
		}
		if hg = ctx.hostGroup(name); hg == nil {
			return "", false
		}
	}
	switch upper {
	case "HOSTGROUPNAME":
		return hg.Name, true
	case "HOSTGROUPALIAS":
		return hg.Alias, true
	case "HOSTGROUPMEMBERS":
		return strings.Join(hg.Members, ","), true
	case "HOSTGROUPMEMBERADDRESSES":
		if ctx.OnDemand == nil {
			return "", false
		}
		addresses := make([]string, 0, len(hg.Members))
		for _, member := range hg.Members {
			if h, _ := ctx.OnDemand.LookupHost(member); h != nil && h.Address != "" {
				addresses = append(addresses, h.Address)
			}
		}
		return strings.Join(addresses, ","), true
	case "HOSTGROUPNOTES":
		return ctx.note(hg.Notes)
	case "HOSTGROUPNOTESURL":
		return ctx.noteURL(hg.NotesURL)
	case "HOSTGROUPACTIONURL":
		return ctx.noteURL(hg.ActionURL)
	}
	return "", false
}

func lookupServiceGroup(upper string, ctx *Context) (string, bool) {
	sg := ctx.ServiceGroup
	if sg == nil {
		var name string
		switch {
		case ctx.Service != nil:
			name = first(ctx.Service.ServiceGroups)
		case ctx.ServiceStatus != nil:
			name = first(ctx.ServiceStatus.ServiceGroups)
		default:
			return "", false
		}
		if upper == "SERVICEGROUPNAME" {
			return name, true
		}
		if sg = ctx.serviceGroup(name); sg == nil {
			return "", false
		}
	}
	switch upper {
	case "SERVICEGROUPNAME":
		return sg.Name, true
	case "SERVICEGROUPALIAS":
		return sg.Alias, true
	case "SERVICEGROUPMEMBERS":
		members := make([]string, 0, 2*len(sg.Members))
		for _, m := range sg.Members {
			members = append(members, m.HostName, m.Description)
		}
		return strings.Join(members, ","), true
	case "SERVICEGROUPNOTES":
		return ctx.note(sg.Notes)
	case "SERVICEGROUPNOTESURL":
		return ctx.noteURL(sg.NotesURL)
	case "SERVICEGROUPACTIONURL":
		return ctx.noteURL(sg.ActionURL)
	}
	return "", false
}

// contactGroupNames returns the groups of the contact of the context.
func (ctx *Context) contactGroupNames() []string {
	if len(ctx.ContactGroups) > 0 {
		return ctx.ContactGroups
	}
	if ctx.Contact == nil {
		return nil
	}
	if cl, ok := ctx.OnDemand.(ContactLookup); ok {
		if names := cl.ContactGroupsOf(ctx.Contact.Name); len(names) > 0 {
			return names
		}
	}
	return ctx.Contact.ContactGroups
}

func lookupContact(upper string, ctx *Context) (string, bool) {
	c := ctx.Contact
	if upper == "CONTACTGROUPNAMES" {
		names := ctx.contactGroupNames()
		if len(names) == 0 && ctx.ContactGroup != nil {
			return ctx.ContactGroup.Name, true
		}
		return strings.Join(names, ","), c != nil || len(names) > 0
	}
	if c == nil {
		return "", false
	}
	switch upper {
	case "CONTACTNAME":
		return c.Name, true
	case "CONTACTALIAS":
		return c.Alias, true
	case "CONTACTEMAIL":
		return c.Email, true
	case "CONTACTPAGER":
		return c.Pager, true
	case "CONTACTADDRESS1", "CONTACTADDRESS2", "CONTACTADDRESS3", "CONTACTADDRESS4", "CONTACTADDRESS5", "CONTACTADDRESS6":
		if i := int(upper[len(upper)-1] - '1'); i < len(c.Addresses) {
			return c.Addresses[i], true
		}
		return "", true
	}
	return "", false
}

func lookupContactGroup(upper string, ctx *Context) (string, bool) {
	cg := ctx.ContactGroup
	if cg == nil {
		if ctx.Contact == nil && len(ctx.ContactGroups) == 0 {
			return "", false
		}
		name := first(ctx.contactGroupNames())
		if upper == "CONTACTGROUPNAME" {
			return name, true
		}
		if cg = ctx.contactGroup(name); cg == nil {
			return "", false
		}
	}
	switch upper {
	case "CONTACTGROUPNAME":
		return cg.Name, true
	case "CONTACTGROUPALIAS":
		return cg.Alias, true
	case "CONTACTGROUPMEMBERS":
		return strings.Join(cg.Members, ","), true
	}
	return "", false
}

// lookupMisc returns the value of a macro that is not about an object.
func lookupMisc(upper string, ctx *Context) (string, bool) {
	if strings.HasPrefix(upper, "TOTAL") {
		return lookupTotal(upper, ctx)
	}
	switch upper {
	case "NOTIFICATIONTYPE":
		if ctx.NotificationType == domain.NotificationEventHandler {
			return "", true
		}
		return ctx.NotificationType, true
	case "NOTIFICATIONCOMMENT":
		return ctx.NotificationComment, true
	case "NOTIFICATIONAUTHOR":
		return ctx.NotificationAuthor, true
	case "NOTIFICATIONAUTHORNAME":
		return cmp.Or(ctx.NotificationAuthorName, ctx.NotificationAuthor), true
	case "NOTIFICATIONAUTHORALIAS":
		return ctx.authorAlias(ctx.NotificationAuthorAlias, ctx.NotificationAuthor), true
	case "NOTIFICATIONNUMBER":
		if ctx.ServiceStatus != nil {
			return number(ctx.ServiceStatus.NotificationNumber), true
		}
		if ctx.HostStatus != nil {
			return number(ctx.HostStatus.NotificationNumber), true
		}
		return "", false
	case "NOTIFICATIONISESCALATED":
		return flag(ctx.NotificationIsEscalated), true
	case "NOTIFICATIONRECIPIENTS":
		return ctx.NotificationRecipients, true
	case "PROCESSSTARTTIME":
		return stamp(&ctx.ProgramStartTime), !ctx.ProgramStartTime.IsZero()
	case "EVENTSTARTTIME":
		return stamp(&ctx.EventStartTime), !ctx.EventStartTime.IsZero()
	case "TIMET":
		return stamp(&ctx.Now), !ctx.Now.IsZero()
	case "LONGDATETIME", "SHORTDATETIME", "DATE", "TIME":
		if ctx.Now.IsZero() {
			return "", false
		}
		return formatDate(ctx, upper), true
	}
	gs := ctx.GlobalSettings
	if gs == nil {
		return "", false
	}
	switch upper {
	case "ADMINEMAIL":
		return gs.AdminEmail, true
	case "ADMINPAGER":
		return gs.AdminPager, true
	case "MAINCONFIGFILE":
		return gs.Files.MainConfig, true
	case "STATUSDATAFILE":
		return gs.Files.Status, true
	case "RETENTIONDATAFILE":
		return gs.Files.Retention, true
	case "OBJECTCACHEFILE":
		return gs.Files.ObjectCache, true
	case "TEMPFILE":
		return gs.Files.Temp, true
	case "TEMPPATH":
		return gs.Files.TempDir, true
	case "LOGFILE":
		return gs.Files.Log, true
	case "RESOURCEFILE":
		return gs.Files.Resource, true
	case "COMMANDFILE":
		return gs.Files.Command, true
	case "HOSTPERFDATAFILE":
		return gs.HostPerfdata.File, true
	case "SERVICEPERFDATAFILE":
		return gs.ServicePerfdata.File, true
	}
	return "", false
}

func lookupTotal(upper string, ctx *Context) (string, bool) {
	at := slices.IndexFunc(totals, func(t total) bool { return t.name == upper })
	if at < 0 {
		return "", false
	}
	s := ctx.summary()
	if s == nil {
		return "", false
	}
	return number(totals[at].of(s)), true
}

type total struct {
	name string
	of   func(*SummaryStats) int
}

var totals = []total{
	{"TOTALHOSTSUP", func(s *SummaryStats) int { return s.TotalHostsUp }},
	{"TOTALHOSTSDOWN", func(s *SummaryStats) int { return s.TotalHostsDown }},
	{"TOTALHOSTSUNREACHABLE", func(s *SummaryStats) int { return s.TotalHostsUnreachable }},
	{"TOTALHOSTSDOWNUNHANDLED", func(s *SummaryStats) int { return s.TotalHostsDownUnhandled }},
	{"TOTALHOSTSUNREACHABLEUNHANDLED", func(s *SummaryStats) int { return s.TotalHostsUnreachableUnhandled }},
	{"TOTALHOSTPROBLEMS", func(s *SummaryStats) int { return s.TotalHostProblems }},
	{"TOTALHOSTPROBLEMSUNHANDLED", func(s *SummaryStats) int { return s.TotalHostProblemsUnhandled }},
	{"TOTALSERVICESOK", func(s *SummaryStats) int { return s.TotalServicesOK }},
	{"TOTALSERVICESWARNING", func(s *SummaryStats) int { return s.TotalServicesWarning }},
	{"TOTALSERVICESCRITICAL", func(s *SummaryStats) int { return s.TotalServicesCritical }},
	{"TOTALSERVICESUNKNOWN", func(s *SummaryStats) int { return s.TotalServicesUnknown }},
	{"TOTALSERVICESWARNINGUNHANDLED", func(s *SummaryStats) int { return s.TotalServicesWarningUnhandled }},
	{"TOTALSERVICESCRITICALUNHANDLED", func(s *SummaryStats) int { return s.TotalServicesCriticalUnhandled }},
	{"TOTALSERVICESUNKNOWNUNHANDLED", func(s *SummaryStats) int { return s.TotalServicesUnknownUnhandled }},
	{"TOTALSERVICEPROBLEMS", func(s *SummaryStats) int { return s.TotalServiceProblems }},
	{"TOTALSERVICEPROBLEMSUNHANDLED", func(s *SummaryStats) int { return s.TotalServiceProblemsUnhandled }},
}
