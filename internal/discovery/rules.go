// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
)

const maxRulePatternLen = 256

// RuleTarget describes a discovered host or collected inventory asset to evaluate
// against compiled Shinken/Fushinban discovery rules.
type RuleTarget struct {
	HostName  string
	OS        string // explicit OS string; when empty, inferred from OpenPorts + Banner
	Banner    string
	Folder    string
	OpenPorts []int
	Labels    []string
	IsUp      *bool // when nil, inferred as len(OpenPorts) > 0
}

// RuleMatch summarizes the templates, groups, services, and realm applied by matching rules.
type RuleMatch struct {
	MatchedRules []string
	HostTemplate string   // first matched host template (or comma-joined UseTemplates)
	Templates    []string // all deduplicated templates (HostTemplate + UseTemplates)
	HostGroups   []string
	Services     []string
	Realm        string
}

type compiledDiscoveryRule struct {
	rule          domain.DiscoveryRule
	osLower       string
	notOSLower    string
	bannerLower   string
	bannerRe      *regexp.Regexp
	portsRe       *regexp.Regexp
	folderLower   string
	hostGlobLower string
	hostRe        *regexp.Regexp
	labelsLower   []string
	isServiceOnly bool
}

// RuleMatcher holds precompiled discovery rules for repeated matching across many
// scanned hosts or collected inventory assets.
type RuleMatcher struct {
	rules []compiledDiscoveryRule
}

// CompileRules compiles discovery rules once with bounded regex pattern lengths.
// Rules with invalid PortsPattern regexes are skipped cleanly.
func CompileRules(rules []domain.DiscoveryRule) *RuleMatcher {
	if len(rules) == 0 {
		return &RuleMatcher{}
	}
	compiled := make([]compiledDiscoveryRule, 0, len(rules))
	for _, rule := range rules {
		wantOS := strings.TrimSpace(rule.OS)
		wantNotOS := strings.TrimSpace(rule.NotOS)
		wantBanner := strings.TrimSpace(rule.MatchesBanner)
		wantFolder := strings.TrimSpace(rule.MatchesFolder)
		wantHost := strings.TrimSpace(rule.HostPattern)
		if len(rule.MatchesPorts) == 0 && rule.PortsPattern == "" &&
			wantOS == "" && wantNotOS == "" && wantBanner == "" &&
			wantFolder == "" && wantHost == "" && len(rule.MatchesLabels) == 0 &&
			rule.IsUp == nil && strings.TrimSpace(rule.CreationType) == "" {
			continue
		}
		cr := compiledDiscoveryRule{
			rule:          rule,
			osLower:       strings.ToLower(wantOS),
			notOSLower:    strings.ToLower(wantNotOS),
			bannerLower:   strings.ToLower(wantBanner),
			folderLower:   strings.ToLower(wantFolder),
			hostGlobLower: strings.ToLower(wantHost),
			isServiceOnly: strings.EqualFold(strings.TrimSpace(rule.CreationType), "service"),
		}
		if wantBanner != "" && len(wantBanner) <= maxRulePatternLen {
			if re, err := regexp.Compile("(?i)" + wantBanner); err == nil {
				cr.bannerRe = re
			}
		}
		if rule.PortsPattern != "" {
			if len(rule.PortsPattern) > maxRulePatternLen {
				continue
			}
			re, err := regexp.Compile(rule.PortsPattern)
			if err != nil {
				continue // refused by configuration validator
			}
			cr.portsRe = re
		}
		if wantHost != "" && len(wantHost) <= maxRulePatternLen {
			if re, err := regexp.Compile("(?i)" + wantHost); err == nil {
				cr.hostRe = re
			}
		}
		if len(rule.MatchesLabels) > 0 {
			cr.labelsLower = make([]string, 0, len(rule.MatchesLabels))
			for _, lbl := range rule.MatchesLabels {
				if s := strings.ToLower(strings.TrimSpace(lbl)); s != "" {
					cr.labelsLower = append(cr.labelsLower, s)
				}
			}
		}
		compiled = append(compiled, cr)
	}
	return &RuleMatcher{rules: compiled}
}

// Match evaluates all compiled discovery rules against target using consistent
// OR semantics for MatchesPorts, precompiled regexes for PortsPattern/MatchesBanner/HostPattern,
// and full support for OS, NotOS, IsUp, MatchesFolder, MatchesLabels, and CreationType.
func (m *RuleMatcher) Match(target RuleTarget) RuleMatch {
	var out RuleMatch
	if m == nil || len(m.rules) == 0 {
		return out
	}

	openSet := make(map[int]bool, len(target.OpenPorts))
	for _, p := range target.OpenPorts {
		openSet[p] = true
	}

	var bannerLower string
	if target.Banner != "" {
		bannerLower = strings.ToLower(target.Banner)
	}
	detectedOS := strings.ToLower(strings.TrimSpace(target.OS))
	if detectedOS == "" {
		detectedOS = detectOSHeuristic(target.OpenPorts, target.Banner)
	}
	isUp := len(target.OpenPorts) > 0
	if target.IsUp != nil {
		isUp = *target.IsUp
	}
	folderLower := strings.ToLower(target.Folder)
	hostLower := strings.ToLower(target.HostName)

	var labelSet map[string]bool
	if len(target.Labels) > 0 {
		labelSet = make(map[string]bool, len(target.Labels))
		for _, l := range target.Labels {
			if s := strings.ToLower(strings.TrimSpace(l)); s != "" {
				labelSet[s] = true
			}
		}
	}

	seenRules := make(map[string]bool)
	seenTpls := make(map[string]bool)
	seenGroups := make(map[string]bool)
	seenSvcs := make(map[string]bool)

	addTemplate := func(tpl string) {
		ct := cleanDisplayText(tpl, 80)
		if ct != "" && !seenTpls[ct] {
			seenTpls[ct] = true
			out.Templates = append(out.Templates, ct)
		}
	}

	for i := range m.rules {
		cr := &m.rules[i]
		rule := &cr.rule
		if rule.IsUp != nil && *rule.IsUp != isUp {
			continue
		}
		if cr.osLower != "" {
			if detectedOS == "" || !strings.Contains(detectedOS, cr.osLower) {
				continue
			}
		}
		if cr.notOSLower != "" && strings.Contains(detectedOS, cr.notOSLower) {
			continue
		}
		if cr.portsRe != nil && !slices.ContainsFunc(target.OpenPorts, func(p int) bool {
			return cr.portsRe.MatchString(strconv.Itoa(p))
		}) {
			continue
		}
		if len(rule.MatchesPorts) > 0 {
			portMatched := false
			for _, p := range rule.MatchesPorts {
				if openSet[p] {
					portMatched = true
					break
				}
			}
			if !portMatched {
				continue
			}
		}
		if cr.bannerLower != "" {
			if !strings.Contains(bannerLower, cr.bannerLower) && (cr.bannerRe == nil || !cr.bannerRe.MatchString(target.Banner)) {
				continue
			}
		}
		if cr.folderLower != "" {
			if ok, mErr := path.Match(cr.folderLower, folderLower); (mErr != nil || !ok) && !strings.Contains(folderLower, cr.folderLower) {
				continue
			}
		}
		if cr.hostGlobLower != "" {
			matchedHost := false
			if ok, mErr := path.Match(cr.hostGlobLower, hostLower); mErr == nil && ok {
				matchedHost = true
			} else if cr.hostRe != nil && cr.hostRe.MatchString(target.HostName) {
				matchedHost = true
			}
			if !matchedHost {
				continue
			}
		}
		if len(cr.labelsLower) > 0 {
			okAll := true
			for _, want := range cr.labelsLower {
				if !labelSet[want] {
					okAll = false
					break
				}
			}
			if !okAll {
				continue
			}
		}

		if rule.Name != "" && !seenRules[rule.Name] {
			seenRules[rule.Name] = true
			out.MatchedRules = append(out.MatchedRules, rule.Name)
		}
		if cr.isServiceOnly {
			for _, svc := range rule.AddServices {
				svc = cleanDisplayText(svc, 80)
				if svc != "" && !seenSvcs[svc] {
					seenSvcs[svc] = true
					out.Services = append(out.Services, svc)
				}
			}
			continue
		}
		if rule.HostTemplate != "" {
			if out.HostTemplate == "" {
				out.HostTemplate = rule.HostTemplate
			}
			addTemplate(rule.HostTemplate)
		}
		if len(rule.UseTemplates) > 0 {
			var tpls []string
			for _, tpl := range rule.UseTemplates {
				ct := cleanDisplayText(tpl, 80)
				if ct != "" {
					tpls = append(tpls, ct)
					addTemplate(ct)
				}
			}
			if out.HostTemplate == "" && len(tpls) > 0 {
				out.HostTemplate = strings.Join(tpls, ",")
			}
		}
		for _, g := range rule.AddHostGroups {
			g = cleanDisplayText(g, 80)
			if g != "" && !seenGroups[g] {
				seenGroups[g] = true
				out.HostGroups = append(out.HostGroups, g)
			}
		}
		for _, svc := range rule.AddServices {
			svc = cleanDisplayText(svc, 80)
			if svc != "" && !seenSvcs[svc] {
				seenSvcs[svc] = true
				out.Services = append(out.Services, svc)
			}
		}
		if rule.Realm != "" && out.Realm == "" {
			out.Realm = cleanDisplayText(rule.Realm, 80)
		}
	}

	return out
}
