// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"uuid"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/store"
)

// CollectedAsset represents one host or contact discovered by an external collector source.
type CollectedAsset struct {
	Kind       string            `json:"kind,omitempty"` // "host" (default) | "contact"
	ExternalID string            `json:"external_id,omitempty"`
	HostName   string            `json:"host_name"`
	Alias      string            `json:"alias,omitempty"`
	Address    string            `json:"address"`
	Email      string            `json:"email,omitempty"`
	Pager      string            `json:"pager,omitempty"`
	OS         string            `json:"os,omitempty"`
	Folder     string            `json:"folder,omitempty"`
	Realm      string            `json:"realm,omitempty"`
	Banner     string            `json:"banner,omitempty"`
	OpenPorts  []int             `json:"open_ports,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Tags       []string          `json:"tags,omitempty"`
	Groups     []string          `json:"groups,omitempty"`
	Templates  []string          `json:"templates,omitempty"`
	Services   []string          `json:"services,omitempty"`
}

// Credentials holds secret authentication material loaded from env or file.
// Never log or serialize Credentials.
type Credentials struct {
	Username string
	Password string
	Token    string
	Raw      string
}

// SourceCollector fetches raw inventory assets from one configured source.
type SourceCollector interface {
	Collect(ctx context.Context, src domain.CollectorSource, creds Credentials) ([]CollectedAsset, error)
}

// Registry maps source_type strings to their concrete SourceCollector implementations.
type Registry struct {
	HTTPClient *http.Client
	Policy     netguard.Policy
	Custom     map[string]SourceCollector
}

// NewDefaultRegistry returns a Registry using strict SSRF-safe defaults.
func NewDefaultRegistry(policy netguard.Policy) *Registry {
	return &Registry{
		Policy: policy,
		Custom: make(map[string]SourceCollector),
	}
}

func (r *Registry) httpClient(insecure bool) *http.Client {
	if r != nil && r.HTTPClient != nil {
		return r.HTTPClient
	}
	pol := netguard.DefaultStrictPolicy()
	if r != nil && (r.Policy.AllowLoopback || r.Policy.AllowPrivate || len(r.Policy.AllowedCIDRs) > 0) {
		pol = r.Policy
	}
	tr := netguard.NewTransport(pol, insecure)
	return netguard.NewHTTPClientWithTransport(pol, tr, 30*time.Second)
}

// For returns the SourceCollector matching src.SourceType.
func (r *Registry) For(sourceType string) (SourceCollector, error) {
	st := strings.ToLower(strings.TrimSpace(sourceType))
	if r != nil && r.Custom != nil {
		if c, ok := r.Custom[st]; ok {
			return c, nil
		}
	}
	switch st {
	case "vmware":
		return &vmwareCollector{reg: r}, nil
	case "aws", "azure", "gcp", "ovh", "scaleway":
		return &cloudCollector{reg: r, provider: st}, nil
	case "kubernetes":
		return &kubernetesCollector{reg: r}, nil
	case "csv":
		return &csvCollector{reg: r}, nil
	case "http_json":
		return &httpJSONCollector{reg: r}, nil
	case "network":
		return &networkCollector{reg: r}, nil
	case "ldap":
		return &ldapInventoryCollector{reg: r}, nil
	default:
		return nil, fmt.Errorf("unsupported collector source_type %q", sourceType)
	}
}

// LoadCredentials reads credentials referenced by CredentialsEnv or CredentialsFile.
func LoadCredentials(src domain.CollectorSource) (Credentials, error) {
	var raw string
	if envName := strings.TrimSpace(src.CredentialsEnv); envName != "" {
		raw = strings.TrimSpace(os.Getenv(envName))
	}
	if raw == "" && strings.TrimSpace(src.CredentialsFile) != "" {
		b, err := os.ReadFile(strings.TrimSpace(src.CredentialsFile)) // #nosec G304 -- operator-configured credentials_file path
		if err != nil {
			return Credentials{}, fmt.Errorf("read credentials_file: %w", err)
		}
		raw = strings.TrimSpace(string(b))
	}
	if raw == "" {
		return Credentials{}, nil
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
			return creds, nil
		}
	}
	if u, p, ok := strings.Cut(raw, ":"); ok {
		creds.Username = u
		creds.Password = p
	} else {
		creds.Token = raw
	}
	return creds, nil
}

// SyncOutcome summarizes a single scheduled or manual source synchronization run.
type SyncOutcome struct {
	Run           store.CollectorRun `json:"run"`
	AddedAssets   []string           `json:"added_assets"`
	ChangedAssets []string           `json:"changed_assets"`
	MissingAssets []string           `json:"missing_assets"`
	ProposedPath  string             `json:"proposed_path,omitempty"`
	ProposedCfg   string             `json:"proposed_cfg,omitempty"`
	Diff          string             `json:"diff,omitempty"`
	Draft         *store.ConfigDraft `json:"draft,omitempty"`
}

// SyncSource executes one collector source, matches discovered assets against
// existing configuration files by stable identity (_EXTERNAL_ID / host_name / address),
// applies discovery rules (ports, banner, OS, labels, folder, host_pattern),
// flags disappeared assets WITHOUT auto-deleting them, and prepares a Lot 4
// ConfigDraft when additions or changes are found.
func SyncSource(
	ctx context.Context,
	src domain.CollectorSource,
	collector SourceCollector,
	currentFiles map[string]string,
	allRules []domain.DiscoveryRule,
	author string,
) (SyncOutcome, error) {
	started := time.Now().UTC()
	runID := "crun-" + uuid.New().String()

	creds, credErr := LoadCredentials(src)
	if credErr != nil {
		run := store.CollectorRun{
			ID: runID, SourceName: src.Name, SourceType: src.SourceType,
			Status: "error", ErrorMessage: credErr.Error(),
			StartedAt: started, CompletedAt: time.Now().UTC(),
		}
		return SyncOutcome{Run: run}, credErr
	}

	// Safety Guarantee #1: On collector failure, return error status with ZERO deletions and ZERO draft changes.
	assets, err := collector.Collect(ctx, src, creds)
	if err != nil {
		run := store.CollectorRun{
			ID: runID, SourceName: src.Name, SourceType: src.SourceType,
			Status: "error", ErrorMessage: err.Error(),
			StartedAt: started, CompletedAt: time.Now().UTC(),
		}
		return SyncOutcome{Run: run}, err
	}

	// Filter rules if the source restricts which rules apply.
	rules := filterSourceRules(allRules, src.Rules)

	outPath := strings.TrimSpace(src.OutputFile)
	if outPath == "" {
		outPath = "sources/" + src.Name + ".cfg"
	}
	prevContent := currentFiles[outPath]

	// Parse existing configuration to index known hosts & contacts across ALL files,
	// plus those specifically managed in outPath so we detect disappearances safely.
	existingByExtID := make(map[string]*config.RawBlock)
	existingByHost := make(map[string]*config.RawBlock)
	existingByAddr := make(map[string]*config.RawBlock)
	existingContacts := make(map[string]*config.RawBlock)
	managedHostsInOutFile := make(map[string]bool)

	if len(currentFiles) > 0 {
		if raw, pErr := config.ParseFiles(currentFiles); pErr == nil {
			for _, blk := range raw.Blocks {
				if blk.Type == "host" {
					hn := strings.TrimSpace(blk.Directives["host_name"].Value)
					addr := strings.TrimSpace(blk.Directives["address"].Value)
					ext := strings.TrimSpace(blk.Directives["_external_id"].Value)
					if ext != "" {
						existingByExtID[strings.ToLower(ext)] = blk
					}
					if hn != "" {
						existingByHost[strings.ToLower(hn)] = blk
						if blk.File == outPath {
							managedHostsInOutFile[strings.ToLower(hn)] = true
						}
					}
					if addr != "" {
						existingByAddr[strings.ToLower(addr)] = blk
					}
				} else if blk.Type == "contact" {
					cn := strings.TrimSpace(blk.Directives["contact_name"].Value)
					if cn != "" {
						existingContacts[strings.ToLower(cn)] = blk
					}
				}
			}
		}
	}

	nextContent := prevContent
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
				"contact_name": cname,
				"alias":        cleanCfgVal(firstNonEmpty(asset.Alias, cname)),
				"_SOURCE":      src.Name,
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
				dirs["_EXTERNAL_ID"] = cleanCfgVal(asset.ExternalID)
			}
			prevBlk := existingContacts[strings.ToLower(cname)]
			updated, _, upErr := config.UpsertBlock(nextContent, config.BlockKey{Type: "contact", Name: cname}, dirs, nil)
			if upErr == nil {
				if prevBlk == nil {
					added = append(added, "contact:"+cname)
					nextContent = updated
				} else if updated != nextContent {
					changed = append(changed, "contact:"+cname)
					nextContent = updated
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

		// Stable match order: _EXTERNAL_ID -> host_name -> address.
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

		// Apply discovery rules (including labels, folder, host_pattern, OS, ports, banner).
		matched := MatchRulesForAsset(asset, rules)
		templates := mergeUnique(asset.Templates, matched.Templates)
		groups := mergeUnique(asset.Groups, matched.HostGroups)
		realm := firstNonEmpty(matched.Realm, asset.Realm, src.Realm)

		dirs := map[string]string{
			"host_name": hostName,
			"address":   addr,
			"_SOURCE":   src.Name,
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
			dirs["_EXTERNAL_ID"] = cleanCfgVal(asset.ExternalID)
		}
		if asset.Folder != "" {
			dirs["_FOLDER"] = cleanCfgVal(asset.Folder)
		}
		if asset.OS != "" {
			dirs["_OS"] = cleanCfgVal(asset.OS)
		}
		labels := collectAssetLabels(asset)
		if len(labels) > 0 {
			dirs["labels"] = strings.Join(labels, ",")
		}

		updated, _, upErr := config.UpsertBlock(nextContent, config.BlockKey{Type: "host", Name: hostName}, dirs, nil)
		if upErr != nil {
			continue
		}
		if existing == nil {
			added = append(added, hostName)
			nextContent = updated
		} else if assetBlockChanged(existing, dirs) {
			changed = append(changed, hostName)
			nextContent = updated
		}
	}

	// Safety Guarantee #2: Disappeared hosts are NEVER auto-deleted; report them clearly!
	for managed := range managedHostsInOutFile {
		if !seenManagedHosts[managed] {
			missing = append(missing, managed)
		}
	}
	sort.Strings(added)
	sort.Strings(changed)
	sort.Strings(missing)

	diff := config.UnifiedDiff(outPath, prevContent, nextContent)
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
	if (len(added) > 0 || len(changed) > 0) && diff != "" {
		draftID = "draft-" + uuid.New().String()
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
			Author: author,
			Status: "draft",
			Changes: []store.ConfigDraftChange{{
				Path:            outPath,
				Action:          "upsert",
				Content:         nextContent,
				PreviousContent: prevContent,
				Summary:         fmt.Sprintf("Collector %s sync: %d added, %d changed, %d missing (not deleted)", src.Name, len(added), len(changed), len(missing)),
			}},
		}
	}

	run := store.CollectorRun{
		ID:           runID,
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
		CompletedAt:  time.Now().UTC(),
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

// RuleMatchResult accumulates templates, groups, services, and realm applied by discovery rules.
type RuleMatchResult struct {
	MatchedRules []string
	Templates    []string
	HostGroups   []string
	Services     []string
	Realm        string
}

// MatchRulesForAsset evaluates all Shinken discovery rules against a CollectedAsset,
// supporting ports, banners, OS, labels/tags, VMware/cloud folder, and host_pattern.
func MatchRulesForAsset(asset CollectedAsset, rules []domain.DiscoveryRule) RuleMatchResult {
	var out RuleMatchResult
	openPorts := make(map[int]bool, len(asset.OpenPorts))
	for _, p := range asset.OpenPorts {
		openPorts[p] = true
	}
	osLower := strings.ToLower(asset.OS)
	bannerLower := strings.ToLower(strings.TrimSpace(strings.Join([]string{asset.OS, asset.Banner, asset.Folder}, " ")))
	folderLower := strings.ToLower(asset.Folder)
	assetLabels := collectAssetLabels(asset)
	labelSet := make(map[string]bool, len(assetLabels))
	for _, l := range assetLabels {
		labelSet[strings.ToLower(l)] = true
	}

	for _, r := range rules {
		if len(r.MatchesPorts) > 0 {
			allPresent := true
			for _, p := range r.MatchesPorts {
				if !openPorts[p] {
					allPresent = false
					break
				}
			}
			if !allPresent {
				continue
			}
		}
		if r.OS != "" && !strings.Contains(osLower, strings.ToLower(strings.TrimSpace(r.OS))) {
			continue
		}
		if r.NotOS != "" && strings.Contains(osLower, strings.ToLower(strings.TrimSpace(r.NotOS))) {
			continue
		}
		if r.MatchesBanner != "" {
			if re, err := regexp.Compile("(?i)" + r.MatchesBanner); err == nil {
				if !re.MatchString(bannerLower) {
					continue
				}
			} else if !strings.Contains(bannerLower, strings.ToLower(r.MatchesBanner)) {
				continue
			}
		}
		if r.MatchesFolder != "" {
			wantFolder := strings.ToLower(strings.TrimSpace(r.MatchesFolder))
			if ok, mErr := path.Match(wantFolder, folderLower); (mErr != nil || !ok) && !strings.Contains(folderLower, wantFolder) {
				continue
			}
		}
		if r.HostPattern != "" {
			pat := strings.TrimSpace(r.HostPattern)
			matchedHost := false
			if ok, mErr := path.Match(strings.ToLower(pat), strings.ToLower(asset.HostName)); mErr == nil && ok {
				matchedHost = true
			} else if re, err := regexp.Compile("(?i)" + pat); err == nil && re.MatchString(asset.HostName) {
				matchedHost = true
			}
			if !matchedHost {
				continue
			}
		}
		if len(r.MatchesLabels) > 0 {
			okAll := true
			for _, want := range r.MatchesLabels {
				if !labelSet[strings.ToLower(strings.TrimSpace(want))] {
					okAll = false
					break
				}
			}
			if !okAll {
				continue
			}
		}

		out.MatchedRules = append(out.MatchedRules, r.Name)
		if r.HostTemplate != "" {
			out.Templates = append(out.Templates, r.HostTemplate)
		}
		out.Templates = append(out.Templates, r.UseTemplates...)
		out.HostGroups = append(out.HostGroups, r.AddHostGroups...)
		out.Services = append(out.Services, r.AddServices...)
		if out.Realm == "" && r.Realm != "" {
			out.Realm = r.Realm
		}
	}

	out.Templates = mergeUnique(out.Templates, nil)
	out.HostGroups = mergeUnique(out.HostGroups, nil)
	out.Services = mergeUnique(out.Services, nil)
	return out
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

func assetBlockChanged(existing *config.RawBlock, desired map[string]string) bool {
	for k, v := range desired {
		cur := strings.TrimSpace(existing.Directives[strings.ToLower(k)].Value)
		if cur != strings.TrimSpace(v) {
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

func cleanCfgVal(s string) string {
	repl := strings.NewReplacer("\r", "", "\n", " ", ";", "", "#", "", "{", "", "}", "")
	return strings.TrimSpace(repl.Replace(s))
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
