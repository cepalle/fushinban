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
	slaTarget          float64
	slaWarningMargin   float64
	slaWindow          string
	slaPeriod          string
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
	escalations        []string
	masters            []string
	labels             []string
	ignoresHost        bool
	mergeHostContacts  bool
	refusesContacts    bool
	hasCheckTimeout    bool
	options            domain.ObjectOptions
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

	b.serviceOrigins = make(map[domain.ServiceKey]*serviceOrigin, len(b.svcBlocks))
	for _, blk := range servicePrecedence(b.svcBlocks) {
		b.expandServiceBlock(blk, sgMemberSets)
	}
	b.serviceOrigins = nil
	b.linkServiceParents()
	b.expandNestedServiceGroups()
	b.linkServiceGroupMembers()
	b.applyServiceGroupContacts()
	b.synthesizeSLAServices()
}

// synthesizeSLAServices creates a passive "SLA" (or "SLA: <service>") service
// for every host/service declaring sla_target > 0, inheriting contacts,
// notification period, impact, and realm so SLA breach alerts pass through the
// Scheduler's normal notification & at-most-once outbox pipeline.
func (b *objectBuilder) synthesizeSLAServices() {
	addPassiveSLA := func(hostName, desc, subjectType, subjectDesc string, contacts, contactGroups []string, notifPeriod string, notifInterval time.Duration, bi domain.BusinessImpact, realm string, target, warnMargin float64, window, period string) {
		key := domain.ServiceKey{HostName: hostName, Description: desc}
		if _, exists := b.cfg.Services[key]; exists {
			return
		}
		custom := map[string]string{
			"_SLA_MANAGED":      "1",
			"_SLA_SUBJECT_TYPE": subjectType,
			"_SLA_SUBJECT_DESC": subjectDesc,
			"_SLA_TARGET":       fmt.Sprintf("%.4g", target),
		}
		if warnMargin > 0 {
			custom["_SLA_WARNING_MARGIN"] = fmt.Sprintf("%.4g", warnMargin)
		}
		if window != "" {
			custom["_SLA_WINDOW"] = window
		}
		if period != "" {
			custom["_SLA_PERIOD"] = period
		}
		b.cfg.Services[key] = domain.Service{
			HostName:             hostName,
			Description:          desc,
			DisplayName:          desc,
			CheckPeriod:          b.defaultTP,
			CheckInterval:        5 * time.Minute,
			RetryInterval:        time.Minute,
			MaxCheckAttempts:     1,
			ActiveChecksEnabled:  false,
			PassiveChecksEnabled: true,
			NotificationsEnabled: true,
			NotificationInterval: notifInterval,
			NotificationPeriod:   defaultStr(notifPeriod, b.defaultTP),
			NotificationOptions:  []string{"w", "c", "r"},
			Contacts:             cloneStringSlice(contacts),
			ContactGroups:        cloneStringSlice(contactGroups),
			BusinessImpact:       bi,
			Realm:                realm,
			CustomVars:           custom,
		}
	}

	for hostName, h := range b.cfg.Hosts {
		if h.SLATarget <= 0 {
			continue
		}
		addPassiveSLA(hostName, "SLA", "host", "", h.Contacts, h.ContactGroups, h.NotificationPeriod, h.NotificationInterval, h.BusinessImpact, h.Realm, h.SLATarget, h.SLAWarningMargin, h.SLAWindow, h.SLAPeriod)
	}
	existingSvcs := make([]domain.Service, 0, len(b.cfg.Services))
	for _, s := range b.cfg.Services {
		if s.SLATarget > 0 && s.CustomVars["_SLA_MANAGED"] != "1" {
			existingSvcs = append(existingSvcs, s)
		}
	}
	for _, s := range existingSvcs {
		addPassiveSLA(s.HostName, "SLA: "+s.Description, "service", s.Description, s.Contacts, s.ContactGroups, s.NotificationPeriod, s.NotificationInterval, s.BusinessImpact, s.Realm, s.SLATarget, s.SLAWarningMargin, s.SLAWindow, s.SLAPeriod)
	}
}

// serviceOrigin tells which definition gave a service, when another one asks for the same.
type serviceOrigin struct {
	blk   *RawBlock
	order int
}

// defaultDefinitionOrder is the definition_order of the objects that do not set it, as in Shinken.
const defaultDefinitionOrder = 100

func definitionOrder(blk *RawBlock) int {
	return parseIntDir(blk, "definition_order", defaultDefinitionOrder, nil)
}

// servicePrecedence sorts definitions so that, when several give the same service to a host, the
// one to keep comes first: the lowest definition_order, then a service of the host rather than one
// of its templates, then, among templates, the last one defined.
func servicePrecedence(blocks []*RawBlock) []*RawBlock {
	out := slices.Clone(blocks)
	slices.SortStableFunc(out, func(a, b *RawBlock) int {
		if c := cmp.Compare(definitionOrder(a), definitionOrder(b)); c != 0 {
			return c
		}
		switch {
		case a.attached && b.attached:
			return cmp.Compare(b.index, a.index)
		case a.attached:
			return 1
		case b.attached:
			return -1
		default:
			return 0
		}
	})
	return out
}

// keepsFirst reports whether the service is already defined, by a definition that comes first.
func (b *objectBuilder) keepsFirst(key domain.ServiceKey, blk *RawBlock) bool {
	first := b.serviceOrigins[key]
	if first == nil {
		return false
	}
	order := definitionOrder(blk)
	switch {
	case first.order != order, first.blk.attached != blk.attached:
	case blk.attached:
		b.addWarn("service:"+key.String(), blk, fmt.Sprintf("two templates of the host give it this service: the one of %s:%d is used. Set definition_order to choose", first.blk.File, first.blk.Line))
	default:
		b.addErr("service:"+key.String(), blk, fmt.Sprintf("duplicate service %s", key.String()))
	}
	return true
}

func (b *objectBuilder) expandServiceBlock(blk *RawBlock, sgMemberSets map[string]map[domain.ServiceKey]struct{}) {
	rawDesc := getStr(blk, "service_description")
	if rawDesc == "" {
		if blk.attached {
			b.addWarn("service", blk, "missing service_description: the service of a template is ignored")
			return
		}
		b.addErr("service", blk, "missing service_description")
		return
	}
	targets, ok := b.serviceTargets(blk, rawDesc)
	if !ok {
		return
	}

	dupMacro := strings.ToUpper(strings.TrimSpace(getStr(blk, "duplicate_foreach")))
	if dupMacro != "" && !strings.HasPrefix(dupMacro, "_") {
		dupMacro = "_" + dupMacro
	}
	defaultValue := getStr(blk, "default_value")

	tpl := b.parseServiceBlockTemplate(blk, rawDesc)

	for _, hostName := range targets {
		host := b.cfg.Hosts[hostName]
		instances := []duplicateEntry{{}}
		if dupMacro != "" {
			rawVal := host.CustomVars[dupMacro]
			if strings.TrimSpace(rawVal) == "" {
				continue
			}
			instances = parseDuplicateForeach(rawVal, defaultValue)
			// "_!disks" names the disks to leave out.
			if except := host.CustomVars["_!"+dupMacro[1:]]; except != "" {
				instances = withoutKeys(instances, except)
			}
		}
		rules := b.serviceRules[hostName]
		for _, inst := range instances {
			if rules == nil {
				b.materializeServiceInstance(blk, &tpl, &host, inst, sgMemberSets)
				continue
			}
			desc := applyDuplicateVars(rawDesc, inst)
			if rules.refuses(desc) {
				continue
			}
			if changed, ok := rules.override(blk, desc); ok {
				own := b.parseServiceBlockTemplate(changed, rawDesc)
				b.materializeServiceInstance(blk, &own, &host, inst, sgMemberSets)
				continue
			}
			b.materializeServiceInstance(blk, &tpl, &host, inst, sgMemberSets)
		}
	}
}

// serviceTargets returns the hosts that a definition gives a service to. ok is false when there is
// nothing to do, which is reported if it has to be.
func (b *objectBuilder) serviceTargets(blk *RawBlock, rawDesc string) (targets []string, ok bool) {
	obj := "service:" + rawDesc
	rawHosts := getStr(blk, "host_name")
	hostNames := splitList(rawHosts)
	if blk.attached {
		// A template that belongs to no host at all is no mistake: packs come with many.
		targets, err := b.targetIdx.hostsUsing(rawHosts)
		if err != nil {
			b.addErr(obj, blk, err.Error())
		}
		return targets, len(targets) > 0
	}
	hostGroups := mergeUniqueLists(getList(blk, "hostgroup_name"), getList(blk, "hostgroups"))
	targets = b.expandTargets(obj, blk)
	if len(targets) > 0 {
		return targets, true
	}
	if len(hostNames) == 0 && len(hostGroups) == 0 {
		b.addErr(obj, blk, "service matches no hosts")
		return nil, false
	}
	if allTargetsAreTemplates(hostNames, b.cfg) && len(hostGroups) == 0 {
		b.addWarn(obj, blk, fmt.Sprintf("service attached to unused host template(s): %s", strings.Join(hostNames, ",")))
		return nil, false
	}
	// Like Shinken, a group may be empty, for now or because of the hosts it excludes.
	for _, name := range hostNames {
		if name = strings.TrimPrefix(name, "!"); name != "*" && !b.targetIdx.knows(name) {
			b.addErr(obj, blk, "service matches no hosts")
			return nil, false
		}
	}
	for _, name := range targetNames(hostGroups) {
		if _, known := b.cfg.HostGrp[name]; !known && !hasGlobPattern(name) {
			b.addErr(obj, blk, fmt.Sprintf("service matches no hosts: unknown hostgroup %q", name))
			return nil, false
		}
	}
	if allow := b.cfg.GlobalSettings.AllowEmptyHostgroupAssignment; allow != nil && *allow {
		return nil, false
	}
	b.addWarn(obj, blk, fmt.Sprintf("service assigned to no host: %s has none", strings.Join(append(hostNames, hostGroups...), ",")))
	return nil, false
}

func (b *objectBuilder) parseServiceBlockTemplate(blk *RawBlock, rawDesc string) serviceBlockTemplate {
	svcObj := "service:" + rawDesc
	svcErr := func(msg string) { b.addErr(svcObj, blk, msg) }

	hasExplicitBI := getStr(blk, "business_impact") != "" || getStr(blk, "criticity") != ""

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
		slaTarget:          parseFloatDir(blk, "sla_target", 0, svcErr),
		slaWarningMargin:   parseFloatDir(blk, "sla_warning_margin", 0, svcErr),
		slaWindow:          strings.TrimSpace(getStr(blk, "sla_window")),
		slaPeriod:          strings.TrimSpace(getStr(blk, "sla_period")),
		baseCustomVars:     getCustomVars(blk),
		parents:            getList(blk, "parents"),
		svcGroups:          mergeUniqueLists(getList(blk, "servicegroups"), getList(blk, "service_groups")),
		checkPeriod:        getStr(blk, "check_period"),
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
		notifPeriod:        getStr(blk, "notification_period"),
		notifOptions:       defaultSlice(getList(blk, "notification_options"), []string{"w", "c", "u", "r"}),
		firstNotifDelay:    parseDurationDirAny(blk, []string{"first_notification_delay"}, 0, b.intervalUnit, svcErr),
		blockContacts:      getList(blk, "contacts"),
		blockContactGroups: mergeUniqueLists(getList(blk, "contact_groups"), getList(blk, "contactgroups")),
		flapEnabled:        getBool(blk, "flap_detection_enabled", true, svcErr),
		flapOptions:        getList(blk, "flap_detection_options"),
		stalkingOptions:    mergeUniqueLists(getList(blk, "stalking_options"), getList(blk, "stalk_on")),
		initialState:       strings.ToLower(getStr(blk, "initial_state")),
		lowFlap:            parseFloatDir(blk, "low_flap_threshold", b.flap.serviceLow, svcErr),
		highFlap:           parseFloatDir(blk, "high_flap_threshold", b.flap.serviceHigh, svcErr),
		hasEHFlag:          blk.Directives["event_handler_enabled"].Value != "",
		ehFlagVal:          getBool(blk, "event_handler_enabled", true, svcErr),
		checkMods:          getAnyList(blk, "check_modulations", "checkmodulations"),
		resultMods:         getAnyList(blk, "result_modulations", "resultmodulations"),
		biMods:             mergeUniqueLists(getList(blk, "business_impact_modulations"), getList(blk, "criticity_modulations")),
		macroMods:          getAnyList(blk, "macro_modulations", "macromodulations"),
		triggers:           getList(blk, "triggers"),
		iconImage:          getStr(blk, "icon_image"),
		iconImageAlt:       getStr(blk, "icon_image_alt"),
		statusMapImage:     getStr(blk, "statusmap_image"),
		coords2D:           getStr(blk, "2d_coords"),
		pollerTag:          getStr(blk, "poller_tag"),
		reactionnerTag:     getStr(blk, "reactionner_tag"),
		obsessOver:         getBool(blk, "obsess_over_service", getBool(blk, "obsess_over", true, svcErr), svcErr),
		processPerfData:    processPerfData(blk, svcErr),
		retainStatusInfo:   getBoolPtr(blk, "retain_status_information", svcErr),
		retainNonStatus:    getBoolPtr(blk, "retain_nonstatus_information", svcErr),
		escalations:        getList(blk, "escalations"),
		masters:            getRawList(blk, "service_dependencies"),
		labels:             getList(blk, "labels"),
		ignoresHost:        !getBool(blk, "host_dependency_enabled", true, svcErr),
		mergeHostContacts:  getBool(blk, "merge_host_contacts", false, svcErr),
		refusesContacts:    blk.refusesContacts,
		hasCheckTimeout:    getStr(blk, "check_timeout") != "",
		options:            b.objectOptions(blk, []string{"w", "c", "u"}, svcErr),
	}
}

func (b *objectBuilder) materializeServiceInstance(
	blk *RawBlock,
	tpl *serviceBlockTemplate,
	host *domain.Host,
	inst duplicateEntry,
	sgMemberSets map[string]map[domain.ServiceKey]struct{},
) {
	desc := applyDuplicateVars(tpl.rawDesc, inst)
	key := domain.ServiceKey{HostName: host.Name, Description: desc}
	if b.keepsFirst(key, blk) {
		return
	}
	b.serviceOrigins[key] = &serviceOrigin{blk: blk, order: definitionOrder(blk)}

	checkCmd := applyDuplicateVars(tpl.rawCheckCmd, inst)
	bpRuleExpr := applyDuplicateVars(tpl.rawBPRule, inst)
	checkCmd, bpRuleExpr = splitRuleCommand(checkCmd, bpRuleExpr)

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
		HostName:                   host.Name,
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
		NotificationInterval:       tpl.notifInterval,
		NotificationPeriod:         tpl.notifPeriod,
		NotificationOptions:        cloneStringSlice(tpl.notifOptions),
		FirstNotifDelay:            tpl.firstNotifDelay,
		Contacts:                   cloneStringSlice(tpl.blockContacts),
		ContactGroups:              cloneStringSlice(tpl.blockContactGroups),
		FlapDetectionEnabled:       tpl.flapEnabled,
		FlapDetectionOptions:       cloneStringSlice(tpl.flapOptions),
		StalkingOptions:            cloneStringSlice(tpl.stalkingOptions),
		InitialState:               tpl.initialState,
		LowFlapThreshold:           tpl.lowFlap,
		HighFlapThreshold:          tpl.highFlap,
		BusinessImpact:             domain.BusinessImpact(tpl.explicitBI).Clamp(),
		Importance:                 tpl.importance,
		Realm:                      tpl.blockRealm,
		SLATarget:                  tpl.slaTarget,
		SLAWarningMargin:           tpl.slaWarningMargin,
		SLAWindow:                  tpl.slaWindow,
		SLAPeriod:                  tpl.slaPeriod,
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
		Labels:                     cloneStringSlice(tpl.labels),
		IgnoresHost:                tpl.ignoresHost,
		ObjectOptions:              tpl.options,
	}
	b.applyCommandDefaults(checkCmd, &svc.PollerTag, !tpl.hasCheckTimeout, &svc.CheckTimeout)
	b.inheritFromHost(&svc, tpl, host)
	b.cfg.Services[key] = svc
	if escs := tpl.escalations; len(escs) > 0 {
		b.serviceEscalations[key] = escs
	} else if escs := b.hostEscalations[host.Name]; len(escs) > 0 {
		b.serviceEscalations[key] = escs
	}
	if len(tpl.masters) > 0 {
		masters := make([]string, len(tpl.masters))
		for i, m := range tpl.masters {
			masters[i] = applyDuplicateVars(m, inst)
		}
		b.serviceMasters[key] = masters
	}
	b.readRuleNotificationOptions(blk, key)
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

// inheritFromHost gives a service what it leaves to its host. Nagios does it for contacts and
// notifications, Shinken for the rest too.
func (b *objectBuilder) inheritFromHost(svc *domain.Service, tpl *serviceBlockTemplate, host *domain.Host) {
	if svc.Realm == "" {
		svc.Realm = host.Realm
	}
	if !tpl.hasExplicitBI {
		svc.BusinessImpact = host.BusinessImpact
	}
	switch {
	case tpl.mergeHostContacts:
		svc.Contacts = mergeUniqueLists(svc.Contacts, host.Contacts)
		svc.ContactGroups = mergeUniqueLists(svc.ContactGroups, host.ContactGroups)
	case !tpl.refusesContacts:
		if len(svc.Contacts) == 0 {
			svc.Contacts = cloneStringSlice(host.Contacts)
		}
		if len(svc.ContactGroups) == 0 {
			svc.ContactGroups = cloneStringSlice(host.ContactGroups)
		}
	}
	if !tpl.hasNotifInterval {
		svc.NotificationInterval = host.NotificationInterval
	}
	svc.NotificationPeriod = cmp.Or(svc.NotificationPeriod, host.NotificationPeriod, b.defaultTP)
	svc.CheckPeriod = cmp.Or(svc.CheckPeriod, host.CheckPeriod, b.defaultTP)
	svc.PollerTag = cmp.Or(svc.PollerTag, host.PollerTag)
	svc.ReactionnerTag = cmp.Or(svc.ReactionnerTag, host.ReactionnerTag)
	svc.MaintenancePeriod = cmp.Or(svc.MaintenancePeriod, host.MaintenancePeriod)
	if len(svc.ResultModulations) == 0 {
		svc.ResultModulations = cloneStringSlice(host.ResultModulations)
	}
	if len(svc.BIModulations) == 0 && !tpl.hasExplicitBI {
		svc.BIModulations = cloneStringSlice(host.BIModulations)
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

// knows reports whether name is a host or a host template.
func (idx *hostTargetIndex) knows(name string) bool {
	_, ok := idx.cfg.Hosts[name]
	return ok || idx.cfg.HostTemplates[name] || hasGlobPattern(name)
}

// hostsUsing returns the hosts that use the templates of a list or an expression.
func (idx *hostTargetIndex) hostsUsing(raw string) ([]string, error) {
	resolve := func(name string) []string {
		if name == "*" {
			return idx.allHosts
		}
		return idx.hostsByTemplate[name]
	}
	if !isTargetExpression(raw) && !strings.ContainsRune(raw, '!') {
		if names := splitList(raw); len(names) == 1 {
			return resolve(names[0]), nil
		}
	}
	set, negated, err := evalTargetExpression(raw, resolve)
	if negated {
		return nil, err
	}
	return slices.Sorted(maps.Keys(set)), err
}

// expandTargets returns the hosts that host_name and hostgroup_name stand for, whether they are
// lists or expressions.
func (b *objectBuilder) expandTargets(obj string, blk *RawBlock) []string {
	return b.expandHosts(obj, blk, "host_name", "hostgroup_name", "hostgroups")
}

func (b *objectBuilder) expandHosts(obj string, blk *RawBlock, hostKey string, groupKeys ...string) []string {
	idx := b.targetIdx
	rawHosts := getStr(blk, hostKey)
	var rawGroups []string
	expression := isTargetExpression(rawHosts)
	for _, k := range groupKeys {
		if raw := getStr(blk, k); raw != "" {
			rawGroups = append(rawGroups, raw)
			expression = expression || isTargetExpression(raw)
		}
	}
	groups := strings.Join(rawGroups, ",")
	if !expression || idx.useRegexp || idx.useTrueRegexp {
		return idx.expand(splitList(rawHosts), mergeUniqueLists(splitList(groups), nil))
	}
	union, left := stringSet{}, stringSet{}
	for _, part := range []struct {
		raw     string
		resolve func(name string) []string
	}{
		{rawHosts, func(name string) []string { return idx.expand([]string{name}, nil) }},
		{groups, func(name string) []string {
			if name == "*" {
				return idx.allHosts
			}
			return idx.expand(nil, []string{name})
		}},
	} {
		if part.raw == "" {
			continue
		}
		set, negated, err := evalTargetExpression(part.raw, part.resolve)
		if err != nil {
			b.addErr(obj, blk, err.Error())
			return nil
		}
		if negated {
			maps.Copy(left, set)
		} else {
			maps.Copy(union, set)
		}
	}
	for h := range left {
		delete(union, h)
	}
	return slices.Sorted(maps.Keys(union))
}

// targetNames returns the names that lists or expressions hold.
func targetNames(items []string) []string {
	var out []string
	for _, item := range items {
		for name := range strings.FieldsFuncSeq(item, func(r rune) bool { return strings.ContainsRune("&|()!+", r) }) {
			if name = strings.TrimSpace(name); name != "" && name != "*" {
				out = append(out, name)
			}
		}
	}
	return out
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
// defaultValue is for the entries without any value.
func parseDuplicateForeach(raw, defaultValue string) []duplicateEntry {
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
		if len(entry.Values) == 0 && defaultValue != "" {
			entry.Value, entry.Values = defaultValue, []string{defaultValue}
			if _, values, ok := parseShinkenValues(defaultValue); ok {
				entry.Value, entry.Values = values[0], values
			}
		}
		for _, key := range expandKeyRanges(entry.Key) {
			entry.Key = key
			out = append(out, entry)
		}
	}
	return out
}

// withoutKeys removes the entries whose key is in a list.
func withoutKeys(entries []duplicateEntry, list string) []duplicateEntry {
	except := make(map[string]bool)
	for _, e := range parseDuplicateForeach(list, "") {
		except[e.Key] = true
	}
	return slices.DeleteFunc(entries, func(e duplicateEntry) bool { return except[e.Key] })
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
