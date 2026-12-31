// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
)

// serviceBlockTemplate holds block-invariant directives parsed once per service
// block before expanding across target hosts and duplicate_foreach instances.
type serviceBlockTemplate struct {
	rawDesc            string
	rawCheckCmd        string
	rawBPRule          string
	rawDisplayName     string
	rawEventHandler    string
	rawNotes           string
	rawNotesURL        string
	rawActionURL       string
	blockRealm         string
	hasExplicitBI      bool
	explicitBI         int
	baseCustomVars     map[string]string
	parents            []string
	svcGroups          []string
	importance         int
	checkPeriod        string
	checkInterval      time.Duration
	retryInterval      time.Duration
	maxAttempts        int
	checkTimeout       time.Duration
	checkFreshness     bool
	freshnessThreshold time.Duration
	activeEnabled      bool
	passiveEnabled     bool
	isVolatile         bool
	notifEnabled       bool
	hasNotifInterval   bool
	notifInterval      time.Duration
	hasNotifPeriod     bool
	notifPeriod        string
	notifOptions       []string
	firstNotifDelay    time.Duration
	blockContacts      []string
	blockContactGroups []string
	flapEnabled        bool
	flapOptions        []string
	stalkingOptions    []string
	initialState       string
	lowFlap            float64
	highFlap           float64
	hasEHFlag          bool
	ehFlagVal          bool
	checkMods          []string
	resultMods         []string
	biMods             []string
	macroMods          []string
	triggers           []string
	iconImage          string
	iconImageAlt       string
	statusMapImage     string
	coords2D           string
	pollerTag          string
	reactionnerTag     string
	obsessOver         bool
	processPerfData    *bool
	retainStatusInfo   *bool
	retainNonStatus    *bool
}

// buildServices runs Pass 3: expands service blocks across host_name,
// hostgroup_name/hostgroups, host templates, "*", "!exclusions", and
// duplicate_foreach macros, materializing per-host Service instances and
// updating ServiceGroup memberships.
func (b *objectBuilder) buildServices() {
	// Pre-populate O(1) dedupe sets for ServiceGroup members (eliminates O(S^2) linear scans).
	sgMemberSets := make(map[string]map[domain.ServiceKey]struct{}, len(b.cfg.ServiceGrp)+8)
	for sgName, sg := range b.cfg.ServiceGrp {
		set := make(map[domain.ServiceKey]struct{}, len(sg.Members)+8)
		for _, m := range sg.Members {
			set[m] = struct{}{}
		}
		sgMemberSets[sgName] = set
	}

	for _, blk := range b.svcBlocks {
		b.expandServiceBlock(blk, sgMemberSets)
	}
	b.linkServiceParents()
	b.expandNestedServiceGroups()
}

func (b *objectBuilder) expandServiceBlock(blk *RawBlock, sgMemberSets map[string]map[domain.ServiceKey]struct{}) {
	rawDesc := getStr(blk, "service_description")
	if rawDesc == "" {
		b.addErr("service", blk, "missing service_description")
		return
	}
	hostNames := getList(blk, "host_name")
	hostGroups := mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups"))
	targets := b.targetIdx.expand(hostNames, hostGroups)
	if len(targets) == 0 {
		if b.cfg.GlobalSettings.AllowEmptyHostgroupAssignment != nil && *b.cfg.GlobalSettings.AllowEmptyHostgroupAssignment && len(hostGroups) > 0 && len(hostNames) == 0 {
			allKnownEmpty := true
			for _, hg := range hostGroups {
				name := strings.TrimPrefix(hg, "!")
				if _, exists := b.cfg.HostGrp[name]; !exists {
					allKnownEmpty = false
					break
				}
			}
			if allKnownEmpty {
				b.addWarn("service:"+rawDesc, blk, fmt.Sprintf("service assigned to empty hostgroup(s): %s (allowed by allow_empty_hostgroup_assignment)", strings.Join(hostGroups, ",")))
				return
			}
		}
		// In Shinken packs, a service attached to an unused host template is benign;
		// warn instead of erroring when all referenced host_names are declared templates.
		if allTargetsAreTemplates(hostNames, b.cfg) && len(hostGroups) == 0 {
			b.addWarn("service:"+rawDesc, blk, fmt.Sprintf("service attached to unused host template(s): %s", strings.Join(hostNames, ",")))
			return
		}
		b.addErr("service:"+rawDesc, blk, "service matches no hosts")
		return
	}

	dupMacro := strings.ToUpper(strings.TrimSpace(getStr(blk, "duplicate_foreach")))
	if dupMacro != "" && !strings.HasPrefix(dupMacro, "_") {
		dupMacro = "_" + dupMacro
	}

	tpl := b.parseServiceBlockTemplate(blk, rawDesc)

	for _, hostName := range targets {
		host := b.cfg.Hosts[hostName]
		instances := []duplicateEntry{{}}
		if dupMacro != "" {
			rawVal := ""
			if host.CustomVars != nil {
				rawVal = host.CustomVars[dupMacro]
			}
			if strings.TrimSpace(rawVal) == "" {
				continue
			}
			instances = parseDuplicateForeach(rawVal)
		}

		realm := tpl.blockRealm
		if realm == "" {
			realm = host.Realm
		}
		svcBI := int(host.BusinessImpact)
		if tpl.hasExplicitBI {
			svcBI = tpl.explicitBI
		}
		contacts := tpl.blockContacts
		if len(contacts) == 0 {
			contacts = host.Contacts
		}
		contactGroups := tpl.blockContactGroups
		if len(contactGroups) == 0 {
			contactGroups = host.ContactGroups
		}
		// Nagios 3/4 implicit inheritance: services inherit notification_period and
		// notification_interval from their host when not explicitly defined on the service.
		notifPeriod := tpl.notifPeriod
		if !tpl.hasNotifPeriod {
			notifPeriod = defaultStr(host.NotificationPeriod, b.defaultTP)
		}
		notifInterval := tpl.notifInterval
		if !tpl.hasNotifInterval {
			notifInterval = host.NotificationInterval
		}

		for _, inst := range instances {
			b.materializeServiceInstance(blk, &tpl, hostName, realm, svcBI, notifPeriod, notifInterval, contacts, contactGroups, inst, sgMemberSets)
		}
	}
}

func (b *objectBuilder) parseServiceBlockTemplate(blk *RawBlock, rawDesc string) serviceBlockTemplate {
	svcObj := "service:" + rawDesc
	svcErr := func(msg string) { b.addErr(svcObj, blk, msg) }

	_, hasExplicitBI := blk.Directives["business_impact"]
	if !hasExplicitBI {
		_, hasExplicitBI = blk.Directives["criticity"]
	}

	return serviceBlockTemplate{
		rawDesc:            rawDesc,
		rawCheckCmd:        getStr(blk, "check_command"),
		rawBPRule:          getStr(blk, "bp_rule"),
		rawDisplayName:     getStr(blk, "display_name"),
		rawEventHandler:    getStr(blk, "event_handler"),
		rawNotes:           getStr(blk, "notes"),
		rawNotesURL:        getStr(blk, "notes_url"),
		rawActionURL:       getStr(blk, "action_url"),
		blockRealm:         getStr(blk, "realm"),
		hasExplicitBI:      hasExplicitBI,
		explicitBI:         parseIntDirAny(blk, []string{"business_impact", "criticity"}, 0, svcErr),
		importance:         parseIntDirAny(blk, []string{"importance", "hourly_value"}, 0, svcErr),
		baseCustomVars:     getCustomVars(blk),
		parents:            getList(blk, "parents"),
		svcGroups:          mergeUniqueLists(getList(blk, "servicegroups"), getList(blk, "service_groups")),
		checkPeriod:        defaultStr(getStr(blk, "check_period"), b.defaultTP),
		checkInterval:      parseDurationDirAny(blk, []string{"check_interval", "normal_check_interval"}, 60*time.Second, b.intervalUnit, svcErr),
		retryInterval:      parseDurationDirAny(blk, []string{"retry_interval", "retry_check_interval"}, 15*time.Second, b.intervalUnit, svcErr),
		maxAttempts:        parseIntDir(blk, "max_check_attempts", 3, svcErr),
		checkTimeout:       parseDurationSecDir(blk, "check_timeout", 10*time.Second, svcErr),
		checkFreshness:     getBool(blk, "check_freshness", false, svcErr),
		freshnessThreshold: parseDurationSecDir(blk, "freshness_threshold", 0, svcErr),
		activeEnabled:      getBool(blk, "active_checks_enabled", true, svcErr),
		passiveEnabled:     getBool(blk, "passive_checks_enabled", true, svcErr),
		isVolatile:         getBool(blk, "is_volatile", false, svcErr),
		notifEnabled:       getBool(blk, "notifications_enabled", true, svcErr),
		hasNotifInterval:   getStr(blk, "notification_interval") != "",
		notifInterval:      parseDurationDirAny(blk, []string{"notification_interval"}, 30*time.Minute, b.intervalUnit, svcErr),
		hasNotifPeriod:     getStr(blk, "notification_period") != "",
		notifPeriod:        defaultStr(getStr(blk, "notification_period"), b.defaultTP),
		notifOptions:       defaultSlice(getList(blk, "notification_options"), []string{"w", "c", "u", "r"}),
		firstNotifDelay:    parseDurationDirAny(blk, []string{"first_notification_delay"}, 0, b.intervalUnit, svcErr),
		blockContacts:      getList(blk, "contacts"),
		blockContactGroups: mergeUniqueLists(getList(blk, "contact_groups"), getList(blk, "contactgroups")),
		flapEnabled:        getBool(blk, "flap_detection_enabled", true, svcErr),
		flapOptions:        getList(blk, "flap_detection_options"),
		stalkingOptions:    mergeUniqueLists(getList(blk, "stalking_options"), getList(blk, "stalk_on")),
		initialState:       strings.ToLower(getStr(blk, "initial_state")),
		lowFlap:            parseFloatDir(blk, "low_flap_threshold", 5, svcErr),
		highFlap:           parseFloatDir(blk, "high_flap_threshold", 20, svcErr),
		hasEHFlag:          blk.Directives["event_handler_enabled"].Value != "",
		ehFlagVal:          getBool(blk, "event_handler_enabled", true, svcErr),
		checkMods:          getList(blk, "check_modulations"),
		resultMods:         getList(blk, "result_modulations"),
		biMods:             mergeUniqueLists(getList(blk, "business_impact_modulations"), getList(blk, "criticity_modulations")),
		macroMods:          getList(blk, "macro_modulations"),
		triggers:           getList(blk, "triggers"),
		iconImage:          getStr(blk, "icon_image"),
		iconImageAlt:       getStr(blk, "icon_image_alt"),
		statusMapImage:     getStr(blk, "statusmap_image"),
		coords2D:           getStr(blk, "2d_coords"),
		pollerTag:          getStr(blk, "poller_tag"),
		reactionnerTag:     getStr(blk, "reactionner_tag"),
		obsessOver:         getBool(blk, "obsess_over_service", getBool(blk, "obsess_over", false, svcErr), svcErr),
		processPerfData:    getBoolPtr(blk, "process_performance_data", svcErr),
		retainStatusInfo:   getBoolPtr(blk, "retain_status_information", svcErr),
		retainNonStatus:    getBoolPtr(blk, "retain_nonstatus_information", svcErr),
	}
}

func (b *objectBuilder) materializeServiceInstance(
	blk *RawBlock,
	tpl *serviceBlockTemplate,
	hostName, realm string,
	svcBI int,
	notifPeriod string,
	notifInterval time.Duration,
	contacts, contactGroups []string,
	inst duplicateEntry,
	sgMemberSets map[string]map[domain.ServiceKey]struct{},
) {
	desc := applyDuplicateVars(tpl.rawDesc, inst)
	key := domain.ServiceKey{HostName: hostName, Description: desc}
	if _, dup := b.cfg.Services[key]; dup {
		b.addErr("service:"+key.String(), blk, fmt.Sprintf("duplicate service %s", key.String()))
		return
	}

	checkCmd := applyDuplicateVars(tpl.rawCheckCmd, inst)
	bpRuleExpr := applyDuplicateVars(tpl.rawBPRule, inst)
	// Support classic Shinken 2.x syntax: check_command bp_rule!<expr>
	if bpRuleExpr == "" && strings.HasPrefix(strings.ToLower(checkCmd), "bp_rule!") {
		bpRuleExpr = strings.TrimSpace(checkCmd[len("bp_rule!"):])
		checkCmd = ""
	}
	if checkCmd == "" && strings.HasPrefix(strings.ToLower(bpRuleExpr), "bp_rule ") {
		bpRuleExpr = strings.TrimSpace(bpRuleExpr[len("bp_rule "):])
	}

	eventHandler := applyDuplicateVars(tpl.rawEventHandler, inst)
	ehEnabled := eventHandler != ""
	if tpl.hasEHFlag {
		ehEnabled = tpl.ehFlagVal
	}

	var customVars map[string]string
	if len(tpl.baseCustomVars) > 0 {
		expandedCV := make(map[string]string, len(tpl.baseCustomVars))
		for ck, cv := range tpl.baseCustomVars {
			if inst.Key != "" {
				expandedCV[ck] = applyDuplicateVars(cv, inst)
			} else {
				expandedCV[ck] = cv
			}
		}
		customVars = expandedCV
	}

	svc := domain.Service{
		HostName:                   hostName,
		Description:                desc,
		DisplayName:                defaultStr(applyDuplicateVars(tpl.rawDisplayName, inst), desc),
		ServiceGroups:              cloneStringSlice(tpl.svcGroups),
		CheckCommand:               checkCmd,
		BPRule:                     bpRuleExpr,
		CheckPeriod:                tpl.checkPeriod,
		CheckInterval:              tpl.checkInterval,
		RetryInterval:              tpl.retryInterval,
		MaxCheckAttempts:           tpl.maxAttempts,
		CheckTimeout:               tpl.checkTimeout,
		CheckFreshness:             tpl.checkFreshness,
		FreshnessThreshold:         tpl.freshnessThreshold,
		ActiveChecksEnabled:        tpl.activeEnabled,
		PassiveChecksEnabled:       tpl.passiveEnabled,
		IsVolatile:                 tpl.isVolatile,
		NotificationsEnabled:       tpl.notifEnabled,
		NotificationInterval:       notifInterval,
		NotificationPeriod:         notifPeriod,
		NotificationOptions:        cloneStringSlice(tpl.notifOptions),
		FirstNotifDelay:            tpl.firstNotifDelay,
		Contacts:                   cloneStringSlice(contacts),
		ContactGroups:              cloneStringSlice(contactGroups),
		FlapDetectionEnabled:       tpl.flapEnabled,
		FlapDetectionOptions:       cloneStringSlice(tpl.flapOptions),
		StalkingOptions:            cloneStringSlice(tpl.stalkingOptions),
		InitialState:               tpl.initialState,
		LowFlapThreshold:           tpl.lowFlap,
		HighFlapThreshold:          tpl.highFlap,
		BusinessImpact:             domain.BusinessImpact(svcBI).Clamp(),
		Importance:                 tpl.importance,
		Realm:                      realm,
		EventHandler:               eventHandler,
		EventHandlerEnabled:        ehEnabled,
		CheckModulations:           cloneStringSlice(tpl.checkMods),
		ResultModulations:          cloneStringSlice(tpl.resultMods),
		BIModulations:              cloneStringSlice(tpl.biMods),
		MacroModulations:           cloneStringSlice(tpl.macroMods),
		Triggers:                   cloneStringSlice(tpl.triggers),
		Notes:                      applyDuplicateVars(tpl.rawNotes, inst),
		NotesURL:                   applyDuplicateVars(tpl.rawNotesURL, inst),
		ActionURL:                  applyDuplicateVars(tpl.rawActionURL, inst),
		IconImage:                  tpl.iconImage,
		IconImageAlt:               tpl.iconImageAlt,
		StatusMapImage:             tpl.statusMapImage,
		Coords2D:                   tpl.coords2D,
		PollerTag:                  tpl.pollerTag,
		ReactionnerTag:             tpl.reactionnerTag,
		ObsessOver:                 tpl.obsessOver,
		ProcessPerformanceData:     domain.CloneBoolPtr(tpl.processPerfData),
		RetainStatusInformation:    domain.CloneBoolPtr(tpl.retainStatusInfo),
		RetainNonStatusInformation: domain.CloneBoolPtr(tpl.retainNonStatus),
		CustomVars:                 customVars,
	}
	b.cfg.Services[key] = svc
	if len(tpl.parents) > 0 {
		if b.serviceParents == nil {
			b.serviceParents = make(map[domain.ServiceKey][]string)
		}
		parents := make([]string, len(tpl.parents))
		for i, p := range tpl.parents {
			parents[i] = applyDuplicateVars(p, inst)
		}
		b.serviceParents[key] = parents
	}

	for _, sgName := range svc.ServiceGroups {
		sg := b.cfg.ServiceGrp[sgName]
		if sg.Name == "" {
			sg.Name = sgName
			sg.Alias = sgName
		}
		set := sgMemberSets[sgName]
		if set == nil {
			set = make(map[domain.ServiceKey]struct{}, 8)
			sgMemberSets[sgName] = set
		}
		if _, exists := set[key]; !exists {
			set[key] = struct{}{}
			sg.Members = append(sg.Members, key)
			b.cfg.ServiceGrp[sgName] = sg
		}
	}
}

func hasGlobPattern(s string) bool {
	return strings.ContainsAny(s, "*?")
}

func hasRegexpMeta(s string) bool {
	return strings.ContainsAny(s, `^$()[]+|{}\.`)
}

// compileTargetMatcher compiles a Nagios/Shinken glob or RE2 regular expression
// pattern according to use_regexp_matching / use_true_regexp_matching.
// Returns (nil, nil) if pat should only be matched literally.
func (idx *hostTargetIndex) matchPattern(pat string, candidates []string, onMatch func(string)) {
	if idx.useRegexp || idx.useTrueRegexp {
		if idx.useTrueRegexp || hasRegexpMeta(pat) || hasGlobPattern(pat) {
			re, err := regexp.Compile(pat)
			if err != nil {
				// Report invalid regex cleanly without crashing compilation.
				idx.regexErr(pat, err)
				return
			}
			for _, c := range candidates {
				if re.MatchString(c) {
					onMatch(c)
				}
			}
			return
		}
	}
	if hasGlobPattern(pat) {
		for _, c := range candidates {
			if bprule.MatchGlob(pat, c) {
				onMatch(c)
			}
		}
	}
}

func (idx *hostTargetIndex) regexErr(pat string, err error) {
	if idx.onErr != nil {
		idx.onErr(fmt.Sprintf("invalid regular expression %q: %v", pat, err))
	}
}

// hostTargetIndex pre-indexes hosts, hostgroups, and host templates once in
// O(H * T + H log H + G log G) so service/extinfo/dependency target expansion
// avoids O(B * H) full scans on exact lookups.
type hostTargetIndex struct {
	cfg             *CompiledConfig
	allHosts        []string
	allHostGroups   []string
	hostsByTemplate map[string][]string
	useRegexp       bool
	useTrueRegexp   bool
	onErr           func(string)
}

func newHostTargetIndex(cfg *CompiledConfig) *hostTargetIndex {
	allHosts := make([]string, 0, len(cfg.Hosts))
	for h := range cfg.Hosts {
		allHosts = append(allHosts, h)
	}
	sort.Strings(allHosts)

	allHostGroups := make([]string, 0, len(cfg.HostGrp))
	for hg := range cfg.HostGrp {
		allHostGroups = append(allHostGroups, hg)
	}
	sort.Strings(allHostGroups)

	byTpl := make(map[string][]string, len(cfg.HostTemplates))
	for _, h := range allHosts {
		for tpl := range cfg.HostInheritedTemplates[h] {
			byTpl[tpl] = append(byTpl[tpl], h)
		}
	}
	useRegexp := cfg.GlobalSettings.UseRegexpMatching != nil && *cfg.GlobalSettings.UseRegexpMatching
	useTrueRegexp := cfg.GlobalSettings.UseTrueRegexpMatching != nil && *cfg.GlobalSettings.UseTrueRegexpMatching
	return &hostTargetIndex{
		cfg:             cfg,
		allHosts:        allHosts,
		allHostGroups:   allHostGroups,
		hostsByTemplate: byTpl,
		useRegexp:       useRegexp,
		useTrueRegexp:   useTrueRegexp,
	}
}

func (idx *hostTargetIndex) expand(hostNames, hostGroups []string) []string {
	// Zero-allocation fast path for the common single literal host / template / wildcard case.
	if len(hostGroups) == 0 && len(hostNames) == 1 && !strings.HasPrefix(hostNames[0], "!") {
		name := hostNames[0]
		if name == "*" {
			return idx.allHosts
		}
		if _, ok := idx.cfg.Hosts[name]; ok && !idx.useTrueRegexp {
			return hostNames
		}
		if idx.cfg.HostTemplates[name] && !idx.useTrueRegexp {
			return idx.hostsByTemplate[name]
		}
		if idx.useTrueRegexp {
			var matched []string
			seen := make(map[string]bool)
			idx.matchPattern(name, idx.allHosts, func(h string) {
				if !seen[h] {
					seen[h] = true
					matched = append(matched, h)
				}
			})
			if len(matched) > 0 {
				return matched
			}
			if _, ok := idx.cfg.Hosts[name]; ok {
				return hostNames
			}
			if idx.cfg.HostTemplates[name] {
				return idx.hostsByTemplate[name]
			}
			return nil
		}
		if hasGlobPattern(name) || (idx.useRegexp && hasRegexpMeta(name)) {
			var matched []string
			idx.matchPattern(name, idx.allHosts, func(h string) {
				matched = append(matched, h)
			})
			return matched
		}
		return nil
	}

	included := make(map[string]struct{})
	var excluded map[string]struct{}
	addHost := func(h string, neg bool) {
		if neg {
			if excluded == nil {
				excluded = make(map[string]struct{})
			}
			excluded[h] = struct{}{}
			return
		}
		included[h] = struct{}{}
	}
	addGroupMembers := func(members []string, neg bool) {
		for _, m := range members {
			addHost(m, neg)
		}
	}

	for _, hg := range hostGroups {
		neg := strings.HasPrefix(hg, "!")
		pat := strings.TrimPrefix(hg, "!")
		if pat == "*" {
			for _, gName := range idx.allHostGroups {
				if group, ok := idx.cfg.HostGrp[gName]; ok {
					addGroupMembers(group.Members, neg)
				}
			}
			continue
		}
		if !idx.useTrueRegexp {
			if group, ok := idx.cfg.HostGrp[pat]; ok {
				addGroupMembers(group.Members, neg)
				continue
			}
		}
		matchedAny := false
		if hasGlobPattern(pat) || (idx.useRegexp && hasRegexpMeta(pat)) || idx.useTrueRegexp {
			idx.matchPattern(pat, idx.allHostGroups, func(gName string) {
				matchedAny = true
				if group, ok := idx.cfg.HostGrp[gName]; ok {
					addGroupMembers(group.Members, neg)
				}
			})
		}
		if !matchedAny && idx.useTrueRegexp {
			if group, ok := idx.cfg.HostGrp[pat]; ok {
				addGroupMembers(group.Members, neg)
			}
		}
	}
	for _, hn := range hostNames {
		neg := strings.HasPrefix(hn, "!")
		pat := strings.TrimPrefix(hn, "!")
		if pat == "*" {
			for _, h := range idx.allHosts {
				addHost(h, neg)
			}
			continue
		}
		if !idx.useTrueRegexp {
			if _, ok := idx.cfg.Hosts[pat]; ok {
				addHost(pat, neg)
				continue
			}
			// Shinken Pack compatibility: host_name may reference a host template name,
			// resolved in O(|matched|) via the inverted hostsByTemplate index.
			if idx.cfg.HostTemplates[pat] {
				for _, h := range idx.hostsByTemplate[pat] {
					addHost(h, neg)
				}
				continue
			}
		}
		matchedAny := false
		if hasGlobPattern(pat) || (idx.useRegexp && hasRegexpMeta(pat)) || idx.useTrueRegexp {
			idx.matchPattern(pat, idx.allHosts, func(h string) {
				matchedAny = true
				addHost(h, neg)
			})
		}
		if !matchedAny && idx.useTrueRegexp {
			if _, ok := idx.cfg.Hosts[pat]; ok {
				addHost(pat, neg)
			} else if idx.cfg.HostTemplates[pat] {
				for _, h := range idx.hostsByTemplate[pat] {
					addHost(h, neg)
				}
			}
		}
	}

	out := make([]string, 0, len(included))
	for h := range included {
		if _, ex := excluded[h]; !ex {
			out = append(out, h)
		}
	}
	sort.Strings(out)
	return out
}

func allTargetsAreTemplates(hostNames []string, cfg *CompiledConfig) bool {
	if len(hostNames) == 0 {
		return false
	}
	for _, hn := range hostNames {
		name := strings.TrimPrefix(hn, "!")
		if !cfg.HostTemplates[name] {
			return false
		}
	}
	return true
}

type duplicateEntry struct {
	Key    string
	Value  string
	Values []string
}

// parseDuplicateForeach parses the custom variable a duplicate_foreach service is repeated for,
// in any of these forms:
//
//	/ (80,90), /var (85,95)
//	/$(80)$$(90)$, /var$(85)$$(95)$
//	80, 443, 8080
//	eth0=1000, eth1=10000
//
// As in Shinken, a key such as "port [1-24]" or "port [1-24/2]" stands for several.
func parseDuplicateForeach(raw string) []duplicateEntry {
	var parts []string
	var cur strings.Builder
	depth := 0
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		switch ch {
		case '(':
			depth++
			cur.WriteByte(ch)
		case ')':
			if depth > 0 {
				depth--
			}
			cur.WriteByte(ch)
		case ',':
			if depth == 0 {
				if tok := strings.TrimSpace(cur.String()); tok != "" {
					parts = append(parts, tok)
				}
				cur.Reset()
				continue
			}
			cur.WriteByte(ch)
		default:
			cur.WriteByte(ch)
		}
	}
	if tok := strings.TrimSpace(cur.String()); tok != "" {
		parts = append(parts, tok)
	}

	out := make([]duplicateEntry, 0, len(parts))
	for _, p := range parts {
		entry := duplicateEntry{Key: p}
		if key, values, ok := parseShinkenValues(p); ok {
			entry.Key, entry.Value, entry.Values = key, values[0], values
		} else if lp := strings.IndexByte(p, '('); lp > 0 && strings.HasSuffix(p, ")") {
			entry.Key = strings.TrimSpace(p[:lp])
			inner := strings.TrimSpace(p[lp+1 : len(p)-1])
			entry.Value = inner
			for v := range strings.SplitSeq(inner, ",") {
				entry.Values = append(entry.Values, strings.TrimSpace(v))
			}
		} else if eq := strings.IndexByte(p, '='); eq > 0 {
			entry.Key = strings.TrimSpace(p[:eq])
			val := strings.TrimSpace(p[eq+1:])
			entry.Value = val
			entry.Values = []string{val}
		}
		if entry.Key == "" {
			continue
		}
		for _, key := range expandKeyRanges(entry.Key) {
			entry.Key = key
			out = append(out, entry)
		}
	}
	return out
}

// parseShinkenValues splits "key$(value1)$$(value2)$", the form of Shinken.
func parseShinkenValues(s string) (key string, values []string, ok bool) {
	key, rest, ok := strings.Cut(s, "$(")
	if !ok || !strings.HasSuffix(rest, ")$") {
		return "", nil, false
	}
	return strings.TrimSpace(key), strings.Split(strings.TrimSuffix(rest, ")$"), ")$$("), true
}

var keyRange = regexp.MustCompile(`\[(\d{1,9})-(\d{1,9})(?:/(\d{1,9}))?\]`)

// maxRangeKeys bounds how many services a key such as "[1-99999999]" may create.
const maxRangeKeys = 10_000

// expandKeyRanges replaces each [first-last] or [first-last/step] of a key by its numbers. A key
// whose range is impossible stays as it is.
func expandKeyRanges(key string) []string {
	keys := []string{key}
	for {
		at := keyRange.FindStringIndex(keys[0])
		if at == nil {
			return keys
		}
		m := keyRange.FindStringSubmatch(keys[0])
		first, _ := strconv.Atoi(m[1]) //nolint:errcheck // digits only
		last, _ := strconv.Atoi(m[2])  //nolint:errcheck // digits only
		step := 1
		if m[3] != "" {
			step, _ = strconv.Atoi(m[3]) //nolint:errcheck // digits only
		}
		if last < first || step == 0 || ((last-first)/step+1)*len(keys) > maxRangeKeys {
			return []string{key}
		}
		var next []string
		for _, k := range keys {
			at := keyRange.FindStringIndex(k)
			for n := first; n <= last; n += step {
				next = append(next, k[:at[0]]+strconv.Itoa(n)+k[at[1]:])
			}
		}
		keys = next
	}
}

var dupValueTokens = [8]string{
	"$VALUE1$", "$VALUE2$", "$VALUE3$", "$VALUE4$",
	"$VALUE5$", "$VALUE6$", "$VALUE7$", "$VALUE8$",
}

func applyDuplicateVars(s string, inst duplicateEntry) string {
	if inst.Key == "" || s == "" || strings.IndexByte(s, '$') < 0 {
		return s
	}
	res := strings.ReplaceAll(s, "$KEY$", inst.Key)
	res = strings.ReplaceAll(res, "$VALUE$", inst.Value)
	for i, v := range inst.Values {
		if i < len(dupValueTokens) {
			res = strings.ReplaceAll(res, dupValueTokens[i], v)
		} else {
			res = strings.ReplaceAll(res, fmt.Sprintf("$VALUE%d$", i+1), v)
		}
	}
	return res
}
