// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/discovery"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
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

const maxCredentialsFileBytes = 256 << 10 // 256 KiB

type registryProvider interface {
	registry() *Registry
}

// Registry maps source_type strings to their concrete SourceCollector implementations.
type Registry struct {
	HTTPClient     *http.Client
	Policy         netguard.Policy
	Custom         map[string]SourceCollector
	CredentialsDir string // root directory confining local credentials_file reads (fail-closed when empty)
	AllowedCSVDir  string // root directory confining local csv source file reads (fail-closed when empty)

	policySet         bool
	mu                sync.Mutex
	strictTransport   *http.Transport
	strictPolicy      netguard.Policy
	insecureTransport *http.Transport
	insecurePolicy    netguard.Policy
}

// NewDefaultRegistry returns a Registry using strict SSRF-safe defaults.
func NewDefaultRegistry(policy netguard.Policy) *Registry {
	return &Registry{
		Policy:    policy,
		Custom:    make(map[string]SourceCollector),
		policySet: true,
	}
}

func isZeroPolicy(p netguard.Policy) bool {
	return !p.AllowLoopback && !p.AllowPrivate && !p.AllowLinkLocal &&
		len(p.AllowedCIDRs) == 0 && len(p.DeniedCIDRs) == 0 &&
		len(p.AllowedSchemes) == 0 && !p.RequireHTTPS &&
		p.MaxRedirects == 0 && !p.DisableRedirects &&
		p.DialTimeout == 0 && p.KeepAlive == 0
}

func policyEqual(a, b netguard.Policy) bool {
	return a.AllowLoopback == b.AllowLoopback &&
		a.AllowPrivate == b.AllowPrivate &&
		a.AllowLinkLocal == b.AllowLinkLocal &&
		a.RequireHTTPS == b.RequireHTTPS &&
		a.MaxRedirects == b.MaxRedirects &&
		a.DisableRedirects == b.DisableRedirects &&
		a.DialTimeout == b.DialTimeout &&
		a.KeepAlive == b.KeepAlive &&
		slices.Equal(a.AllowedCIDRs, b.AllowedCIDRs) &&
		slices.Equal(a.DeniedCIDRs, b.DeniedCIDRs) &&
		slices.Equal(a.AllowedSchemes, b.AllowedSchemes)
}

func clonePolicy(p netguard.Policy) netguard.Policy {
	cp := p
	cp.AllowedCIDRs = slices.Clone(p.AllowedCIDRs)
	cp.DeniedCIDRs = slices.Clone(p.DeniedCIDRs)
	cp.AllowedSchemes = slices.Clone(p.AllowedSchemes)
	return cp
}

func (r *Registry) effectivePolicy() netguard.Policy {
	if r == nil {
		return netguard.DefaultStrictPolicy()
	}
	if r.policySet || !isZeroPolicy(r.Policy) {
		return r.Policy
	}
	return netguard.DefaultStrictPolicy()
}

func (r *Registry) sharedTransport(pol netguard.Policy, insecure bool) *http.Transport {
	if r == nil {
		return netguard.NewTransport(pol, insecure)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if insecure {
		if r.insecureTransport != nil && policyEqual(r.insecurePolicy, pol) {
			return r.insecureTransport
		}
		if r.insecureTransport != nil {
			r.insecureTransport.CloseIdleConnections()
		}
		r.insecureTransport = netguard.NewTransport(pol, true)
		r.insecurePolicy = clonePolicy(pol)
		return r.insecureTransport
	}
	if r.strictTransport != nil && policyEqual(r.strictPolicy, pol) {
		return r.strictTransport
	}
	if r.strictTransport != nil {
		r.strictTransport.CloseIdleConnections()
	}
	r.strictTransport = netguard.NewTransport(pol, false)
	r.strictPolicy = clonePolicy(pol)
	return r.strictTransport
}

// Close releases idle HTTP connections on pooled transports owned by the Registry.
func (r *Registry) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.strictTransport != nil {
		r.strictTransport.CloseIdleConnections()
	}
	if r.insecureTransport != nil {
		r.insecureTransport.CloseIdleConnections()
	}
}

func (r *Registry) httpClient(insecure bool) *http.Client {
	if r != nil && r.HTTPClient != nil {
		return r.HTTPClient
	}
	pol := r.effectivePolicy()
	tr := r.sharedTransport(pol, insecure)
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

func isUNCOrDevicePath(raw string) bool {
	if len(raw) < 2 {
		return false
	}
	return (raw[0] == '\\' || raw[0] == '/') && (raw[1] == '\\' || raw[1] == '/')
}

// readConfinedFile opens filePath strictly confined inside rootDir via os.OpenRoot,
// rejecting symlinks/traversals escaping rootDir and capping the read to maxBytes.
// Fails closed when rootDir is empty.
func readConfinedFile(rootDir, filePath string, maxBytes int64, kind string) ([]byte, error) {
	rootTrim := strings.TrimSpace(rootDir)
	if rootTrim == "" {
		return nil, fmt.Errorf("%s local file reads disabled: allowed root directory is not configured", kind)
	}
	rawPath := strings.TrimSpace(filePath)
	if rawPath == "" {
		return nil, fmt.Errorf("%s path is empty", kind)
	}
	if isUNCOrDevicePath(rawPath) {
		return nil, fmt.Errorf("%s path %q rejected: UNC or device path", kind, rawPath)
	}
	cleaned := filepath.FromSlash(rawPath)
	if isUNCOrDevicePath(cleaned) {
		return nil, fmt.Errorf("%s path %q rejected: UNC or device path", kind, rawPath)
	}

	rootAbs, err := filepath.Abs(rootTrim)
	if err != nil {
		return nil, fmt.Errorf("resolve %s root: %w", kind, err)
	}
	rootCanonical, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return nil, fmt.Errorf("resolve %s root: %w", kind, err)
	}
	rootCanonical = filepath.Clean(rootCanonical)

	var rel string
	if filepath.IsAbs(cleaned) {
		// Reject mismatched volume/drive letters up front before touching the filesystem.
		if vol := filepath.VolumeName(cleaned); !strings.EqualFold(vol, filepath.VolumeName(rootAbs)) &&
			!strings.EqualFold(vol, filepath.VolumeName(rootCanonical)) {
			return nil, fmt.Errorf("%s path %q escapes root directory %q", kind, rawPath, rootCanonical)
		}
		var rErr error
		rel, rErr = filepath.Rel(rootCanonical, filepath.Clean(cleaned))
		if rErr != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			rel, rErr = filepath.Rel(rootAbs, filepath.Clean(cleaned))
		}
		if rErr != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("%s path %q escapes root directory %q", kind, rawPath, rootCanonical)
		}
	} else {
		rel = filepath.Clean(cleaned)
		if rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("%s path %q escapes root directory %q", kind, rawPath, rootCanonical)
		}
	}

	root, err := os.OpenRoot(rootCanonical)
	if err != nil {
		return nil, fmt.Errorf("open %s root %q: %w", kind, rootCanonical, err)
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(rel)
	if err != nil {
		return nil, fmt.Errorf("open %s %q: %w", kind, rawPath, err)
	}
	defer func() { _ = f.Close() }()

	if info, statErr := f.Stat(); statErr == nil {
		if info.IsDir() {
			return nil, fmt.Errorf("%s path %q is a directory", kind, rawPath)
		}
		if info.Size() > maxBytes {
			return nil, fmt.Errorf("%s file %q exceeds maximum size of %d bytes", kind, rawPath, maxBytes)
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s %q: %w", kind, rawPath, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s file %q exceeds maximum size of %d bytes", kind, rawPath, maxBytes)
	}
	return data, nil
}

// LoadCredentials reads credentials referenced by CredentialsEnv or CredentialsFile.
// Local CredentialsFile reads fail closed unless a confined directory is supplied via
// LoadCredentialsInDir or Registry.LoadCredentials.
func LoadCredentials(src domain.CollectorSource) (Credentials, error) {
	return LoadCredentialsInDir(src, "")
}

// LoadCredentials reads credentials for src using r.CredentialsDir to confine CredentialsFile.
func (r *Registry) LoadCredentials(src domain.CollectorSource) (Credentials, error) {
	dir := ""
	if r != nil {
		dir = r.CredentialsDir
	}
	return LoadCredentialsInDir(src, dir)
}

// LoadCredentialsInDir reads credentials referenced by CredentialsEnv or CredentialsFile,
// confining any CredentialsFile path inside credentialsDir via os.OpenRoot (fail-closed if empty).
func LoadCredentialsInDir(src domain.CollectorSource, credentialsDir string) (Credentials, error) {
	var raw string
	if envName := strings.TrimSpace(src.CredentialsEnv); envName != "" {
		raw = strings.TrimSpace(os.Getenv(envName))
	}
	if raw == "" && strings.TrimSpace(src.CredentialsFile) != "" {
		b, err := readConfinedFile(credentialsDir, src.CredentialsFile, maxCredentialsFileBytes, "credentials_file")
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
//
// currentFiles must hold the whole configuration: a host that the run does not see there would be
// proposed a second time. Objects that the source did not write itself are never changed.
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

	credDir := ""
	if rp, ok := collector.(registryProvider); ok {
		if reg := rp.registry(); reg != nil {
			credDir = reg.CredentialsDir
		}
	}
	creds, credErr := LoadCredentialsInDir(src, credDir)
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

	// Filter rules if the source restricts which rules apply, and precompile once per sync.
	rules := filterSourceRules(allRules, src.Rules)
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
				ID: runID, SourceName: src.Name, SourceType: src.SourceType,
				Status: "error", ErrorMessage: pErr.Error(), AssetsSeen: len(assets),
				StartedAt: started, CompletedAt: time.Now().UTC(),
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
		draftID = draftIDPrefix(src.Name) + uuid.New().String()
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

// SaveDraft stores the draft of a run. A source that nobody reviews would otherwise pile up one
// draft per run, each of them older than the configuration. So a run that proposes what an open draft
// of the same source already proposes keeps that draft, and a draft that nobody touched gives way to
// the new one. A draft that someone edited or submitted stays: the checksums of its changes keep it
// from undoing what has been applied since.
func SaveDraft(ctx context.Context, st store.ConfigDraftStore, sourceName string, out *SyncOutcome) error {
	if out.Draft == nil {
		return nil
	}
	fail := func(err error) error {
		out.Draft, out.Run.DraftID = nil, ""
		return err
	}
	var replaced []store.ConfigDraft
	for _, status := range []string{"draft", "pending_review"} {
		open, err := st.ListConfigDrafts(ctx, "", status)
		if err != nil {
			return fail(err)
		}
		for _, d := range open {
			if !strings.HasPrefix(d.ID, draftIDPrefix(sourceName)) {
				continue
			}
			if sameChanges(d.Changes, out.Draft.Changes) {
				out.Draft, out.Run.DraftID = &d, d.ID
				return nil
			}
			if status == "draft" && d.UpdatedAt.Sub(d.CreatedAt) < time.Second {
				replaced = append(replaced, d)
			}
		}
	}
	saved, err := st.SaveConfigDraft(ctx, *out.Draft)
	if err != nil {
		return fail(err)
	}
	out.Draft = saved
	for _, d := range replaced {
		d.Status = "discarded"
		d.ReviewNote = "Replaced by " + saved.ID
		if _, err := st.SaveConfigDraft(ctx, d); err != nil {
			return fmt.Errorf("discard draft %s: %w", d.ID, err)
		}
	}
	return nil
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
