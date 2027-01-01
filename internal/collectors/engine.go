// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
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
	return parseCredentialsText(raw), nil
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

	outcome, rErr := ReconcileAssets(ReconcileInput{
		Source:       src,
		Assets:       assets,
		CurrentFiles: currentFiles,
		AllRules:     allRules,
		Author:       author,
		RunID:        runID,
		DraftID:      draftIDPrefix(src.Name) + uuid.New().String(),
		StartedAt:    started,
		CompletedAt:  time.Now().UTC(),
	})
	outcome.Run.CompletedAt = time.Now().UTC()
	return outcome, rErr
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
	var openDrafts []store.ConfigDraft
	for _, status := range []string{"draft", "pending_review"} {
		open, err := st.ListConfigDrafts(ctx, "", status)
		if err != nil {
			return fail(err)
		}
		openDrafts = append(openDrafts, open...)
	}

	dec := PlanDraftSave(sourceName, *out.Draft, openDrafts)
	if dec.ReuseExisting != nil {
		out.Draft, out.Run.DraftID = dec.ReuseExisting, dec.ReuseExisting.ID
		return nil
	}
	if !dec.SaveNew {
		return nil
	}

	saved, err := st.SaveConfigDraft(ctx, *out.Draft)
	if err != nil {
		return fail(err)
	}
	out.Draft = saved
	for _, d := range dec.ToDiscard {
		d.Status = "discarded"
		d.ReviewNote = "Replaced by " + saved.ID
		if _, err := st.SaveConfigDraft(ctx, d); err != nil {
			return fmt.Errorf("discard draft %s: %w", d.ID, err)
		}
	}
	return nil
}
