// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/timeperiod"
)

func init() {
	additiveKeys["notificationways"] = true
	additiveKeys["triggers"] = true
}

// ValidationIssue describes a configuration error or warning with source metadata.
type ValidationIssue struct {
	Severity string `json:"severity"` // "error" | "warning"
	Object   string `json:"object"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

// ValidationResult summarizes config compilation and validation.
type ValidationResult struct {
	Valid    bool              `json:"valid"`
	Errors   []ValidationIssue `json:"errors"`
	Warnings []ValidationIssue `json:"warnings"`
	Counts   map[string]int    `json:"counts"`
	Hash     string            `json:"hash,omitempty"`
}

func buildObjects(raw *RawConfig, blocks []*RawBlock) (*CompiledConfig, []ValidationIssue) {
	cfg := &CompiledConfig{
		Source:           raw.Source,
		UserMacros:       copyMap(raw.UserMacros),
		Commands:         make(map[string]domain.Command),
		Contacts:         make(map[string]domain.Contact),
		NotificationWays: make(map[string]domain.NotificationWay),
		ContactGrp:       make(map[string]domain.ContactGroup),
		HostGrp:          make(map[string]domain.HostGroup),
		ServiceGrp:       make(map[string]domain.ServiceGroup),
		TimePeriod:       make(map[string]domain.TimePeriod),
		Realms:           make(map[string]domain.Realm),
		Hosts:            make(map[string]domain.Host),
		Services:         make(map[domain.ServiceKey]domain.Service),
		CheckMods:        make(map[string]domain.CheckModulation),
		ResultMods:       make(map[string]domain.ResultModulation),
		BIMods:           make(map[string]domain.BusinessImpactModulation),
		MacroMods:        make(map[string]domain.MacroModulation),
		Triggers:         make(map[string]domain.Trigger),
		HostTemplates:    make(map[string]bool),
	}
	var issues []ValidationIssue

	// Record all declared host template names from raw blocks before template stripping.
	for _, b := range raw.Blocks {
		if b.Type == "host" {
			if tname := getStr(b, "name"); tname != "" {
				cfg.HostTemplates[tname] = true
			}
		}
	}

	addErr := func(obj string, b *RawBlock, msg string) {
		issues = append(issues, ValidationIssue{
			Severity: "error", Object: obj, File: b.File, Line: b.Line, Message: msg,
		})
	}

	// Pass 1: Realms, Commands, TimePeriods, Contacts, NotificationWays, Groups, Satellites, Modulations, Triggers, DiscoveryRules.
	seenDiscoveryRules := make(map[string]bool)
	var hostBlocks, svcBlocks, hdepBlocks, sdepBlocks, hescBlocks, sescBlocks, hostExtBlocks, svcExtBlocks []*RawBlock
	for _, b := range blocks {
		switch b.Type {
		case "realm":
			name := getStr(b, "realm_name")
			if name == "" {
				addErr("realm", b, "missing realm_name")
				continue
			}
			cfg.Realms[name] = domain.Realm{
				Name:         name,
				Default:      getBool(b, "default", false),
				RealmMembers: getList(b, "realm_members"),
			}

		case "command":
			name := getStr(b, "command_name")
			cmdLine := getStr(b, "command_line")
			if name == "" || cmdLine == "" {
				addErr("command:"+name, b, "command requires command_name and command_line")
				continue
			}
			cfg.Commands[name] = domain.Command{Name: name, CommandLine: cmdLine}

		case "timeperiod":
			tp, err := parseTimePeriodBlock(b)
			if err != nil {
				addErr("timeperiod:"+getStr(b, "timeperiod_name"), b, err.Error())
				continue
			}
			cfg.TimePeriod[tp.Name] = tp

		case "contact":
			name := getStr(b, "contact_name")
			if name == "" {
				addErr("contact", b, "missing contact_name")
				continue
			}
			cfg.Contacts[name] = domain.Contact{
				Name:                        name,
				Alias:                       defaultStr(getStr(b, "alias"), name),
				Email:                       getStr(b, "email"),
				HostNotificationPeriod:      getStr(b, "host_notification_period"),
				ServiceNotificationPeriod:   getStr(b, "service_notification_period"),
				HostNotificationOptions:     getList(b, "host_notification_options"),
				ServiceNotificationOptions:  getList(b, "service_notification_options"),
				HostNotificationCommands:    getList(b, "host_notification_commands"),
				ServiceNotificationCommands: getList(b, "service_notification_commands"),
				HostNotificationsEnabled:    getBool(b, "host_notifications_enabled", true),
				ServiceNotificationsEnabled: getBool(b, "service_notifications_enabled", true),
				NotificationWays:            getList(b, "notificationways"),
				ContactGroups:               getList(b, "contactgroups"),
				CustomVars:                  getCustomVars(b),
			}

		case "notificationway":
			name := getStr(b, "notificationway_name")
			if name == "" {
				addErr("notificationway", b, "missing notificationway_name")
				continue
			}
			if _, dup := cfg.NotificationWays[name]; dup {
				addErr("notificationway:"+name, b, fmt.Sprintf("duplicate notificationway %q", name))
				continue
			}
			minBI := domain.ImpactMinimal
			if rawBI := getStr(b, "min_business_impact"); rawBI != "" {
				biVal, err := strconv.Atoi(rawBI)
				if err != nil || biVal < int(domain.ImpactMinimal) || biVal > int(domain.ImpactCritical) {
					addErr("notificationway:"+name, b, fmt.Sprintf("min_business_impact %q must be an integer between 0 and 5", rawBI))
					continue
				}
				minBI = domain.BusinessImpact(biVal)
			}
			cfg.NotificationWays[name] = domain.NotificationWay{
				Name:                        name,
				Alias:                       defaultStr(getStr(b, "alias"), name),
				HostNotificationPeriod:      getStr(b, "host_notification_period"),
				ServiceNotificationPeriod:   getStr(b, "service_notification_period"),
				HostNotificationOptions:     getList(b, "host_notification_options"),
				ServiceNotificationOptions:  getList(b, "service_notification_options"),
				HostNotificationCommands:    getList(b, "host_notification_commands"),
				ServiceNotificationCommands: getList(b, "service_notification_commands"),
				MinBusinessImpact:           minBI,
			}

		case "trigger":
			name := getStr(b, "trigger_name")
			if name == "" {
				addErr("trigger", b, "missing trigger_name")
				continue
			}
			if _, dup := cfg.Triggers[name]; dup {
				addErr("trigger:"+name, b, fmt.Sprintf("duplicate trigger %q", name))
				continue
			}
			cfg.Triggers[name] = domain.Trigger{
				Name:      name,
				Condition: getStr(b, "condition"),
				Action:    getStr(b, "action"),
				Target:    getStr(b, "target"),
				Value:     getStr(b, "value"),
				Enabled:   getBool(b, "enabled", true),
			}

		case "contactgroup":
			name := getStr(b, "contactgroup_name")
			if name == "" {
				addErr("contactgroup", b, "missing contactgroup_name")
				continue
			}
			cfg.ContactGrp[name] = domain.ContactGroup{
				Name:    name,
				Alias:   defaultStr(getStr(b, "alias"), name),
				Members: getList(b, "members"),
			}

		case "hostgroup":
			name := getStr(b, "hostgroup_name")
			if name == "" {
				addErr("hostgroup", b, "missing hostgroup_name")
				continue
			}
			cfg.HostGrp[name] = domain.HostGroup{
				Name:    name,
				Alias:   defaultStr(getStr(b, "alias"), name),
				Members: getList(b, "members"),
			}

		case "servicegroup":
			name := getStr(b, "servicegroup_name")
			if name == "" {
				addErr("servicegroup", b, "missing servicegroup_name")
				continue
			}
			membersRaw := getList(b, "members")
			var members []domain.ServiceKey
			for i := 0; i+1 < len(membersRaw); i += 2 {
				members = append(members, domain.ServiceKey{HostName: membersRaw[i], Description: membersRaw[i+1]})
			}
			cfg.ServiceGrp[name] = domain.ServiceGroup{
				Name:    name,
				Alias:   defaultStr(getStr(b, "alias"), name),
				Members: members,
			}

		case "arbiter", "scheduler", "poller", "reactionner", "broker", "receiver":
			sat, err := parseSatelliteBlock(b)
			if err != nil {
				addErr(b.Type, b, err.Error())
				continue
			}
			cfg.Satellites = append(cfg.Satellites, sat)

		case "checkmodulation":
			name := getStr(b, "checkmodulation_name")
			if name == "" {
				addErr("checkmodulation", b, "missing checkmodulation_name")
				continue
			}
			if _, dup := cfg.CheckMods[name]; dup {
				addErr("checkmodulation:"+name, b, fmt.Sprintf("duplicate checkmodulation %q", name))
				continue
			}
			checkCmd := getStr(b, "check_command")
			if checkCmd == "" {
				addErr("checkmodulation:"+name, b, "missing check_command")
				continue
			}
			cfg.CheckMods[name] = domain.CheckModulation{
				Name:         name,
				CheckCommand: checkCmd,
				CheckPeriod:  getStr(b, "check_period"),
			}

		case "resultmodulation":
			name := getStr(b, "resultmodulation_name")
			if name == "" {
				addErr("resultmodulation", b, "missing resultmodulation_name")
				continue
			}
			if _, dup := cfg.ResultMods[name]; dup {
				addErr("resultmodulation:"+name, b, fmt.Sprintf("duplicate resultmodulation %q", name))
				continue
			}
			rawMatch := getStr(b, "exit_codes_match")
			if rawMatch == "" {
				addErr("resultmodulation:"+name, b, "missing exit_codes_match")
				continue
			}
			matchCodes, err := parseIntList(rawMatch)
			if err != nil || len(matchCodes) == 0 {
				addErr("resultmodulation:"+name, b, fmt.Sprintf("invalid exit_codes_match %q: %v", rawMatch, err))
				continue
			}
			rawMod := getStr(b, "exit_code_modulation")
			if rawMod == "" {
				addErr("resultmodulation:"+name, b, "missing exit_code_modulation")
				continue
			}
			modCode, err := strconv.Atoi(rawMod)
			if err != nil {
				addErr("resultmodulation:"+name, b, fmt.Sprintf("invalid exit_code_modulation %q: %v", rawMod, err))
				continue
			}
			cfg.ResultMods[name] = domain.ResultModulation{
				Name:               name,
				ExitCodesMatch:     matchCodes,
				ExitCodeModulation: modCode,
				ModulationPeriod:   getStr(b, "modulation_period"),
			}

		case "businessimpactmodulation":
			name := getStr(b, "businessimpactmodulation_name")
			if name == "" {
				addErr("businessimpactmodulation", b, "missing businessimpactmodulation_name")
				continue
			}
			if _, dup := cfg.BIMods[name]; dup {
				addErr("businessimpactmodulation:"+name, b, fmt.Sprintf("duplicate businessimpactmodulation %q", name))
				continue
			}
			rawBI := getStr(b, "business_impact")
			if rawBI == "" {
				addErr("businessimpactmodulation:"+name, b, "missing business_impact")
				continue
			}
			biVal, err := strconv.Atoi(rawBI)
			if err != nil || biVal < int(domain.ImpactMinimal) || biVal > int(domain.ImpactCritical) {
				addErr("businessimpactmodulation:"+name, b, fmt.Sprintf("business_impact %q must be an integer between 0 and 5", rawBI))
				continue
			}
			cfg.BIMods[name] = domain.BusinessImpactModulation{
				Name:             name,
				BusinessImpact:   domain.BusinessImpact(biVal),
				ModulationPeriod: getStr(b, "modulation_period"),
			}

		case "macromodulation":
			name := getStr(b, "macromodulation_name")
			if name == "" {
				addErr("macromodulation", b, "missing macromodulation_name")
				continue
			}
			if _, dup := cfg.MacroMods[name]; dup {
				addErr("macromodulation:"+name, b, fmt.Sprintf("duplicate macromodulation %q", name))
				continue
			}
			macros := getCustomVars(b)
			if macros == nil {
				macros = make(map[string]string)
			}
			cfg.MacroMods[name] = domain.MacroModulation{
				Name:             name,
				ModulationPeriod: getStr(b, "modulation_period"),
				Macros:           macros,
			}

		case "discoveryrule":
			name := getStr(b, "discoveryrule_name")
			if name == "" {
				addErr("discoveryrule", b, "missing discoveryrule_name")
				continue
			}
			if seenDiscoveryRules[name] {
				addErr("discoveryrule:"+name, b, fmt.Sprintf("duplicate discoveryrule %q", name))
				continue
			}
			var ports []int
			if rawPorts := getStr(b, "matches_ports"); rawPorts != "" {
				parsedPorts, err := parseIntList(rawPorts)
				if err != nil {
					addErr("discoveryrule:"+name, b, fmt.Sprintf("invalid matches_ports %q: %v", rawPorts, err))
					continue
				}
				invalidPort := false
				for _, p := range parsedPorts {
					if p < 1 || p > 65535 {
						addErr("discoveryrule:"+name, b, fmt.Sprintf("port %d out of valid range 1..65535", p))
						invalidPort = true
						break
					}
				}
				if invalidPort {
					continue
				}
				ports = parsedPorts
			}
			seenDiscoveryRules[name] = true
			cfg.DiscoveryRules = append(cfg.DiscoveryRules, domain.DiscoveryRule{
				Name:          name,
				MatchesPorts:  ports,
				MatchesBanner: getStr(b, "matches_banner"),
				HostTemplate:  getStr(b, "host_template"),
				AddHostGroups: getList(b, "add_host_groups"),
				AddServices:   getList(b, "add_services"),
				Realm:         getStr(b, "realm"),
			})

		case "host":
			hostBlocks = append(hostBlocks, b)
		case "service":
			svcBlocks = append(svcBlocks, b)
		case "hostdependency":
			hdepBlocks = append(hdepBlocks, b)
		case "servicedependency":
			sdepBlocks = append(sdepBlocks, b)
		case "hostescalation":
			hescBlocks = append(hescBlocks, b)
		case "serviceescalation":
			sescBlocks = append(sescBlocks, b)
		case "hostextinfo":
			hostExtBlocks = append(hostExtBlocks, b)
		case "serviceextinfo":
			svcExtBlocks = append(svcExtBlocks, b)
		}
	}

	// Ensure default realm exists.
	defaultRealm := "All"
	for _, r := range cfg.Realms {
		if r.Default {
			defaultRealm = r.Name
			break
		}
	}
	if _, ok := cfg.Realms[defaultRealm]; !ok {
		cfg.Realms[defaultRealm] = domain.Realm{Name: defaultRealm, Default: true}
	}
	cfg.DefaultRealm = defaultRealm

	// Pass 2: Hosts.
	for _, b := range hostBlocks {
		name := getStr(b, "host_name")
		if name == "" {
			addErr("host", b, "missing host_name")
			continue
		}
		if _, dup := cfg.Hosts[name]; dup {
			addErr("host:"+name, b, fmt.Sprintf("duplicate host %q", name))
			continue
		}
		eventHandler := getStr(b, "event_handler")
		h := domain.Host{
			Name:                 name,
			Alias:                defaultStr(getStr(b, "alias"), name),
			Address:              defaultStr(getStr(b, "address"), name),
			Parents:              getList(b, "parents"),
			HostGroups:           getList(b, "hostgroups"),
			CheckCommand:         getStr(b, "check_command"),
			CheckPeriod:          defaultStr(getStr(b, "check_period"), "24x7"),
			CheckInterval:        getDurationSeconds(b, "check_interval", 60*time.Second),
			RetryInterval:        getDurationSeconds(b, "retry_interval", 15*time.Second),
			MaxCheckAttempts:     getInt(b, "max_check_attempts", 3),
			CheckTimeout:         getDurationSeconds(b, "check_timeout", 10*time.Second),
			ActiveChecksEnabled:  getBool(b, "active_checks_enabled", true),
			PassiveChecksEnabled: getBool(b, "passive_checks_enabled", true),
			NotificationsEnabled: getBool(b, "notifications_enabled", true),
			NotificationInterval: getDurationSeconds(b, "notification_interval", 30*time.Minute),
			NotificationPeriod:   defaultStr(getStr(b, "notification_period"), "24x7"),
			NotificationOptions:  defaultSlice(getList(b, "notification_options"), []string{"d", "u", "r"}),
			FirstNotifDelay:      getDurationSeconds(b, "first_notification_delay", 0),
			Contacts:             getList(b, "contacts"),
			ContactGroups:        getList(b, "contact_groups"),
			FlapDetectionEnabled: getBool(b, "flap_detection_enabled", true),
			LowFlapThreshold:     getFloat(b, "low_flap_threshold", 5),
			HighFlapThreshold:    getFloat(b, "high_flap_threshold", 20),
			BusinessImpact:       domain.BusinessImpact(getInt(b, "business_impact", int(domain.ImpactMedium))).Clamp(),
			Realm:                getStr(b, "realm"),
			EventHandler:         eventHandler,
			EventHandlerEnabled:  getBool(b, "event_handler_enabled", eventHandler != ""),
			CheckModulations:     getList(b, "check_modulations"),
			ResultModulations:    getList(b, "result_modulations"),
			BIModulations:        getList(b, "business_impact_modulations"),
			MacroModulations:     getList(b, "macro_modulations"),
			Triggers:             getList(b, "triggers"),
			Notes:                getStr(b, "notes"),
			NotesURL:             getStr(b, "notes_url"),
			ActionURL:            getStr(b, "action_url"),
			IconImage:            getStr(b, "icon_image"),
			IconImageAlt:         getStr(b, "icon_image_alt"),
			StatusMapImage:       getStr(b, "statusmap_image"),
			Coords2D:             getStr(b, "2d_coords"),
			CustomVars:           getCustomVars(b),
		}
		cfg.Hosts[name] = h
		for _, hg := range h.HostGroups {
			g := cfg.HostGrp[hg]
			if g.Name == "" {
				g.Name = hg
				g.Alias = hg
			}
			g.Members = mergeUniqueLists(g.Members, []string{h.Name})
			cfg.HostGrp[hg] = g
		}
	}

	// Expand HostGroup members bidirectionally onto Host.HostGroups.
	for hgName, hg := range cfg.HostGrp {
		for _, member := range hg.Members {
			if h, ok := cfg.Hosts[member]; ok {
				h.HostGroups = mergeUniqueLists(h.HostGroups, []string{hgName})
				cfg.Hosts[member] = h
			}
		}
	}

	// Expand ContactGroup members bidirectionally.
	for cname, c := range cfg.Contacts {
		for _, cgName := range c.ContactGroups {
			cg := cfg.ContactGrp[cgName]
			if cg.Name == "" {
				cg.Name = cgName
				cg.Alias = cgName
			}
			cg.Members = mergeUniqueLists(cg.Members, []string{cname})
			cfg.ContactGrp[cgName] = cg
		}
	}

	// Inherit host realms from parents when omitted, falling back to default realm.
	resolveHostRealms(cfg)

	// Pass 3: Services (expanding host_name, hostgroup_name, *, !exclusions).
	for _, b := range svcBlocks {
		desc := getStr(b, "service_description")
		if desc == "" {
			addErr("service", b, "missing service_description")
			continue
		}
		targets := expandHostTargets(getList(b, "host_name"), getList(b, "hostgroup_name"), cfg)
		if len(targets) == 0 {
			addErr("service:"+desc, b, "service matches no hosts")
			continue
		}
		for _, hostName := range targets {
			host := cfg.Hosts[hostName]
			key := domain.ServiceKey{HostName: hostName, Description: desc}
			if _, dup := cfg.Services[key]; dup {
				addErr("service:"+key.String(), b, fmt.Sprintf("duplicate service %s", key.String()))
				continue
			}
			checkCmd := getStr(b, "check_command")
			bpRuleExpr := getStr(b, "bp_rule")
			if checkCmd == "" && strings.HasPrefix(strings.ToLower(bpRuleExpr), "bp_rule ") {
				bpRuleExpr = strings.TrimSpace(bpRuleExpr[len("bp_rule "):])
			}
			realm := defaultStr(getStr(b, "realm"), host.Realm)
			eventHandler := getStr(b, "event_handler")
			svc := domain.Service{
				HostName:             hostName,
				Description:          desc,
				DisplayName:          defaultStr(getStr(b, "display_name"), desc),
				ServiceGroups:        getList(b, "servicegroups"),
				CheckCommand:         checkCmd,
				BPRule:               bpRuleExpr,
				CheckPeriod:          defaultStr(getStr(b, "check_period"), "24x7"),
				CheckInterval:        getDurationSeconds(b, "check_interval", 60*time.Second),
				RetryInterval:        getDurationSeconds(b, "retry_interval", 15*time.Second),
				MaxCheckAttempts:     getInt(b, "max_check_attempts", 3),
				CheckTimeout:         getDurationSeconds(b, "check_timeout", 10*time.Second),
				ActiveChecksEnabled:  getBool(b, "active_checks_enabled", true),
				PassiveChecksEnabled: getBool(b, "passive_checks_enabled", true),
				IsVolatile:           getBool(b, "is_volatile", false),
				NotificationsEnabled: getBool(b, "notifications_enabled", true),
				NotificationInterval: getDurationSeconds(b, "notification_interval", 30*time.Minute),
				NotificationPeriod:   defaultStr(getStr(b, "notification_period"), "24x7"),
				NotificationOptions:  defaultSlice(getList(b, "notification_options"), []string{"w", "c", "u", "r"}),
				FirstNotifDelay:      getDurationSeconds(b, "first_notification_delay", 0),
				Contacts:             defaultSlice(getList(b, "contacts"), host.Contacts),
				ContactGroups:        defaultSlice(getList(b, "contact_groups"), host.ContactGroups),
				FlapDetectionEnabled: getBool(b, "flap_detection_enabled", true),
				LowFlapThreshold:     getFloat(b, "low_flap_threshold", 5),
				HighFlapThreshold:    getFloat(b, "high_flap_threshold", 20),
				BusinessImpact:       domain.BusinessImpact(getInt(b, "business_impact", int(host.BusinessImpact))).Clamp(),
				Realm:                realm,
				EventHandler:         eventHandler,
				EventHandlerEnabled:  getBool(b, "event_handler_enabled", eventHandler != ""),
				CheckModulations:     getList(b, "check_modulations"),
				ResultModulations:    getList(b, "result_modulations"),
				BIModulations:        getList(b, "business_impact_modulations"),
				MacroModulations:     getList(b, "macro_modulations"),
				Triggers:             getList(b, "triggers"),
				Notes:                getStr(b, "notes"),
				NotesURL:             getStr(b, "notes_url"),
				ActionURL:            getStr(b, "action_url"),
				IconImage:            getStr(b, "icon_image"),
				IconImageAlt:         getStr(b, "icon_image_alt"),
				StatusMapImage:       getStr(b, "statusmap_image"),
				Coords2D:             getStr(b, "2d_coords"),
				CustomVars:           getCustomVars(b),
			}
			cfg.Services[key] = svc
			for _, sgName := range svc.ServiceGroups {
				sg := cfg.ServiceGrp[sgName]
				if sg.Name == "" {
					sg.Name = sgName
					sg.Alias = sgName
				}
				sg.Members = appendUniqueServiceKey(sg.Members, key)
				cfg.ServiceGrp[sgName] = sg
			}
		}
	}

	// Pass 3.5: Merge hostextinfo and serviceextinfo without overwriting explicit host/service fields.
	for _, b := range hostExtBlocks {
		targets := expandHostTargets(getList(b, "host_name"), getList(b, "hostgroup_name"), cfg)
		if len(targets) == 0 {
			addErr("hostextinfo", b, "hostextinfo matches no hosts")
			continue
		}
		notes := getStr(b, "notes")
		notesURL := getStr(b, "notes_url")
		actionURL := getStr(b, "action_url")
		iconImg := getStr(b, "icon_image")
		iconAlt := getStr(b, "icon_image_alt")
		statusMapImg := getStr(b, "statusmap_image")
		coords2D := getStr(b, "2d_coords")

		for _, hostName := range targets {
			h := cfg.Hosts[hostName]
			if h.Notes == "" && notes != "" {
				h.Notes = notes
			}
			if h.NotesURL == "" && notesURL != "" {
				h.NotesURL = notesURL
			}
			if h.ActionURL == "" && actionURL != "" {
				h.ActionURL = actionURL
			}
			if h.IconImage == "" && iconImg != "" {
				h.IconImage = iconImg
			}
			if h.IconImageAlt == "" && iconAlt != "" {
				h.IconImageAlt = iconAlt
			}
			if h.StatusMapImage == "" && statusMapImg != "" {
				h.StatusMapImage = statusMapImg
			}
			if h.Coords2D == "" && coords2D != "" {
				h.Coords2D = coords2D
			}
			cfg.Hosts[hostName] = h
		}
	}

	for _, b := range svcExtBlocks {
		desc := getStr(b, "service_description")
		if desc == "" {
			addErr("serviceextinfo", b, "missing service_description")
			continue
		}
		targets := expandHostTargets(getList(b, "host_name"), getList(b, "hostgroup_name"), cfg)
		if len(targets) == 0 {
			addErr("serviceextinfo:"+desc, b, "serviceextinfo matches no hosts")
			continue
		}
		notes := getStr(b, "notes")
		notesURL := getStr(b, "notes_url")
		actionURL := getStr(b, "action_url")
		iconImg := getStr(b, "icon_image")
		iconAlt := getStr(b, "icon_image_alt")
		statusMapImg := getStr(b, "statusmap_image")
		coords2D := getStr(b, "2d_coords")

		applySvcExt := func(key domain.ServiceKey) {
			svc := cfg.Services[key]
			if svc.Notes == "" && notes != "" {
				svc.Notes = notes
			}
			if svc.NotesURL == "" && notesURL != "" {
				svc.NotesURL = notesURL
			}
			if svc.ActionURL == "" && actionURL != "" {
				svc.ActionURL = actionURL
			}
			if svc.IconImage == "" && iconImg != "" {
				svc.IconImage = iconImg
			}
			if svc.IconImageAlt == "" && iconAlt != "" {
				svc.IconImageAlt = iconAlt
			}
			if svc.StatusMapImage == "" && statusMapImg != "" {
				svc.StatusMapImage = statusMapImg
			}
			if svc.Coords2D == "" && coords2D != "" {
				svc.Coords2D = coords2D
			}
			cfg.Services[key] = svc
		}

		matched := 0
		for _, hostName := range targets {
			if desc == "*" {
				for key := range cfg.Services {
					if key.HostName == hostName {
						applySvcExt(key)
						matched++
					}
				}
				continue
			}
			key := domain.ServiceKey{HostName: hostName, Description: desc}
			if _, ok := cfg.Services[key]; ok {
				applySvcExt(key)
				matched++
			}
		}
		if matched == 0 {
			addErr("serviceextinfo:"+desc, b, fmt.Sprintf("serviceextinfo %q matches no services", desc))
		}
	}

	// Pass 4: Dependencies & Escalations.
	for _, b := range hdepBlocks {
		masters := expandHostTargets(getList(b, "host_name"), getList(b, "hostgroup_name"), cfg)
		dependents := expandHostTargets(getList(b, "dependent_host_name"), getList(b, "dependent_hostgroup_name"), cfg)
		for _, m := range masters {
			for _, d := range dependents {
				if m == d {
					continue
				}
				cfg.HostDeps = append(cfg.HostDeps, domain.HostDependency{
					HostName:                    m,
					DependentHostName:           d,
					ExecutionFailureCriteria:    getList(b, "execution_failure_criteria"),
					NotificationFailureCriteria: getList(b, "notification_failure_criteria"),
					DependencyPeriod:            getStr(b, "dependency_period"),
					InheritsParent:              getBool(b, "inherits_parent", false),
				})
			}
		}
	}

	for _, b := range sdepBlocks {
		masters := expandHostTargets(getList(b, "host_name"), getList(b, "hostgroup_name"), cfg)
		dependents := expandHostTargets(getList(b, "dependent_host_name"), getList(b, "dependent_hostgroup_name"), cfg)
		ms := getStr(b, "service_description")
		ds := getStr(b, "dependent_service_description")
		for _, m := range masters {
			for _, d := range dependents {
				if m == d && ms == ds {
					continue
				}
				cfg.ServiceDeps = append(cfg.ServiceDeps, domain.ServiceDependency{
					HostName:                    m,
					ServiceDescription:          ms,
					DependentHostName:           d,
					DependentServiceDescription: ds,
					ExecutionFailureCriteria:    getList(b, "execution_failure_criteria"),
					NotificationFailureCriteria: getList(b, "notification_failure_criteria"),
					DependencyPeriod:            getStr(b, "dependency_period"),
					InheritsParent:              getBool(b, "inherits_parent", false),
				})
			}
		}
	}

	for _, b := range hescBlocks {
		targets := expandHostTargets(getList(b, "host_name"), getList(b, "hostgroup_name"), cfg)
		for _, h := range targets {
			cfg.HostEscs = append(cfg.HostEscs, domain.HostEscalation{
				HostName:             h,
				FirstNotification:    getInt(b, "first_notification", 1),
				LastNotification:     getInt(b, "last_notification", 0),
				NotificationInterval: getDurationSeconds(b, "notification_interval", 30*time.Minute),
				EscalationPeriod:     getStr(b, "escalation_period"),
				EscalationOptions:    getList(b, "escalation_options"),
				Contacts:             getList(b, "contacts"),
				ContactGroups:        getList(b, "contact_groups"),
			})
		}
	}

	for _, b := range sescBlocks {
		targets := expandHostTargets(getList(b, "host_name"), getList(b, "hostgroup_name"), cfg)
		sd := getStr(b, "service_description")
		for _, h := range targets {
			cfg.ServiceEscs = append(cfg.ServiceEscs, domain.ServiceEscalation{
				HostName:             h,
				ServiceDescription:   sd,
				FirstNotification:    getInt(b, "first_notification", 1),
				LastNotification:     getInt(b, "last_notification", 0),
				NotificationInterval: getDurationSeconds(b, "notification_interval", 30*time.Minute),
				EscalationPeriod:     getStr(b, "escalation_period"),
				EscalationOptions:    getList(b, "escalation_options"),
				Contacts:             getList(b, "contacts"),
				ContactGroups:        getList(b, "contact_groups"),
			})
		}
	}

	return cfg, issues
}

func resolveHostRealms(cfg *CompiledConfig) {
	for range len(cfg.Hosts) + 1 {
		changed := false
		for name, h := range cfg.Hosts {
			if h.Realm != "" {
				continue
			}
			for _, p := range h.Parents {
				if ph, ok := cfg.Hosts[p]; ok && ph.Realm != "" {
					h.Realm = ph.Realm
					cfg.Hosts[name] = h
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	for name, h := range cfg.Hosts {
		if h.Realm == "" {
			h.Realm = cfg.DefaultRealm
			cfg.Hosts[name] = h
		}
	}
}

func expandHostTargets(hostNames, hostGroups []string, cfg *CompiledConfig) []string {
	included := make(map[string]bool)
	excluded := make(map[string]bool)

	for _, hg := range hostGroups {
		neg := strings.HasPrefix(hg, "!")
		name := strings.TrimPrefix(hg, "!")
		if group, ok := cfg.HostGrp[name]; ok {
			for _, m := range group.Members {
				if neg {
					excluded[m] = true
				} else {
					included[m] = true
				}
			}
		}
	}
	for _, hn := range hostNames {
		neg := strings.HasPrefix(hn, "!")
		name := strings.TrimPrefix(hn, "!")
		if name == "*" {
			for h := range cfg.Hosts {
				if neg {
					excluded[h] = true
				} else {
					included[h] = true
				}
			}
			continue
		}
		if _, ok := cfg.Hosts[name]; ok {
			if neg {
				excluded[name] = true
			} else {
				included[name] = true
			}
		}
	}

	var out []string
	for h := range included {
		if !excluded[h] {
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
}

func parseTimePeriodBlock(b *RawBlock) (domain.TimePeriod, error) {
	name := getStr(b, "timeperiod_name")
	if name == "" {
		return domain.TimePeriod{}, fmt.Errorf("missing timeperiod_name")
	}
	tp := domain.TimePeriod{
		Name:     name,
		Alias:    defaultStr(getStr(b, "alias"), name),
		Weekdays: make(map[time.Weekday][]domain.TimeRange),
	}
	for _, d := range b.Ordered {
		lk := strings.ToLower(d.Key)
		if lk == "timeperiod_name" || lk == "alias" || lk == "register" || lk == "name" {
			continue
		}
		if lk == "exclude" {
			tp.Exclude = mergeUniqueLists(tp.Exclude, splitList(d.Value))
			continue
		}
		if wd, ok := timeperiod.IsWeekdayDirective(lk); ok {
			ranges, err := timeperiod.ParseRanges(d.Value)
			if err != nil {
				return domain.TimePeriod{}, fmt.Errorf("%s:%d: %w", d.File, d.Line, err)
			}
			tp.Weekdays[wd] = ranges
			continue
		}
		exc, err := timeperiod.ParseException(d.Key, d.Value)
		if err != nil {
			return domain.TimePeriod{}, fmt.Errorf("%s:%d: %w", d.File, d.Line, err)
		}
		tp.Exceptions = append(tp.Exceptions, exc)
	}
	return tp, nil
}

func parseSatelliteBlock(b *RawBlock) (domain.SatelliteConfig, error) {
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
	}
	return domain.SatelliteConfig{
		Name:    name,
		Role:    domain.DaemonRole(b.Type),
		Address: defaultStr(getStr(b, "address"), "127.0.0.1"),
		Port:    getInt(b, "port", defaultPort),
		Realm:   defaultStr(getStr(b, "realm"), "All"),
		Spare:   getBool(b, "spare", false),
		Modules: getList(b, "modules"),
	}, nil
}

func getStr(b *RawBlock, key string) string {
	d, ok := b.Directives[key]
	if !ok {
		return ""
	}
	return strings.TrimSpace(d.Value)
}

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

func getList(b *RawBlock, key string) []string {
	v := getStr(b, key)
	if v == "" {
		return nil
	}
	return splitList(v)
}

func defaultSlice(v, fallback []string) []string {
	if len(v) == 0 {
		return append([]string(nil), fallback...)
	}
	return v
}

func getBool(b *RawBlock, key string, fallback bool) bool {
	v := strings.ToLower(getStr(b, key))
	if v == "" {
		return fallback
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func getInt(b *RawBlock, key string, fallback int) int {
	v := getStr(b, key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func getFloat(b *RawBlock, key string, fallback float64) float64 {
	v := getStr(b, key)
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return fallback
	}
	return f
}

// getDurationSeconds interprets Nagios/Shinken intervals in seconds when a unit
// isn't supplied (cleanly supporting Go duration syntax like "30s" or "5m" too!).
func getDurationSeconds(b *RawBlock, key string, fallback time.Duration) time.Duration {
	v := getStr(b, key)
	if v == "" {
		return fallback
	}
	if strings.ContainsAny(v, "smh") {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil && secs >= 0 {
		return time.Duration(secs * float64(time.Second))
	}
	return fallback
}

func getCustomVars(b *RawBlock) map[string]string {
	var m map[string]string
	for k, d := range b.Directives {
		if strings.HasPrefix(k, "_") {
			if m == nil {
				m = make(map[string]string)
			}
			m[strings.ToUpper(k)] = d.Value
		}
	}
	return m
}

func appendUniqueServiceKey(list []domain.ServiceKey, k domain.ServiceKey) []domain.ServiceKey {
	for _, item := range list {
		if item == k {
			return list
		}
	}
	return append(list, k)
}

func copyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func parseIntList(raw string) ([]int, error) {
	parts := splitList(raw)
	if len(parts) == 0 {
		return nil, nil
	}
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("invalid integer %q", p)
		}
		out = append(out, n)
	}
	return out, nil
}
