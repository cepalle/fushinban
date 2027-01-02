// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

// buildCoreObjects runs Pass 1: constructs standalone core objects (realms,
// commands, timeperiods, contacts, notificationways, triggers, groups,
// satellites, modulations, discovery rules) and stages downstream blocks.
func (b *objectBuilder) buildCoreObjects(blocks []*RawBlock) {
	for _, blk := range blocks {
		switch blk.Type {
		case "realm":
			b.buildRealm(blk)
		case "command":
			b.buildCommand(blk)
		case "timeperiod":
			b.buildTimePeriod(blk)
		case "contact":
			b.buildContact(blk)
		case "notificationway":
			b.buildNotificationWay(blk)
		case "fushinban_trigger":
			b.buildTrigger(blk)
		case "fushinban_snmptrap":
			b.buildSNMPTrap(blk)
		case "contactgroup":
			b.buildContactGroup(blk)
		case "hostgroup":
			b.buildHostGroup(blk)
		case "servicegroup":
			b.buildServiceGroup(blk)
		case "arbiter", "scheduler", "poller", "reactionner", "broker", "receiver":
			b.buildSatellite(blk)
		case "checkmodulation":
			b.buildCheckModulation(blk)
		case "resultmodulation":
			b.buildResultModulation(blk)
		case "businessimpactmodulation":
			b.buildBusinessImpactModulation(blk)
		case "macromodulation":
			b.buildMacroModulation(blk)
		case "discoveryrule":
			b.buildDiscoveryRule(blk)
		case "fushinban_source":
			b.buildCollectorSource(blk)
		case "host":
			b.hostBlocks = append(b.hostBlocks, blk)
		case "service":
			b.svcBlocks = append(b.svcBlocks, blk)
		case "hostdependency":
			b.hdepBlocks = append(b.hdepBlocks, blk)
		case "servicedependency":
			b.sdepBlocks = append(b.sdepBlocks, blk)
		case "hostescalation":
			b.hescBlocks = append(b.hescBlocks, blk)
		case "serviceescalation":
			b.sescBlocks = append(b.sescBlocks, blk)
		case "escalation":
			b.escBlocks = append(b.escBlocks, blk)
		case "hostextinfo":
			b.hostExtBlocks = append(b.hostExtBlocks, blk)
		case "serviceextinfo":
			b.svcExtBlocks = append(b.svcExtBlocks, blk)
		default:
			if name, renamed := CurrentType(blk); renamed {
				b.addErr(blk.Type, blk, fmt.Sprintf("define %s is called define %s: rename it, or run migrate-config", blk.Type, name))
			} else if spec, ok := LookupObjectSpec(blk.Type); ok && spec.LegacyOnly {
				object := blk.Type
				if name := getStr(blk, blk.Type+"_name"); name != "" {
					object += ":" + name
				}
				b.addWarn(object, blk, fmt.Sprintf("legacy object type %q is ignored during compilation", blk.Type))
			} else {
				b.addErr(blk.Type, blk, fmt.Sprintf("unknown object type %q", blk.Type))
			}
		}
	}
}

func (b *objectBuilder) buildRealm(blk *RawBlock) {
	name := getStr(blk, "realm_name")
	if name == "" {
		b.addErr("realm", blk, "missing realm_name")
		return
	}
	if _, dup := b.cfg.Realms[name]; dup {
		b.addErr("realm:"+name, blk, fmt.Sprintf("duplicate realm %q", name))
		return
	}
	b.cfg.Realms[name] = domain.Realm{
		Name:         name,
		Default:      getBool(blk, "default", false, func(msg string) { b.addErr("realm:"+name, blk, msg) }),
		RealmMembers: getList(blk, "realm_members"),
	}
	b.recordLoc("realm:"+name, blk)
}

func (b *objectBuilder) buildCommand(blk *RawBlock) {
	name := getStr(blk, "command_name")
	cmdLine := getStr(blk, "command_line")
	if name == "" || cmdLine == "" {
		b.addErr("command:"+name, blk, "command requires command_name and command_line")
		return
	}
	if _, dup := b.cfg.Commands[name]; dup {
		b.addErr("command:"+name, blk, fmt.Sprintf("duplicate command %q", name))
		return
	}
	b.cfg.Commands[name] = domain.Command{Name: name, CommandLine: cmdLine}
	b.recordLoc("command:"+name, blk)
	defaults := commandDefaults{
		pollerTag: getStr(blk, "poller_tag"),
		timeout:   parseDurationSecDir(blk, "timeout", 0, func(msg string) { b.addErr("command:"+name, blk, msg) }),
	}
	if defaults != (commandDefaults{}) {
		b.commandDefaults[name] = defaults
	}
}

func (b *objectBuilder) buildTimePeriod(blk *RawBlock) {
	tp, tpWarns, err := parseTimePeriodBlock(blk)
	if err != nil {
		b.addErr("timeperiod:"+getStr(blk, "timeperiod_name"), blk, err.Error())
		return
	}
	if _, dup := b.cfg.TimePeriod[tp.Name]; dup {
		b.addErr("timeperiod:"+tp.Name, blk, fmt.Sprintf("duplicate timeperiod %q", tp.Name))
		return
	}
	for _, w := range tpWarns {
		b.addWarn("timeperiod:"+tp.Name, blk, w)
	}
	b.cfg.TimePeriod[tp.Name] = tp
	b.recordLoc("timeperiod:"+tp.Name, blk)
}

func (b *objectBuilder) buildContact(blk *RawBlock) {
	name := getStr(blk, "contact_name")
	if name == "" {
		b.addErr("contact", blk, "missing contact_name")
		return
	}
	if _, dup := b.cfg.Contacts[name]; dup {
		b.addErr("contact:"+name, blk, fmt.Sprintf("duplicate contact %q", name))
		return
	}
	contactErr := func(msg string) { b.addErr("contact:"+name, blk, msg) }
	var addrs []string
	for _, key := range []string{"address1", "address2", "address3", "address4", "address5", "address6"} {
		if v := getStr(blk, key); v != "" {
			addrs = append(addrs, v)
		}
	}
	b.cfg.Contacts[name] = domain.Contact{
		Name:                        name,
		Alias:                       defaultStr(getStr(blk, "alias"), name),
		Email:                       getStr(blk, "email"),
		Pager:                       getStr(blk, "pager"),
		Addresses:                   addrs,
		MinimumImportance:           parseIntDirAny(blk, []string{"minimum_importance", "minimum_value"}, 0, contactErr),
		CanSubmitCommands:           getBoolPtr(blk, "can_submit_commands", contactErr),
		RetainStatusInformation:     getBoolPtr(blk, "retain_status_information", contactErr),
		RetainNonStatusInformation:  getBoolPtr(blk, "retain_nonstatus_information", contactErr),
		HostNotificationPeriod:      getStr(blk, "host_notification_period"),
		ServiceNotificationPeriod:   getStr(blk, "service_notification_period"),
		HostNotificationOptions:     getList(blk, "host_notification_options"),
		ServiceNotificationOptions:  getList(blk, "service_notification_options"),
		HostNotificationCommands:    getList(blk, "host_notification_commands"),
		ServiceNotificationCommands: getList(blk, "service_notification_commands"),
		HostNotificationsEnabled:    getBool(blk, "host_notifications_enabled", true, contactErr),
		ServiceNotificationsEnabled: getBool(blk, "service_notifications_enabled", true, contactErr),
		NotificationWays:            getList(blk, "notificationways"),
		ContactGroups:               mergeUniqueLists(getList(blk, "contactgroups"), getList(blk, "contact_groups")),
		CustomVars:                  getCustomVars(blk),
		MinBusinessImpact:           domain.BusinessImpact(parseIntDirAny(blk, []string{"min_business_impact", "min_criticity"}, 0, contactErr)).Clamp(),
	}
	b.recordLoc("contact:"+name, blk)
}

func (b *objectBuilder) buildNotificationWay(blk *RawBlock) {
	name := getStr(blk, "notificationway_name")
	if name == "" {
		b.addErr("notificationway", blk, "missing notificationway_name")
		return
	}
	if _, dup := b.cfg.NotificationWays[name]; dup {
		b.addErr("notificationway:"+name, blk, fmt.Sprintf("duplicate notificationway %q", name))
		return
	}
	minBI := domain.ImpactMinimal
	if rawBI := cmp.Or(getStr(blk, "min_business_impact"), getStr(blk, "min_criticity")); rawBI != "" {
		biVal, err := strconv.Atoi(rawBI)
		if err != nil || biVal < int(domain.ImpactMinimal) || biVal > int(domain.ImpactCritical) {
			b.addErr("notificationway:"+name, blk, fmt.Sprintf("min_business_impact %q must be an integer between 0 and 5", rawBI))
			return
		}
		minBI = domain.BusinessImpact(biVal)
	}
	b.cfg.NotificationWays[name] = domain.NotificationWay{
		Name:                        name,
		Alias:                       defaultStr(getStr(blk, "alias"), name),
		HostNotificationPeriod:      getStr(blk, "host_notification_period"),
		ServiceNotificationPeriod:   getStr(blk, "service_notification_period"),
		HostNotificationOptions:     getList(blk, "host_notification_options"),
		ServiceNotificationOptions:  getList(blk, "service_notification_options"),
		HostNotificationCommands:    getList(blk, "host_notification_commands"),
		ServiceNotificationCommands: getList(blk, "service_notification_commands"),
		MinBusinessImpact:           minBI,
	}
	wayErr := func(msg string) { b.addErr("notificationway:"+name, blk, msg) }
	way := b.cfg.NotificationWays[name]
	if !getBool(blk, "host_notifications_enabled", true, wayErr) {
		way.HostNotificationOptions = []string{"n"}
	}
	if !getBool(blk, "service_notifications_enabled", true, wayErr) {
		way.ServiceNotificationOptions = []string{"n"}
	}
	b.cfg.NotificationWays[name] = way
	b.recordLoc("notificationway:"+name, blk)
}

func (b *objectBuilder) buildTrigger(blk *RawBlock) {
	name := getStr(blk, "trigger_name")
	if name == "" {
		b.addErr(typeTrigger, blk, "missing trigger_name")
		return
	}
	if _, dup := b.cfg.Triggers[name]; dup {
		b.addErr(typeTrigger+":"+name, blk, fmt.Sprintf("duplicate trigger %q", name))
		return
	}
	b.cfg.Triggers[name] = domain.Trigger{
		Name:      name,
		Condition: getStr(blk, "condition"),
		Action:    getStr(blk, "action"),
		Target:    getStr(blk, "target"),
		Value:     getStr(blk, "value"),
		Enabled:   getBool(blk, "enabled", true, func(msg string) { b.addErr(typeTrigger+":"+name, blk, msg) }),
	}
	b.recordLoc("trigger:"+name, blk)
}

func (b *objectBuilder) buildContactGroup(blk *RawBlock) {
	name := getStr(blk, "contactgroup_name")
	if name == "" {
		b.addErr("contactgroup", blk, "missing contactgroup_name")
		return
	}
	if _, dup := b.cfg.ContactGrp[name]; dup {
		b.addErr("contactgroup:"+name, blk, fmt.Sprintf("duplicate contactgroup %q", name))
		return
	}
	b.cfg.ContactGrp[name] = domain.ContactGroup{
		Name:                name,
		Alias:               defaultStr(getStr(blk, "alias"), name),
		Members:             getList(blk, "members"),
		ContactGroupMembers: getList(blk, "contactgroup_members"),
	}
	b.recordLoc("contactgroup:"+name, blk)
}

func (b *objectBuilder) buildHostGroup(blk *RawBlock) {
	name := getStr(blk, "hostgroup_name")
	if name == "" {
		b.addErr("hostgroup", blk, "missing hostgroup_name")
		return
	}
	if _, dup := b.cfg.HostGrp[name]; dup {
		b.addErr("hostgroup:"+name, blk, fmt.Sprintf("duplicate hostgroup %q", name))
		return
	}
	who := groupContacts(blk)
	b.cfg.HostGrp[name] = domain.HostGroup{
		Name:             name,
		Alias:            defaultStr(getStr(blk, "alias"), name),
		Members:          getList(blk, "members"),
		HostGroupMembers: getList(blk, "hostgroup_members"),
		Notes:            getStr(blk, "notes"),
		NotesURL:         getStr(blk, "notes_url"),
		ActionURL:        getStr(blk, "action_url"),
		Contacts:         who.contacts,
		ContactGroups:    who.groups,
	}
	if realm := getStr(blk, "realm"); realm != "" {
		b.hostGroupRealms[name] = realm
	}
	b.recordLoc("hostgroup:"+name, blk)
}

func (b *objectBuilder) buildServiceGroup(blk *RawBlock) {
	name := getStr(blk, "servicegroup_name")
	if name == "" {
		b.addErr("servicegroup", blk, "missing servicegroup_name")
		return
	}
	if _, dup := b.cfg.ServiceGrp[name]; dup {
		b.addErr("servicegroup:"+name, blk, fmt.Sprintf("duplicate servicegroup %q", name))
		return
	}
	membersRaw := getList(blk, "members")
	if len(membersRaw)%2 != 0 {
		b.addErr("servicegroup:"+name, blk, fmt.Sprintf("servicegroup members must be host,service pairs (got %d entries)", len(membersRaw)))
		return
	}
	var members []domain.ServiceKey
	for i := 0; i+1 < len(membersRaw); i += 2 {
		members = append(members, domain.ServiceKey{HostName: membersRaw[i], Description: membersRaw[i+1]})
	}
	who := groupContacts(blk)
	b.cfg.ServiceGrp[name] = domain.ServiceGroup{
		Name:                name,
		Alias:               defaultStr(getStr(blk, "alias"), name),
		Members:             members,
		ServiceGroupMembers: getList(blk, "servicegroup_members"),
		Notes:               getStr(blk, "notes"),
		NotesURL:            getStr(blk, "notes_url"),
		ActionURL:           getStr(blk, "action_url"),
		Contacts:            who.contacts,
		ContactGroups:       who.groups,
	}
	b.recordLoc("servicegroup:"+name, blk)
}

func (b *objectBuilder) buildSatellite(blk *RawBlock) {
	sat, err := parseSatelliteBlock(blk, func(msg string) { b.addErr(blk.Type, blk, msg) })
	if err != nil {
		b.addErr(blk.Type, blk, err.Error())
		return
	}
	satKey := string(sat.Role) + "\x00" + sat.Name
	if b.seenSatellites[satKey] {
		b.addErr(blk.Type+":"+sat.Name, blk, fmt.Sprintf("duplicate %s %q", sat.Role, sat.Name))
		return
	}
	b.seenSatellites[satKey] = true
	b.cfg.Satellites = append(b.cfg.Satellites, sat)
	b.recordLoc(string(sat.Role)+":"+sat.Name, blk)
	for _, d := range satelliteDirectivesWithoutEffect {
		if v := getStr(blk, d.key); v != "" && v != "0" {
			b.addWarn(blk.Type+":"+sat.Name, blk, fmt.Sprintf("%s has no effect: %s", d.key, d.why))
		}
	}
}

type directiveWithoutEffect struct{ key, why string }

// satelliteDirectivesWithoutEffect are the directives of Shinken that daemons built differently
// have no use for. Existing configurations hold them: they are accepted, but not in silence.
var satelliteDirectivesWithoutEffect = []directiveWithoutEffect{
	{"min_workers", workersOption},
	{"max_workers", workersOption},
	{"processes_by_worker", workersOption},
	{"manage_arbiters", "the Arbiter writes to the database itself"},
	{"max_check_age", "a Scheduler hands over again the checks whose result does not come"},
}

const workersOption = "there are no workers, and --max-plugins limits the external plugins that a Poller runs at once"

func (b *objectBuilder) buildCheckModulation(blk *RawBlock) {
	name := getStr(blk, "checkmodulation_name")
	if name == "" {
		b.addErr("checkmodulation", blk, "missing checkmodulation_name")
		return
	}
	if _, dup := b.cfg.CheckMods[name]; dup {
		b.addErr("checkmodulation:"+name, blk, fmt.Sprintf("duplicate checkmodulation %q", name))
		return
	}
	checkCmd := getStr(blk, "check_command")
	if checkCmd == "" {
		b.addErr("checkmodulation:"+name, blk, "missing check_command")
		return
	}
	cmErr := func(msg string) { b.addErr("checkmodulation:"+name, blk, msg) }
	b.cfg.CheckMods[name] = domain.CheckModulation{
		Name:             name,
		CheckCommand:     checkCmd,
		CheckPeriod:      getStr(blk, "check_period"),
		CheckInterval:    parseDurationDirAny(blk, []string{"fushinban_check_interval"}, 0, b.intervalUnit, cmErr),
		RetryInterval:    parseDurationDirAny(blk, []string{"fushinban_retry_interval"}, 0, b.intervalUnit, cmErr),
		MaxCheckAttempts: parseIntDir(blk, "fushinban_max_check_attempts", 0, cmErr),
	}
	b.recordLoc("checkmodulation:"+name, blk)
}

func parseExitCodeMap(raw string) (map[int]int, error) {
	parts := splitList(raw)
	if len(parts) == 0 {
		return nil, nil
	}
	out := make(map[int]int, len(parts))
	for _, p := range parts {
		var fromStr, toStr string
		var ok bool
		if fromStr, toStr, ok = strings.Cut(p, ":"); !ok {
			if fromStr, toStr, ok = strings.Cut(p, "="); !ok {
				return nil, fmt.Errorf("invalid exit code mapping %q (expected from:to or from=to)", p)
			}
		}
		fromCode, err := strconv.Atoi(strings.TrimSpace(fromStr))
		if err != nil {
			return nil, fmt.Errorf("invalid source exit code %q in %q", fromStr, p)
		}
		toCode, err := strconv.Atoi(strings.TrimSpace(toStr))
		if err != nil {
			return nil, fmt.Errorf("invalid target exit code %q in %q", toStr, p)
		}
		out[fromCode] = toCode
	}
	return out, nil
}

func (b *objectBuilder) buildResultModulation(blk *RawBlock) {
	name := getStr(blk, "resultmodulation_name")
	if name == "" {
		b.addErr("resultmodulation", blk, "missing resultmodulation_name")
		return
	}
	if _, dup := b.cfg.ResultMods[name]; dup {
		b.addErr("resultmodulation:"+name, blk, fmt.Sprintf("duplicate resultmodulation %q", name))
		return
	}
	rmErr := func(msg string) { b.addErr("resultmodulation:"+name, blk, msg) }
	rawTranslate := getStr(blk, "fushinban_exit_codes_translate")
	var translate map[int]int
	if rawTranslate != "" {
		parsed, err := parseExitCodeMap(rawTranslate)
		if err != nil {
			b.addErr("resultmodulation:"+name, blk, fmt.Sprintf("invalid fushinban_exit_codes_translate %q: %v", rawTranslate, err))
			return
		}
		translate = parsed
	}
	critIsWarn := getBool(blk, "fushinban_critical_is_warning", false, rmErr)

	rawMatch := getStr(blk, "exit_codes_match")
	var matchCodes []int
	var modCode int
	if rawMatch != "" {
		parsedMatch, err := parseIntList(rawMatch)
		if err != nil || len(parsedMatch) == 0 {
			b.addErr("resultmodulation:"+name, blk, fmt.Sprintf("invalid exit_codes_match %q: %v", rawMatch, err))
			return
		}
		rawMod := getStr(blk, "exit_code_modulation")
		if rawMod == "" {
			b.addErr("resultmodulation:"+name, blk, "missing exit_code_modulation")
			return
		}
		parsedMod, err := strconv.Atoi(rawMod)
		if err != nil {
			b.addErr("resultmodulation:"+name, blk, fmt.Sprintf("invalid exit_code_modulation %q: %v", rawMod, err))
			return
		}
		matchCodes = parsedMatch
		modCode = parsedMod
	} else if len(translate) == 0 && !critIsWarn {
		b.addErr("resultmodulation:"+name, blk, "missing exit_codes_match")
		return
	}
	b.cfg.ResultMods[name] = domain.ResultModulation{
		Name:               name,
		ExitCodesMatch:     matchCodes,
		ExitCodeModulation: modCode,
		ExitCodesTranslate: translate,
		CriticalIsWarning:  critIsWarn,
		ModulationPeriod:   getStr(blk, "modulation_period"),
	}
	b.recordLoc("resultmodulation:"+name, blk)
}

func (b *objectBuilder) buildBusinessImpactModulation(blk *RawBlock) {
	name := getStr(blk, "business_impact_modulation_name")
	if name == "" {
		b.addErr("businessimpactmodulation", blk, "missing business_impact_modulation_name")
		return
	}
	if _, dup := b.cfg.BIMods[name]; dup {
		b.addErr("businessimpactmodulation:"+name, blk, fmt.Sprintf("duplicate businessimpactmodulation %q", name))
		return
	}
	rawBI := getStr(blk, "business_impact")
	if rawBI == "" {
		b.addErr("businessimpactmodulation:"+name, blk, "missing business_impact")
		return
	}
	biVal, err := strconv.Atoi(rawBI)
	if err != nil || biVal < int(domain.ImpactMinimal) || biVal > int(domain.ImpactCritical) {
		b.addErr("businessimpactmodulation:"+name, blk, fmt.Sprintf("business_impact %q must be an integer between 0 and 5", rawBI))
		return
	}
	b.cfg.BIMods[name] = domain.BusinessImpactModulation{
		Name:             name,
		BusinessImpact:   domain.BusinessImpact(biVal),
		ModulationPeriod: getStr(blk, "modulation_period"),
	}
	b.recordLoc("businessimpactmodulation:"+name, blk)
}

func (b *objectBuilder) buildMacroModulation(blk *RawBlock) {
	name := getStr(blk, "macromodulation_name")
	if name == "" {
		b.addErr("macromodulation", blk, "missing macromodulation_name")
		return
	}
	if _, dup := b.cfg.MacroMods[name]; dup {
		b.addErr("macromodulation:"+name, blk, fmt.Sprintf("duplicate macromodulation %q", name))
		return
	}
	macros := getCustomVars(blk)
	if macros == nil {
		macros = make(map[string]string)
	}
	b.cfg.MacroMods[name] = domain.MacroModulation{
		Name:             name,
		ModulationPeriod: getStr(blk, "modulation_period"),
		Macros:           macros,
	}
	b.recordLoc("macromodulation:"+name, blk)
}

func (b *objectBuilder) buildDiscoveryRule(blk *RawBlock) {
	name := getStr(blk, "discoveryrule_name")
	if name == "" {
		b.addErr("discoveryrule", blk, "missing discoveryrule_name")
		return
	}
	if b.seenDiscoveryRules[name] {
		b.addErr("discoveryrule:"+name, blk, fmt.Sprintf("duplicate discoveryrule %q", name))
		return
	}
	var ports []int
	portsPattern := ""
	rawPorts := getStr(blk, "fushinban_matches_ports")
	if rawPorts == "" {
		rawPorts = getStr(blk, "openports")
	}
	if rawPorts != "" {
		parsedPorts, err := parseIntList(rawPorts)
		if err != nil {
			if _, reErr := regexp.Compile(rawPorts); reErr != nil || !strings.ContainsAny(rawPorts, `^$[(|.*\`) {
				b.addErr("discoveryrule:"+name, blk, fmt.Sprintf("invalid open ports %q: %v", rawPorts, err))
				return
			}
			portsPattern = rawPorts
		}
		for _, p := range parsedPorts {
			if p < 1 || p > 65535 {
				b.addErr("discoveryrule:"+name, blk, fmt.Sprintf("port %d out of valid range 1..65535", p))
				return
			}
		}
		ports = parsedPorts
	}
	drErr := func(msg string) { b.addErr("discoveryrule:"+name, blk, msg) }
	useTemplates := getList(blk, "fushinban_use_templates")
	if len(useTemplates) == 0 {
		useTemplates = getList(blk, "+use")
	}
	b.seenDiscoveryRules[name] = true
	b.cfg.DiscoveryRules = append(b.cfg.DiscoveryRules, domain.DiscoveryRule{
		Name:          name,
		MatchesPorts:  ports,
		PortsPattern:  portsPattern,
		MatchesBanner: getStr(blk, "fushinban_matches_banner"),
		MatchesLabels: getList(blk, "fushinban_matches_labels"),
		MatchesFolder: getStr(blk, "fushinban_matches_folder"),
		HostPattern:   getStr(blk, "fushinban_host_pattern"),
		HostTemplate:  getStr(blk, "fushinban_host_template"),
		AddHostGroups: getList(blk, "fushinban_add_host_groups"),
		AddServices:   getList(blk, "fushinban_add_services"),
		Realm:         getStr(blk, "realm"),
		CreationType:  strings.ToLower(getStr(blk, "creation_type")),
		OS:            getStr(blk, "os"),
		NotOS:         getStr(blk, "!os"),
		IsUp:          getBoolPtr(blk, "isup", drErr),
		UseTemplates:  useTemplates,
	})
	b.recordLoc("discoveryrule:"+name, blk)
}

var validCollectorSourceTypes = map[string]bool{
	"vmware": true, "aws": true, "azure": true, "gcp": true,
	"ovh": true, "scaleway": true, "kubernetes": true,
	"csv": true, "http_json": true, "network": true, "ldap": true,
}

func (b *objectBuilder) buildCollectorSource(blk *RawBlock) {
	name := getStr(blk, "source_name")
	if name == "" {
		name = getStr(blk, "name")
	}
	if name == "" {
		b.addErr(typeSource, blk, "missing source_name")
		return
	}
	if b.seenCollectorSources[name] {
		b.addErr(typeSource+":"+name, blk, fmt.Sprintf("duplicate source %q", name))
		return
	}
	srcType := strings.ToLower(strings.TrimSpace(getStr(blk, "source_type")))
	if !validCollectorSourceTypes[srcType] {
		b.addErr(typeSource+":"+name, blk, fmt.Sprintf("unsupported source_type %q (supported: vmware, aws, azure, gcp, ovh, scaleway, kubernetes, csv, http_json, network, ldap)", srcType))
		return
	}
	addr := strings.TrimSpace(getStr(blk, "address"))
	if addr == "" {
		b.addErr(typeSource+":"+name, blk, "missing address for collector source")
		return
	}
	interval := time.Hour
	if rawInt := strings.TrimSpace(getStr(blk, "interval")); rawInt != "" {
		d, err := time.ParseDuration(rawInt)
		if err != nil || d < time.Minute {
			b.addErr(typeSource+":"+name, blk, fmt.Sprintf("invalid interval %q (must be a Go duration >= 1m, e.g. 15m, 1h)", rawInt))
			return
		}
		interval = d
	}
	enabled := true
	if rawEn := strings.TrimSpace(getStr(blk, "enabled")); rawEn != "" {
		if v := strings.ToLower(rawEn); v == "0" || v == "false" || v == "no" {
			enabled = false
		}
	}
	outputFile := strings.TrimSpace(getStr(blk, "output_file"))
	if outputFile == "" {
		outputFile = "sources/" + name + ".cfg"
	}
	opts := make(map[string]string)
	for _, optKey := range []string{"folder", "base_dn", "filter", "namespace", "community", "ports", "region", "project", "subscription", "insecure"} {
		if v := strings.TrimSpace(getStr(blk, optKey)); v != "" {
			opts[optKey] = v
		}
	}
	for k, d := range blk.Directives {
		if strings.HasPrefix(k, "_") && strings.TrimSpace(d.Value) != "" {
			opts[k] = strings.TrimSpace(d.Value)
		}
	}
	b.seenCollectorSources[name] = true
	b.cfg.CollectorSources = append(b.cfg.CollectorSources, domain.CollectorSource{
		Name:            name,
		SourceType:      srcType,
		Address:         addr,
		CredentialsEnv:  strings.TrimSpace(getStr(blk, "credentials_env")),
		CredentialsFile: strings.TrimSpace(getStr(blk, "credentials_file")),
		Interval:        interval,
		Rules:           getList(blk, "rules"),
		OutputFile:      outputFile,
		Realm:           strings.TrimSpace(getStr(blk, "realm")),
		Enabled:         enabled,
		Options:         opts,
	})
	b.recordLoc(typeSource+":"+name, blk)
}

// selectDefaultRealm deterministically chooses the default realm, creating "All"
// if none is marked default=1, and reporting an error when multiple realms claim default=1.
func (b *objectBuilder) selectDefaultRealm() {
	realmNames := make([]string, 0, len(b.cfg.Realms))
	for rn := range b.cfg.Realms {
		realmNames = append(realmNames, rn)
	}
	sort.Strings(realmNames)
	var defaultRealms []string
	for _, rn := range realmNames {
		if b.cfg.Realms[rn].Default {
			defaultRealms = append(defaultRealms, rn)
		}
	}
	defaultRealm := "All"
	switch len(defaultRealms) {
	case 0:
		if _, ok := b.cfg.Realms[defaultRealm]; !ok {
			b.cfg.Realms[defaultRealm] = domain.Realm{Name: defaultRealm, Default: true}
		}
	case 1:
		defaultRealm = defaultRealms[0]
	default:
		defaultRealm = defaultRealms[0]
		b.issues = append(b.issues, ValidationIssue{
			Severity: "error",
			Object:   "realms",
			Message:  fmt.Sprintf("multiple realms marked default=1: %s", strings.Join(defaultRealms, ", ")),
		})
	}
	b.cfg.DefaultRealm = defaultRealm
}

// buildHosts runs Pass 2: constructs hosts, expands HostGroup and ContactGroup
// memberships bidirectionally in deterministic order, and resolves inherited host realms.
func (b *objectBuilder) buildHosts() {
	if _, ok := b.cfg.TimePeriod["24x7"]; ok {
		b.defaultTP = "24x7"
	}

	// Pre-populate O(1) dedupe sets for HostGroup/Host.HostGroups to avoid O(H^2) rebuilds.
	hgMemberSets := make(map[string]map[string]struct{}, len(b.cfg.HostGrp)+8)
	for hgName, g := range b.cfg.HostGrp {
		set := make(map[string]struct{}, len(g.Members)+8)
		for _, m := range g.Members {
			set[m] = struct{}{}
		}
		hgMemberSets[hgName] = set
	}
	hostGroupSets := make(map[string]map[string]struct{}, len(b.hostBlocks))

	for _, blk := range b.hostBlocks {
		b.buildHost(blk, hgMemberSets, hostGroupSets)
	}

	b.expandAllHostsMembers()
	b.expandNestedHostGroups()
	b.linkHostGroupMembers(hostGroupSets)
	b.applyHostGroupRealms()
	b.applyHostGroupContacts()
	b.linkContactGroupMembers()
	b.expandNestedContactGroups()

	// Inherit host realms from parents in O(H + E) via deterministic multi-source BFS.
	resolveHostRealms(b.cfg)
}

// expandAllHostsMembers replaces "*" by every host in the members of host groups.
func (b *objectBuilder) expandAllHostsMembers() {
	for name, hg := range b.cfg.HostGrp {
		if slices.Contains(hg.Members, "*") {
			hg.Members = slices.Sorted(maps.Keys(b.cfg.Hosts))
			b.cfg.HostGrp[name] = hg
		}
	}
}

// applyHostGroupRealms gives the realm of a host group to its members that have none. The first
// group in alphabetical order wins.
func (b *objectBuilder) applyHostGroupRealms() {
	for _, group := range slices.Sorted(maps.Keys(b.hostGroupRealms)) {
		for _, name := range b.cfg.HostGrp[group].Members {
			if h, ok := b.cfg.Hosts[name]; ok && h.Realm == "" {
				h.Realm = b.hostGroupRealms[group]
				b.cfg.Hosts[name] = h
			}
		}
	}
}

func (b *objectBuilder) buildHost(
	blk *RawBlock,
	hgMemberSets map[string]map[string]struct{},
	hostGroupSets map[string]map[string]struct{},
) {
	name := getStr(blk, "host_name")
	if name == "" {
		b.addErr("host", blk, "missing host_name")
		return
	}
	if _, dup := b.cfg.Hosts[name]; dup {
		b.addErr("host:"+name, blk, fmt.Sprintf("duplicate host %q", name))
		return
	}
	hostObj := "host:" + name
	hostErr := func(msg string) { b.addErr(hostObj, blk, msg) }
	eventHandler := getStr(blk, "event_handler")
	biVal := parseIntDirAny(blk, []string{"business_impact", "criticity"}, int(domain.ImpactMedium), hostErr)
	h := domain.Host{
		Name:                       name,
		DisplayName:                getStr(blk, "display_name"),
		Alias:                      defaultStr(getStr(blk, "alias"), name),
		Address:                    defaultStr(getStr(blk, "address"), name),
		Parents:                    getList(blk, "parents"),
		HostGroups:                 getList(blk, "hostgroups"),
		CheckCommand:               getStr(blk, "check_command"),
		CheckPeriod:                defaultStr(getStr(blk, "check_period"), b.defaultTP),
		CheckInterval:              parseDurationDirAny(blk, []string{"check_interval", "normal_check_interval"}, 60*time.Second, b.intervalUnit, hostErr),
		RetryInterval:              parseDurationDirAny(blk, []string{"retry_interval", "retry_check_interval"}, 15*time.Second, b.intervalUnit, hostErr),
		MaxCheckAttempts:           parseIntDir(blk, "max_check_attempts", 3, hostErr),
		CheckTimeout:               parseDurationSecDir(blk, "fushinban_check_timeout", 10*time.Second, hostErr),
		CheckFreshness:             getBool(blk, "check_freshness", false, hostErr),
		FreshnessThreshold:         parseDurationSecDir(blk, "freshness_threshold", 0, hostErr),
		ActiveChecksEnabled:        getBool(blk, "active_checks_enabled", true, hostErr),
		PassiveChecksEnabled:       getBool(blk, "passive_checks_enabled", true, hostErr),
		NotificationsEnabled:       getBool(blk, "notifications_enabled", true, hostErr),
		NotificationInterval:       parseDurationDirAny(blk, []string{"notification_interval"}, 30*time.Minute, b.intervalUnit, hostErr),
		NotificationPeriod:         defaultStr(getStr(blk, "notification_period"), b.defaultTP),
		NotificationOptions:        defaultSlice(getList(blk, "notification_options"), []string{"d", "u", "r"}),
		FirstNotifDelay:            parseDurationDirAny(blk, []string{"first_notification_delay"}, 0, b.intervalUnit, hostErr),
		Contacts:                   getList(blk, "contacts"),
		ContactGroups:              getList(blk, "contact_groups"),
		FlapDetectionEnabled:       getBool(blk, "flap_detection_enabled", true, hostErr),
		FlapDetectionOptions:       getList(blk, "flap_detection_options"),
		StalkingOptions:            getList(blk, "stalking_options"),
		InitialState:               strings.ToLower(getStr(blk, "initial_state")),
		LowFlapThreshold:           parseFloatDir(blk, "low_flap_threshold", b.flap.hostLow, hostErr),
		HighFlapThreshold:          parseFloatDir(blk, "high_flap_threshold", b.flap.hostHigh, hostErr),
		BusinessImpact:             domain.BusinessImpact(biVal).Clamp(),
		Importance:                 parseIntDirAny(blk, []string{"importance", "hourly_value"}, 0, hostErr),
		SLATarget:                  parseFloatDir(blk, "fushinban_sla_target", 0, hostErr),
		SLAWarningMargin:           parseFloatDir(blk, "fushinban_sla_warning_margin", 0, hostErr),
		SLAWindow:                  strings.TrimSpace(getStr(blk, "fushinban_sla_window")),
		SLAPeriod:                  strings.TrimSpace(getStr(blk, "fushinban_sla_period")),
		SLABurnRateAlert:           getBool(blk, "fushinban_sla_burn_rate_alert", false, hostErr),
		Realm:                      getStr(blk, "realm"),
		EventHandler:               eventHandler,
		EventHandlerEnabled:        getBool(blk, "event_handler_enabled", eventHandler != "", hostErr),
		CheckModulations:           getList(blk, "checkmodulations"),
		ResultModulations:          getList(blk, "resultmodulations"),
		BIModulations:              getList(blk, "business_impact_modulations"),
		MacroModulations:           getList(blk, "macromodulations"),
		Triggers:                   getList(blk, "fushinban_triggers"),
		Notes:                      getStr(blk, "notes"),
		NotesURL:                   getStr(blk, "notes_url"),
		ActionURL:                  getStr(blk, "action_url"),
		IconImage:                  getStr(blk, "icon_image"),
		IconImageAlt:               getStr(blk, "icon_image_alt"),
		StatusMapImage:             getStr(blk, "statusmap_image"),
		Coords2D:                   getStr(blk, "2d_coords"),
		Coords3D:                   getStr(blk, "3d_coords"),
		VRMLImage:                  getStr(blk, "vrml_image"),
		PollerTag:                  getStr(blk, "poller_tag"),
		ReactionnerTag:             getStr(blk, "reactionner_tag"),
		ObsessOver:                 getBool(blk, "obsess_over_host", true, hostErr),
		ProcessPerformanceData:     processPerfData(blk, hostErr),
		RetainStatusInformation:    getBoolPtr(blk, "retain_status_information", hostErr),
		RetainNonStatusInformation: getBoolPtr(blk, "retain_nonstatus_information", hostErr),
		CustomVars:                 getCustomVars(blk),
		Labels:                     getList(blk, "labels"),
		ObjectOptions:              b.objectOptions(blk, []string{"d", "u"}, hostErr),
	}
	h.CheckCommand, h.BPRule = splitRuleCommand(h.CheckCommand)
	b.applyCommandDefaults(h.CheckCommand, &h.PollerTag, getStr(blk, "fushinban_check_timeout") == "", &h.CheckTimeout)
	b.cfg.Hosts[name] = h
	b.recordLoc(hostObj, blk)
	if rules := b.readServiceRules(name, blk); rules != nil {
		b.serviceRules[name] = rules
	}
	if escs := getList(blk, "escalations"); len(escs) > 0 {
		b.hostEscalations[name] = escs
	}
	b.readRuleNotificationOptions(blk, domain.ServiceKey{HostName: name})
	if len(h.HostGroups) > 0 {
		set := make(map[string]struct{}, len(h.HostGroups))
		for _, hg := range h.HostGroups {
			set[hg] = struct{}{}
		}
		hostGroupSets[name] = set
	}
	if len(blk.InheritedTemplates) > 0 {
		tplSet := make(map[string]bool, len(blk.InheritedTemplates))
		for tn := range blk.InheritedTemplates {
			tplSet[tn] = true
		}
		b.cfg.HostInheritedTemplates[name] = tplSet
	}
	for _, hg := range h.HostGroups {
		g := b.cfg.HostGrp[hg]
		if g.Name == "" {
			g.Name = hg
			g.Alias = hg
		}
		set := hgMemberSets[hg]
		if set == nil {
			set = make(map[string]struct{}, 8)
			hgMemberSets[hg] = set
		}
		if _, exists := set[h.Name]; !exists {
			set[h.Name] = struct{}{}
			g.Members = append(g.Members, h.Name)
			b.cfg.HostGrp[hg] = g
		}
	}
}

// linkHostGroupMembers expands HostGroup.Members bidirectionally onto Host.HostGroups
// in deterministic sorted HostGroup order in O(H*G) time.
func (b *objectBuilder) linkHostGroupMembers(hostGroupSets map[string]map[string]struct{}) {
	hgNames := make([]string, 0, len(b.cfg.HostGrp))
	for hgName := range b.cfg.HostGrp {
		hgNames = append(hgNames, hgName)
	}
	sort.Strings(hgNames)
	for _, hgName := range hgNames {
		hg := b.cfg.HostGrp[hgName]
		for _, member := range hg.Members {
			if h, ok := b.cfg.Hosts[member]; ok {
				set := hostGroupSets[member]
				if set == nil {
					set = make(map[string]struct{}, 4)
					hostGroupSets[member] = set
				}
				if _, exists := set[hgName]; !exists {
					set[hgName] = struct{}{}
					h.HostGroups = append(h.HostGroups, hgName)
					b.cfg.Hosts[member] = h
				}
			}
		}
	}
}

// linkContactGroupMembers expands Contact.ContactGroups bidirectionally onto
// ContactGroup.Members in deterministic sorted Contact order in O(C*CG) time.
func (b *objectBuilder) linkContactGroupMembers() {
	cgMemberSets := make(map[string]map[string]struct{}, len(b.cfg.ContactGrp)+4)
	for cgName, cg := range b.cfg.ContactGrp {
		set := make(map[string]struct{}, len(cg.Members)+4)
		for _, m := range cg.Members {
			set[m] = struct{}{}
		}
		cgMemberSets[cgName] = set
	}
	cNames := make([]string, 0, len(b.cfg.Contacts))
	for cname := range b.cfg.Contacts {
		cNames = append(cNames, cname)
	}
	sort.Strings(cNames)
	for _, cname := range cNames {
		c := b.cfg.Contacts[cname]
		for _, cgName := range c.ContactGroups {
			cg := b.cfg.ContactGrp[cgName]
			if cg.Name == "" {
				cg.Name = cgName
				cg.Alias = cgName
			}
			set := cgMemberSets[cgName]
			if set == nil {
				set = make(map[string]struct{}, 4)
				cgMemberSets[cgName] = set
			}
			if _, exists := set[cname]; !exists {
				set[cname] = struct{}{}
				cg.Members = append(cg.Members, cname)
				b.cfg.ContactGrp[cgName] = cg
			}
		}
	}
}

// expandNestedGroupMembers transitively expands nested group references using
// a cycle-safe BFS over immutable snapshots of direct members, returning
// deduplicated and sorted resolved members per group.
func expandNestedGroupMembers[M comparable](
	names []string,
	direct map[string][]M,
	children map[string][]string,
	sortFn func([]M),
) map[string][]M {
	resolved := make(map[string][]M, len(names))
	for _, name := range names {
		seenGroups := map[string]bool{name: true}
		memberSet := make(map[M]struct{}, len(direct[name]))
		for _, m := range direct[name] {
			memberSet[m] = struct{}{}
		}
		queue := append([]string(nil), children[name]...)
		for head := 0; head < len(queue); head++ {
			sub := queue[head]
			if seenGroups[sub] {
				continue
			}
			seenGroups[sub] = true
			for _, m := range direct[sub] {
				memberSet[m] = struct{}{}
			}
			queue = append(queue, children[sub]...)
		}
		if len(memberSet) == 0 {
			resolved[name] = nil
			continue
		}
		members := make([]M, 0, len(memberSet))
		for m := range memberSet {
			members = append(members, m)
		}
		sortFn(members)
		resolved[name] = members
	}
	return resolved
}

func (b *objectBuilder) expandNestedHostGroups() {
	if len(b.cfg.HostGrp) == 0 {
		return
	}
	names := make([]string, 0, len(b.cfg.HostGrp))
	direct := make(map[string][]string, len(b.cfg.HostGrp))
	children := make(map[string][]string, len(b.cfg.HostGrp))
	for name, hg := range b.cfg.HostGrp {
		names = append(names, name)
		direct[name] = hg.Members
		children[name] = hg.HostGroupMembers
	}
	resolved := expandNestedGroupMembers(names, direct, children, sort.Strings)
	for _, name := range names {
		hg := b.cfg.HostGrp[name]
		hg.Members = resolved[name]
		b.cfg.HostGrp[name] = hg
	}
}

func (b *objectBuilder) expandNestedContactGroups() {
	if len(b.cfg.ContactGrp) == 0 {
		return
	}
	names := make([]string, 0, len(b.cfg.ContactGrp))
	direct := make(map[string][]string, len(b.cfg.ContactGrp))
	children := make(map[string][]string, len(b.cfg.ContactGrp))
	for name, cg := range b.cfg.ContactGrp {
		names = append(names, name)
		direct[name] = cg.Members
		children[name] = cg.ContactGroupMembers
	}
	resolved := expandNestedGroupMembers(names, direct, children, sort.Strings)
	for _, name := range names {
		cg := b.cfg.ContactGrp[name]
		cg.Members = resolved[name]
		b.cfg.ContactGrp[name] = cg
	}
}

func (b *objectBuilder) expandNestedServiceGroups() {
	if len(b.cfg.ServiceGrp) == 0 {
		return
	}
	names := make([]string, 0, len(b.cfg.ServiceGrp))
	direct := make(map[string][]domain.ServiceKey, len(b.cfg.ServiceGrp))
	children := make(map[string][]string, len(b.cfg.ServiceGrp))
	for name, sg := range b.cfg.ServiceGrp {
		names = append(names, name)
		direct[name] = sg.Members
		children[name] = sg.ServiceGroupMembers
	}
	resolved := expandNestedGroupMembers(names, direct, children, func(ms []domain.ServiceKey) {
		sort.Slice(ms, func(i, j int) bool {
			return compareServiceKeys(ms[i], ms[j]) < 0
		})
	})
	for _, name := range names {
		sg := b.cfg.ServiceGrp[name]
		sg.Members = resolved[name]
		b.cfg.ServiceGrp[name] = sg
	}
}

// linkServiceGroupMembers tells services the groups that name them, as linkHostGroupMembers does
// for hosts.
func (b *objectBuilder) linkServiceGroupMembers() {
	for _, name := range slices.Sorted(maps.Keys(b.cfg.ServiceGrp)) {
		for _, key := range b.cfg.ServiceGrp[name].Members {
			if svc, ok := b.cfg.Services[key]; ok && !slices.Contains(svc.ServiceGroups, name) {
				svc.ServiceGroups = append(svc.ServiceGroups, name)
				b.cfg.Services[key] = svc
			}
		}
	}
}

// resolveHostRealms propagates explicit host realms down the parent graph in O(H + E)
// using a deterministic multi-source BFS.
func resolveHostRealms(cfg *CompiledConfig) {
	if len(cfg.Hosts) == 0 {
		return
	}
	names := make([]string, 0, len(cfg.Hosts))
	for name := range cfg.Hosts {
		names = append(names, name)
	}
	sort.Strings(names)

	children := make(map[string][]string, len(cfg.Hosts))
	queue := make([]string, 0, len(cfg.Hosts))
	for _, name := range names {
		h := cfg.Hosts[name]
		if h.Realm != "" {
			queue = append(queue, name)
		}
		for _, p := range h.Parents {
			if _, ok := cfg.Hosts[p]; ok {
				children[p] = append(children[p], name)
			}
		}
	}

	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		curRealm := cfg.Hosts[cur].Realm
		for _, childName := range children[cur] {
			child := cfg.Hosts[childName]
			if child.Realm != "" {
				continue
			}
			child.Realm = curRealm
			cfg.Hosts[childName] = child
			queue = append(queue, childName)
		}
	}

	for _, name := range names {
		h := cfg.Hosts[name]
		if h.Realm == "" {
			h.Realm = cfg.DefaultRealm
			cfg.Hosts[name] = h
		}
	}
}

func parseEmptyRangeDateException(key string) (domain.DateException, bool) {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return domain.DateException{}, false
	}
	exc, err := timeperiod.ParseException(trimmed, "00:00-00:00")
	if err != nil {
		return domain.DateException{}, false
	}
	exc.Ranges = nil
	exc.Raw = trimmed
	return exc, true
}

func parseTimePeriodBlock(b *RawBlock) (domain.TimePeriod, []string, error) {
	name := getStr(b, "timeperiod_name")
	if name == "" {
		return domain.TimePeriod{}, nil, fmt.Errorf("missing timeperiod_name")
	}
	tp := domain.TimePeriod{
		Name:     name,
		Alias:    defaultStr(getStr(b, "alias"), name),
		Weekdays: make(map[time.Weekday][]domain.TimeRange),
	}
	var warns []string
	for _, d := range b.Ordered {
		lk := strings.ToLower(d.Key)
		if lk == "timeperiod_name" || lk == "alias" || lk == "register" || lk == "name" || lk == "use" {
			continue
		}
		if lk == "exclude" {
			tp.Exclude = mergeUniqueLists(tp.Exclude, splitList(d.Value))
			continue
		}
		if wd, ok := timeperiod.IsWeekdayDirective(lk); ok {
			ranges, err := timeperiod.ParseRanges(d.Value)
			if err != nil {
				return domain.TimePeriod{}, nil, fmt.Errorf("%s:%d: %w", d.File, d.Line, err)
			}
			tp.Weekdays[wd] = ranges
			continue
		}
		if strings.TrimSpace(d.Value) == "" {
			if exc, ok := parseEmptyRangeDateException(d.Key); ok {
				tp.Exceptions = append(tp.Exceptions, exc)
				continue
			}
		}
		exc, err := timeperiod.ParseException(d.Key, d.Value)
		if err != nil {
			warns = append(warns, fmt.Sprintf("skipped legacy timeperiod exception %q (%v)", d.Key+" "+d.Value, err))
			continue
		}
		tp.Exceptions = append(tp.Exceptions, exc)
	}
	return tp, warns, nil
}

func parseSatelliteBlock(b *RawBlock, onErr func(msg string)) (domain.SatelliteConfig, error) {
	name := getStr(b, b.Type+"_name")
	if name == "" {
		return domain.SatelliteConfig{}, fmt.Errorf("missing %s_name", b.Type)
	}
	defaultPort := 7770
	switch domain.DaemonRole(b.Type) {
	case domain.RoleScheduler:
		defaultPort = 7768
	case domain.RolePoller:
		defaultPort = 7771
	case domain.RoleReactionner:
		defaultPort = 7769
	case domain.RoleBroker:
		defaultPort = 7772
	case domain.RoleReceiver:
		defaultPort = 7773
	default:
	}
	port := defaultPort
	if rawPort := getStr(b, "port"); rawPort != "" {
		n, err := strconv.Atoi(rawPort)
		if err != nil || n < 1 || n > 65535 {
			return domain.SatelliteConfig{}, fmt.Errorf("invalid port %q (must be 1..65535)", rawPort)
		}
		port = n
	}
	return domain.SatelliteConfig{
		Name:            name,
		Role:            domain.DaemonRole(b.Type),
		Address:         defaultStr(getStr(b, "address"), "127.0.0.1"),
		Port:            port,
		Realm:           defaultStr(getStr(b, "realm"), "All"),
		Spare:           getBool(b, "spare", false, onErr),
		Passive:         getBool(b, "passive", false, onErr),
		Modules:         getList(b, "modules"),
		ManageSubRealms: getBool(b, "manage_sub_realms", false, onErr),
		DataTimeout:     parseDurationSecDir(b, "data_timeout", 0, onErr),
		PollerTags:      getList(b, "poller_tags"),
		ReactionnerTags: getList(b, "reactionner_tags"),
	}, nil
}
