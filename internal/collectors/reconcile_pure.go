// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/discovery"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

// ReconcileInput holds every deterministic input needed to reconcile collected
// assets against the current configuration files with zero I/O, zero clocks,
// and zero random UUID generation.
type ReconcileInput struct {
	Source       domain.CollectorSource
	Assets       []CollectedAsset
	CurrentFiles map[string]string
	AllRules     []domain.DiscoveryRule
	Author       string
	RunID        string
	DraftID      string
	StartedAt    time.Time
	CompletedAt  time.Time
}

// DraftSaveDecision summarizes the pure decision for persisting a proposed
// collector draft against existing open drafts of the same source.
type DraftSaveDecision struct {
	// ReuseExisting points to an existing open draft whose changes are identical
	// to the proposed draft; callers should reuse it without saving a new draft.
	ReuseExisting *store.ConfigDraft
	// SaveNew is true when the proposed draft should be persisted as a new draft.
	SaveNew bool
	// ToDiscard lists untouched open "draft" drafts belonging to the same source
	// that should be marked status="discarded" after saving the new draft.
	ToDiscard []store.ConfigDraft
}

// parseCredentialsText parses raw credentials text (JSON object, "user:pass", or token).
func parseCredentialsText(raw string) Credentials {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Credentials{}
	}
	creds := Credentials{Raw: raw}
	if strings.HasPrefix(raw, "{") {
		var obj struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Token    string `json:"token"`
		}
		if json.Unmarshal([]byte(raw), &obj) == nil {
			creds.Username = obj.Username
			creds.Password = obj.Password
			creds.Token = obj.Token
			return creds
		}
	}
	if u, p, ok := strings.Cut(raw, ":"); ok {
		creds.Username = u
		creds.Password = p
	} else {
		creds.Token = raw
	}
	return creds
}

// ReconcileAssets reconciles collected assets against in.CurrentFiles, applying
// discovery rules, flagging missing managed hosts without ever auto-deleting
// them, and assembling a Lot 4 ConfigDraft when additions or changes are found.
// in.CurrentFiles is never mutated.
func ReconcileAssets(in ReconcileInput) (SyncOutcome, error) {
	src := in.Source
	assets := in.Assets
	currentFiles := in.CurrentFiles
	started := in.StartedAt.UTC()
	completed := in.CompletedAt.UTC()
	if completed.IsZero() {
		completed = started
	}

	// Filter rules if the source restricts which rules apply, and precompile once per sync.
	rules := filterSourceRules(in.AllRules, src.Rules)
	ruleMatcher := discovery.CompileRules(rules)

	outPath := strings.TrimSpace(src.OutputFile)
	if outPath == "" {
		outPath = "sources/" + src.Name + ".cfg"
	}
	outPath = path.Clean(strings.ReplaceAll(outPath, "\\", "/"))

	// Parse existing configuration to index known hosts & contacts across ALL files,
	// plus those specifically managed in outPath so we detect disappearances safely.
	existingByExtID := make(map[string]*config.RawBlock)
	existingByHost := make(map[string]*config.RawBlock)
	existingByAddr := make(map[string]*config.RawBlock)
	existingContacts := make(map[string]*config.RawBlock)
	managedHosts := make(map[string]bool)
	known := make(map[string]bool) // commands, templates of services, and services by host

	if len(currentFiles) > 0 {
		raw, pErr := config.ParseFiles(currentFiles)
		if pErr != nil {
			pErr = fmt.Errorf("read the current configuration: %w", pErr)
			run := store.CollectorRun{
				ID:           in.RunID,
				SourceName:   src.Name,
				SourceType:   src.SourceType,
				Status:       "error",
				ErrorMessage: pErr.Error(),
				AssetsSeen:   len(assets),
				StartedAt:    started,
				CompletedAt:  completed,
			}
			return SyncOutcome{Run: run}, pErr
		}
		for _, blk := range raw.Blocks {
			switch blk.Type {
			case "command":
				known[commandKey(blk.Directives["command_name"].Value)] = true
			case "service":
				if name := strings.TrimSpace(blk.Directives["name"].Value); name != "" {
					known[serviceTemplateKey(name)] = true
				}
				for _, hn := range strings.Split(blk.Directives["host_name"].Value, ",") {
					known[serviceKey(hn, blk.Directives["service_description"].Value)] = true
				}
			case "host":
				hn := strings.TrimSpace(blk.Directives["host_name"].Value)
				addr := strings.TrimSpace(blk.Directives["address"].Value)
				ext := directive(blk, config.VarExternalID)
				if ext != "" {
					existingByExtID[strings.ToLower(ext)] = blk
				}
				if hn != "" {
					existingByHost[strings.ToLower(hn)] = blk
					if ownedBySource(blk, src.Name, outPath) {
						managedHosts[strings.ToLower(hn)] = true
					}
				}
				if addr != "" {
					existingByAddr[strings.ToLower(addr)] = blk
				}
			case "contact":
				cn := strings.TrimSpace(blk.Directives["contact_name"].Value)
				if cn != "" {
					existingContacts[strings.ToLower(cn)] = blk
				}
			}
		}
	}

	next := make(map[string]string) // new content of the files that change
	upsert := func(file string, key config.BlockKey, dirs map[string]string) error {
		content, ok := next[file]
		if !ok {
			content = currentFiles[file]
		}
		updated, _, upErr := config.UpsertBlock(content, key, dirs, nil)
		if upErr == nil {
			next[file] = updated
		}
		return upErr
	}
	seenManagedHosts := make(map[string]bool)
	var added, changed, missing []string

	for _, asset := range assets {
		kind := strings.ToLower(strings.TrimSpace(asset.Kind))
		if kind == "" {
			kind = "host"
		}
		if kind == "contact" {
			cname := sanitizeCfgIdent(asset.HostName)
			if cname == "" {
				continue
			}
			dirs := map[string]string{
				"contact_name":   cname,
				"alias":          cleanCfgVal(firstNonEmpty(asset.Alias, cname)),
				config.VarSource: src.Name,
			}
			if asset.Email != "" {
				dirs["email"] = cleanCfgVal(asset.Email)
			}
			if asset.Pager != "" {
				dirs["pager"] = cleanCfgVal(asset.Pager)
			}
			if len(asset.Groups) > 0 {
				dirs["contactgroups"] = strings.Join(cleanIdentList(asset.Groups), ",")
			}
			if asset.ExternalID != "" {
				dirs[config.VarExternalID] = cleanCfgVal(asset.ExternalID)
			}
			prevBlk := existingContacts[strings.ToLower(cname)]
			if prevBlk != nil && (!ownedBySource(prevBlk, src.Name, outPath) || !assetBlockChanged(prevBlk, dirs)) {
				continue
			}
			file := outPath
			if prevBlk != nil {
				file = prevBlk.File
			}
			if upsert(file, config.BlockKey{Type: "contact", Name: cname}, dirs) == nil {
				if prevBlk == nil {
					added = append(added, "contact:"+cname)
				} else {
					changed = append(changed, "contact:"+cname)
				}
			}
			continue
		}

		// Host asset synchronization.
		hostName := sanitizeCfgIdent(asset.HostName)
		addr := cleanCfgVal(asset.Address)
		if hostName == "" {
			hostName = sanitizeCfgIdent(addr)
		}
		if addr == "" {
			addr = hostName
		}
		if hostName == "" {
			continue
		}

		// Stable match order: external ID -> host_name -> address.
		var existing *config.RawBlock
		if asset.ExternalID != "" {
			existing = existingByExtID[strings.ToLower(asset.ExternalID)]
		}
		if existing == nil {
			existing = existingByHost[strings.ToLower(hostName)]
		}
		if existing == nil && addr != "" {
			existing = existingByAddr[strings.ToLower(addr)]
		}
		if existing != nil {
			if existingName := strings.TrimSpace(existing.Directives["host_name"].Value); existingName != "" {
				hostName = existingName
			}
		}
		seenManagedHosts[strings.ToLower(hostName)] = true
		if existing != nil && !ownedBySource(existing, src.Name, outPath) {
			continue // someone else wrote it, maybe in another file: a second definition would break the configuration
		}

		// Apply discovery rules (including labels, folder, host_pattern, OS, ports, banner).
		matched := matchRulesWithMatcher(asset, ruleMatcher)
		templates := mergeUnique(asset.Templates, matched.Templates)
		groups := mergeUnique(asset.Groups, matched.HostGroups)
		realm := firstNonEmpty(matched.Realm, asset.Realm, src.Realm)

		dirs := map[string]string{
			"host_name":      hostName,
			"address":        addr,
			config.VarSource: src.Name,
		}
		if asset.Alias != "" {
			dirs["alias"] = cleanCfgVal(asset.Alias)
		}
		if len(templates) > 0 {
			dirs["use"] = strings.Join(cleanIdentList(templates), ",")
		}
		if len(groups) > 0 {
			dirs["hostgroups"] = strings.Join(cleanIdentList(groups), ",")
		}
		if realm != "" {
			dirs["realm"] = cleanCfgVal(realm)
		}
		if asset.ExternalID != "" {
			dirs[config.VarExternalID] = cleanCfgVal(asset.ExternalID)
		}
		if asset.Folder != "" {
			dirs[config.VarFolder] = cleanCfgVal(asset.Folder)
		}
		if asset.OS != "" {
			dirs["_OS"] = cleanCfgVal(asset.OS)
		}
		labels := collectAssetLabels(asset)
		if len(labels) > 0 {
			dirs["labels"] = strings.Join(labels, ",")
		}

		key := config.BlockKey{Type: "host", Name: hostName}
		if existing != nil {
			if assetBlockChanged(existing, dirs) && upsert(existing.File, key, dirs) == nil {
				changed = append(changed, hostName)
			}
			continue
		}
		if upsert(outPath, key, dirs) != nil {
			continue
		}
		added = append(added, hostName)
		for _, svc := range mergeUnique(asset.Services, matched.Services) {
			addService(upsert, outPath, src.Name, hostName, cleanCfgVal(svc), asset.OpenPorts, known)
		}
	}

	// Safety Guarantee #2: Disappeared hosts are NEVER auto-deleted; report them clearly!
	for managed := range managedHosts {
		if !seenManagedHosts[managed] {
			missing = append(missing, managed)
		}
	}
	sort.Strings(added)
	sort.Strings(changed)
	sort.Strings(missing)

	var changes []store.ConfigDraftChange
	var diffs strings.Builder
	for _, file := range slices.Sorted(maps.Keys(next)) {
		prevContent, exists := currentFiles[file]
		diff := config.UnifiedDiff(file, prevContent, next[file])
		if diff == "" {
			continue
		}
		diffs.WriteString(diff)
		changes = append(changes, store.ConfigDraftChange{
			Path:            file,
			Action:          "upsert",
			Content:         next[file],
			PreviousContent: prevContent,
			ExpectedSHA256:  expectedSHA(prevContent, exists),
			Summary:         fmt.Sprintf("Collector %s sync: %d added, %d changed, %d missing (not deleted)", src.Name, len(added), len(changed), len(missing)),
		})
	}
	diff := diffs.String()
	nextContent, ok := next[outPath]
	if !ok {
		nextContent = currentFiles[outPath]
	}
	detailsBytes, marshalErr := json.Marshal(map[string]any{
		"added":       added,
		"changed":     changed,
		"missing":     missing,
		"output_file": outPath,
	})
	if marshalErr != nil {
		detailsBytes = []byte(`{}`)
	}

	var draft *store.ConfigDraft
	draftID := ""
	if len(changes) > 0 {
		draftID = in.DraftID
		author := in.Author
		if author == "" {
			author = "collector:" + src.Name
		}
		draft = &store.ConfigDraft{
			ID:    draftID,
			Title: fmt.Sprintf("Sync source %s (+%d / ~%d)", src.Name, len(added), len(changed)),
			Description: fmt.Sprintf(
				"Automated proposal from collector %s (%s). Missing assets (%d) are flagged only and never auto-deleted.",
				src.Name, src.SourceType, len(missing),
			),
			Author:  author,
			Status:  "draft",
			Changes: changes,
		}
	}

	run := store.CollectorRun{
		ID:           in.RunID,
		SourceName:   src.Name,
		SourceType:   src.SourceType,
		Status:       "ok",
		AssetsSeen:   len(assets),
		AddedCount:   len(added),
		ChangedCount: len(changed),
		MissingCount: len(missing),
		DraftID:      draftID,
		Details:      detailsBytes,
		StartedAt:    started,
		CompletedAt:  completed,
	}

	return SyncOutcome{
		Run:           run,
		AddedAssets:   nonNilStrings(added),
		ChangedAssets: nonNilStrings(changed),
		MissingAssets: nonNilStrings(missing),
		ProposedPath:  outPath,
		ProposedCfg:   nextContent,
		Diff:          diff,
		Draft:         draft,
	}, nil
}

// PlanDraftSave decides whether a proposed collector draft duplicates an existing
// open draft for sourceName (reusing it) or should be persisted as a new draft
// while discarding untouched previous open drafts of the same source.
//
// Drafts that are already pending review or that have been edited by a user
// (UpdatedAt - CreatedAt >= 1s) are preserved.
func PlanDraftSave(sourceName string, proposed store.ConfigDraft, openDrafts []store.ConfigDraft) DraftSaveDecision {
	prefix := draftIDPrefix(sourceName)
	var toDiscard []store.ConfigDraft
	for i := range openDrafts {
		d := openDrafts[i]
		if d.Status != "draft" && d.Status != "pending_review" {
			continue
		}
		if !strings.HasPrefix(d.ID, prefix) {
			continue
		}
		if sameChanges(d.Changes, proposed.Changes) {
			cp := d
			return DraftSaveDecision{ReuseExisting: &cp}
		}
		if d.Status == "draft" && d.UpdatedAt.Sub(d.CreatedAt) < time.Second {
			toDiscard = append(toDiscard, d)
		}
	}
	return DraftSaveDecision{
		SaveNew:   true,
		ToDiscard: toDiscard,
	}
}

// draftIDPrefix starts the ID of every draft of a source. It is a checksum, because the name of a
// source may be long and may start like the name of another one.
func draftIDPrefix(sourceName string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(sourceName))))
	return "draft-src-" + hex.EncodeToString(sum[:6]) + "-"
}

func sameChanges(a, b []store.ConfigDraftChange) bool {
	return slices.EqualFunc(a, b, func(x, y store.ConfigDraftChange) bool {
		return x.Path == y.Path && x.Action == y.Action && x.Content == y.Content && x.ExpectedSHA256 == y.ExpectedSHA256
	})
}

// expectedSHA makes the Arbiter refuse a change when the file is no longer the one the run has read.
func expectedSHA(content string, exists bool) string {
	if !exists {
		return rpc.NoFileSHA256
	}
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// ownedBySource reports whether the source may change this object: it wrote it, or the object is in
// the file of the source and names no other one.
func ownedBySource(blk *config.RawBlock, sourceName, outPath string) bool {
	if owner := directive(blk, config.VarSource); owner != "" {
		return strings.EqualFold(owner, sourceName)
	}
	return blk.File == outPath
}

func commandKey(name string) string {
	return "command\x00" + strings.TrimSpace(name)
}

func serviceTemplateKey(name string) string {
	return "template\x00" + strings.TrimSpace(name)
}

func serviceKey(host, desc string) string {
	return "service\x00" + strings.ToLower(strings.TrimSpace(host)) + "\x00" + strings.TrimSpace(desc)
}

// addService adds a service that a discovery rule asks for on a new host, with the command it needs
// when the configuration does not have it.
func addService(
	upsert func(file string, key config.BlockKey, dirs map[string]string) error,
	file, sourceName, hostName, desc string, openPorts []int, known map[string]bool,
) {
	if desc == "" || known[serviceKey(hostName, desc)] {
		return
	}
	check := discovery.SuggestCheckCommand(desc, openPorts, 0)
	name, _, _ := strings.Cut(check, "!")
	if !known[commandKey(name)] {
		if upsert(file, config.BlockKey{Type: "command", Name: name}, map[string]string{
			"command_name": name,
			"command_line": discovery.CommandLineFor(name),
		}) != nil {
			return
		}
		known[commandKey(name)] = true
	}
	dirs := map[string]string{
		"host_name":           hostName,
		"service_description": desc,
		"check_command":       check,
		config.VarSource:      sourceName,
	}
	if known[serviceTemplateKey("generic-service")] {
		dirs["use"] = "generic-service"
	}
	if upsert(file, config.BlockKey{Type: "service", HostName: hostName, ServiceDesc: desc}, dirs) == nil {
		known[serviceKey(hostName, desc)] = true
	}
}

// RuleMatchResult accumulates templates, groups, services, and realm applied by discovery rules.
type RuleMatchResult struct {
	MatchedRules []string
	Templates    []string
	HostGroups   []string
	Services     []string
	Realm        string
}

// MatchRulesForAsset evaluates all Shinken discovery rules against a CollectedAsset
// using the unified discovery.RuleMatcher (OR port semantics, precompiled regexes,
// PortsPattern, IsUp, CreationType, OS, NotOS, banner, labels/tags, folder, and host_pattern).
func MatchRulesForAsset(asset CollectedAsset, rules []domain.DiscoveryRule) RuleMatchResult {
	return matchRulesWithMatcher(asset, discovery.CompileRules(rules))
}

func matchRulesWithMatcher(asset CollectedAsset, matcher *discovery.RuleMatcher) RuleMatchResult {
	isUp := true
	banner := strings.TrimSpace(strings.Join([]string{asset.OS, asset.Banner, asset.Folder}, " "))
	m := matcher.Match(discovery.RuleTarget{
		HostName:  asset.HostName,
		OS:        asset.OS,
		Banner:    banner,
		Folder:    asset.Folder,
		OpenPorts: asset.OpenPorts,
		Labels:    collectAssetLabels(asset),
		IsUp:      &isUp,
	})
	return RuleMatchResult{
		MatchedRules: m.MatchedRules,
		Templates:    m.Templates,
		HostGroups:   m.HostGroups,
		Services:     m.Services,
		Realm:        m.Realm,
	}
}

func filterSourceRules(all []domain.DiscoveryRule, allow []string) []domain.DiscoveryRule {
	if len(allow) == 0 {
		return all
	}
	want := make(map[string]bool, len(allow))
	for _, a := range allow {
		want[strings.ToLower(strings.TrimSpace(a))] = true
	}
	var out []domain.DiscoveryRule
	for _, r := range all {
		if want[strings.ToLower(r.Name)] {
			out = append(out, r)
		}
	}
	return out
}

// directive returns the value of a directive. The parser keeps the case of custom variables.
func directive(blk *config.RawBlock, name string) string {
	if d, ok := blk.Directives[name]; ok {
		return strings.TrimSpace(d.Value)
	}
	for k, d := range blk.Directives {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(d.Value)
		}
	}
	return ""
}

func assetBlockChanged(existing *config.RawBlock, desired map[string]string) bool {
	for k, v := range desired {
		if v = strings.TrimSpace(v); v != "" && directive(existing, k) != v {
			return true
		}
	}
	return false
}

func collectAssetLabels(asset CollectedAsset) []string {
	var out []string
	for k, v := range asset.Labels {
		k = cleanCfgVal(k)
		v = cleanCfgVal(v)
		if k != "" && v != "" {
			out = append(out, k+"="+v)
		}
	}
	for _, t := range asset.Tags {
		t = cleanCfgVal(t)
		if t != "" {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func mergeUnique(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func cleanIdentList(in []string) []string {
	var out []string
	for _, s := range in {
		if c := sanitizeCfgIdent(s); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func sanitizeCfgIdent(s string) string {
	s = strings.TrimSpace(s)
	var sb strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			sb.WriteRune(r)
		} else if r == ' ' || r == '/' || r == ':' {
			sb.WriteByte('-')
		}
	}
	return strings.Trim(sb.String(), "-")
}

var cfgValReplacer = strings.NewReplacer("\r", "", "\n", " ", ";", "", "#", "", "{", "", "}", "", `\`, "")

func cleanCfgVal(s string) string {
	cleaned := strings.TrimSpace(cfgValReplacer.Replace(s))
	return strings.ReplaceAll(cleaned, "$", "$$")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
