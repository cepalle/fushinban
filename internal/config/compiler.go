// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/bprule"
	"github.com/cepalle/shinken-go/internal/domain"
)

// CompiledConfig is the immutable, validated object graph produced by the compiler.
type CompiledConfig struct {
	Source                 string
	Hash                   string
	DefaultRealm           string
	UserMacros             map[string]string
	Hosts                  map[string]domain.Host
	Services               map[domain.ServiceKey]domain.Service
	Commands               map[string]domain.Command
	Contacts               map[string]domain.Contact
	NotificationWays       map[string]domain.NotificationWay
	ContactGrp             map[string]domain.ContactGroup
	HostGrp                map[string]domain.HostGroup
	ServiceGrp             map[string]domain.ServiceGroup
	TimePeriod             map[string]domain.TimePeriod
	Realms                 map[string]domain.Realm
	HostDeps               []domain.HostDependency
	ServiceDeps            []domain.ServiceDependency
	HostEscs               []domain.HostEscalation
	ServiceEscs            []domain.ServiceEscalation
	Satellites             []domain.SatelliteConfig
	CheckMods              map[string]domain.CheckModulation
	ResultMods             map[string]domain.ResultModulation
	BIMods                 map[string]domain.BusinessImpactModulation
	MacroMods              map[string]domain.MacroModulation
	Triggers               map[string]domain.Trigger
	DiscoveryRules         []domain.DiscoveryRule
	HostTemplates          map[string]bool
	HostInheritedTemplates map[string]map[string]bool
}

// Counts returns object counts for UI/CLI summaries.
func (c *CompiledConfig) Counts() map[string]int {
	return map[string]int{
		"hosts":                       len(c.Hosts),
		"services":                    len(c.Services),
		"commands":                    len(c.Commands),
		"contacts":                    len(c.Contacts),
		"contact_groups":              len(c.ContactGrp),
		"host_groups":                 len(c.HostGrp),
		"service_groups":              len(c.ServiceGrp),
		"time_periods":                len(c.TimePeriod),
		"realms":                      len(c.Realms),
		"host_dependencies":           len(c.HostDeps),
		"service_deps":                len(c.ServiceDeps),
		"host_escalations":            len(c.HostEscs),
		"service_escs":                len(c.ServiceEscs),
		"satellites":                  len(c.Satellites),
		"check_modulations":           len(c.CheckMods),
		"result_modulations":          len(c.ResultMods),
		"business_impact_modulations": len(c.BIMods),
		"macro_modulations":           len(c.MacroMods),
		"notification_ways":           len(c.NotificationWays),
		"triggers":                    len(c.Triggers),
		"discovery_rules":             len(c.DiscoveryRules),
	}
}

// LoadDirectory loads, inherits, expands, validates, and hashes a config directory.
func LoadDirectory(dir string) (*CompiledConfig, ValidationResult, error) {
	raw, err := LoadRawDirectory(dir)
	if err != nil {
		return nil, ValidationResult{Valid: false, Errors: []ValidationIssue{{Severity: "error", Object: "config", Message: err.Error()}}}, err
	}
	return Compile(raw)
}

// ValidateText parses and validates inline .cfg text (used by the API validator sandbox).
func ValidateText(filename, content string) ValidationResult {
	raw, err := ParseText(filename, content)
	if err != nil {
		return ValidationResult{
			Valid:  false,
			Errors: []ValidationIssue{{Severity: "error", Object: "parser", File: filename, Message: err.Error()}},
		}
	}
	_, res, err := Compile(raw)
	if err != nil && len(res.Errors) == 0 {
		res.Valid = false
		res.Errors = append(res.Errors, ValidationIssue{Severity: "error", Object: "compiler", File: filename, Message: err.Error()})
	}
	return res
}

// Compile compiles a RawConfig into an immutable CompiledConfig and ValidationResult.
func Compile(raw *RawConfig) (*CompiledConfig, ValidationResult, error) {
	resolvedBlocks, inhIssues := ResolveInheritance(raw.Blocks)
	cfg, objIssues, objWarns := buildObjects(raw, resolvedBlocks)
	valErrs, valWarns := Validate(cfg)

	errs := make([]ValidationIssue, 0, len(inhIssues)+len(objIssues)+len(valErrs))
	warns := make([]ValidationIssue, 0, len(objWarns)+len(valWarns))
	for _, issue := range inhIssues {
		if issue.Severity == "warning" {
			warns = append(warns, issue)
		} else {
			errs = append(errs, issue)
		}
	}
	errs = append(errs, objIssues...)
	errs = append(errs, valErrs...)
	warns = append(warns, objWarns...)
	warns = append(warns, valWarns...)

	hash, hashErr := computeConfigHash(cfg)
	if hashErr != nil {
		errs = append(errs, ValidationIssue{
			Severity: "error",
			Object:   "compiler",
			Message:  fmt.Sprintf("failed to compute config hash: %v", hashErr),
		})
	}
	cfg.Hash = hash

	sortValidationIssues(errs)
	sortValidationIssues(warns)

	res := ValidationResult{
		Valid:    len(errs) == 0,
		Errors:   errs,
		Warnings: warns,
		Counts:   cfg.Counts(),
		Hash:     hash,
	}
	if !res.Valid {
		return cfg, res, fmt.Errorf("configuration validation failed with %d error(s): %s", len(errs), errs[0].Message)
	}
	return cfg, res, nil
}

func sortValidationIssues(issues []ValidationIssue) {
	if len(issues) < 2 {
		return
	}
	slices.SortFunc(issues, func(a, b ValidationIssue) int {
		if c := cmp.Compare(a.File, b.File); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Line, b.Line); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Object, b.Object); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
}

const consistentHashVNodes = 128

type ringNode struct {
	hash uint64
	name string
}

type consistentRing struct {
	nodes []ringNode
}

func newConsistentRing(pool []domain.SatelliteConfig) *consistentRing {
	if len(pool) <= 1 {
		return nil
	}
	nodes := make([]ringNode, 0, len(pool)*consistentHashVNodes)
	for _, s := range pool {
		for vn := range consistentHashVNodes {
			nodes = append(nodes, ringNode{
				hash: fnv64a(s.Name + "#" + strconv.Itoa(vn)),
				name: s.Name,
			})
		}
	}
	slices.SortFunc(nodes, func(a, b ringNode) int {
		if c := cmp.Compare(a.hash, b.hash); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	return &consistentRing{nodes: nodes}
}

func (r *consistentRing) owner(key string) string {
	h := fnv64a(key)
	idx := sort.Search(len(r.nodes), func(i int) bool {
		return r.nodes[i].hash >= h
	})
	if idx >= len(r.nodes) {
		idx = 0
	}
	return r.nodes[idx].name
}

func fnv64a(s string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	// Murmur3 fmix64 finalizer eliminates FNV-1a clustering on short sequential
	// host names ("host-001", "host-002", ...) and virtual-node ring keys.
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

func poolKey(pool []domain.SatelliteConfig) string {
	if len(pool) == 1 {
		return pool[0].Name
	}
	var b strings.Builder
	for i, s := range pool {
		if i > 0 {
			b.WriteByte(0)
		}
		b.WriteString(s.Name)
	}
	return b.String()
}

// BuildDispatchPlan partitions hosts and services across active schedulers per realm
// using an FNV-1a virtual-node consistent-hash ring (with Murmur3 fmix64 finalizer)
// so scheduler failover and scaling minimize host reshuffling while keeping deep
// cloning, realm parent fallback, and dependency/escalation routing.
func (c *CompiledConfig) BuildDispatchPlan(activeSchedulers []domain.SatelliteConfig) map[string]domain.RealmConfigSlice {
	plan := make(map[string]domain.RealmConfigSlice)
	if c == nil || len(activeSchedulers) == 0 {
		return plan
	}

	byRealm := make(map[string][]domain.SatelliteConfig)
	allSchedulers := make([]domain.SatelliteConfig, 0, len(activeSchedulers))
	for _, s := range activeSchedulers {
		r := s.Realm
		if r == "" {
			r = c.DefaultRealm
		}
		byRealm[r] = append(byRealm[r], s)
		allSchedulers = append(allSchedulers, s)
	}
	for r := range byRealm {
		sort.Slice(byRealm[r], func(i, j int) bool { return byRealm[r][i].Name < byRealm[r][j].Name })
	}
	sort.Slice(allSchedulers, func(i, j int) bool { return allSchedulers[i].Name < allSchedulers[j].Name })

	// Prepare canonical shared metadata template once; clone deeply per scheduler
	// so no two schedulers (or CompiledConfig) share mutable backing slices or maps.
	baseMeta := domain.RealmConfigSlice{
		ConfigHash:        c.Hash,
		Commands:          sortedMapValues(c.Commands),
		Contacts:          sortedMapValues(c.Contacts),
		ContactGroups:     sortedMapValues(c.ContactGrp),
		HostGroups:        sortedMapValues(c.HostGrp),
		ServiceGroups:     sortedMapValues(c.ServiceGrp),
		TimePeriods:       sortedMapValues(c.TimePeriod),
		CheckModulations:  sortedMapValues(c.CheckMods),
		ResultModulations: sortedMapValues(c.ResultMods),
		BIModulations:     sortedMapValues(c.BIMods),
		MacroModulations:  sortedMapValues(c.MacroMods),
		NotificationWays:  sortedMapValues(c.NotificationWays),
		Triggers:          sortedMapValues(c.Triggers),
		DiscoveryRules:    c.DiscoveryRules,
		UserMacros:        c.UserMacros,
	}

	planPtrs := make(map[string]*domain.RealmConfigSlice, len(allSchedulers))
	estHostsPerSched := (len(c.Hosts) / len(allSchedulers)) + 1
	estSvcsPerSched := (len(c.Services) / len(allSchedulers)) + 1
	for _, s := range allSchedulers {
		sl := baseMeta.Clone()
		sl.Realm = s.Realm
		if sl.Realm == "" {
			sl.Realm = c.DefaultRealm
		}
		sl.SchedulerName = s.Name
		sl.Hosts = make([]domain.Host, 0, estHostsPerSched)
		sl.Services = make([]domain.Service, 0, estSvcsPerSched)
		planPtrs[s.Name] = &sl
	}

	// Precompute realm parent adjacency and resolve pools via multi-level BFS.
	realmPool := make(map[string][]domain.SatelliteConfig, len(c.Realms)+2)
	poolRings := make(map[string]*consistentRing, len(c.Realms)+2)
	realmNames := make([]string, 0, len(c.Realms))
	for rn := range c.Realms {
		realmNames = append(realmNames, rn)
	}
	sort.Strings(realmNames)

	parentRealms := make(map[string][]string, len(c.Realms))
	for _, parentName := range realmNames {
		r := c.Realms[parentName]
		for _, child := range r.RealmMembers {
			parentRealms[child] = append(parentRealms[child], parentName)
		}
	}

	resolvePool := func(realm string) ([]domain.SatelliteConfig, *consistentRing) {
		if p, ok := realmPool[realm]; ok {
			return p, poolRings[poolKey(p)]
		}
		var p []domain.SatelliteConfig
		if direct := byRealm[realm]; len(direct) > 0 {
			p = direct
		} else {
			visited := map[string]bool{realm: true}
			queue := append([]string(nil), parentRealms[realm]...)
			for len(queue) > 0 {
				anc := queue[0]
				queue = queue[1:]
				if visited[anc] {
					continue
				}
				visited[anc] = true
				if ancPool := byRealm[anc]; len(ancPool) > 0 {
					p = ancPool
					break
				}
				queue = append(queue, parentRealms[anc]...)
			}
		}
		if len(p) == 0 {
			if defPool := byRealm[c.DefaultRealm]; len(defPool) > 0 {
				p = defPool
			} else {
				p = allSchedulers
			}
		}
		realmPool[realm] = p
		pk := poolKey(p)
		ring, ok := poolRings[pk]
		if !ok {
			ring = newConsistentRing(p)
			poolRings[pk] = ring
		}
		return p, ring
	}

	hostOwner := make(map[string]string, len(c.Hosts))
	hostNames := make([]string, 0, len(c.Hosts))
	for name := range c.Hosts {
		hostNames = append(hostNames, name)
	}
	sort.Strings(hostNames)

	// Group interdependent hosts (Parents, HostDeps, ServiceDeps, cross-host BPRule refs)
	// within the same resolved scheduler pool using a Union-Find (DSU) keyed by each
	// component's lexicographically smallest host name so they land on the same Scheduler.
	hostPoolKey := make(map[string]string, len(hostNames))
	parentDSU := make(map[string]string, len(hostNames))
	for _, name := range hostNames {
		pool, _ := resolvePool(c.Hosts[name].Realm)
		hostPoolKey[name] = poolKey(pool)
		parentDSU[name] = name
	}
	findDSU := func(x string) string {
		for parentDSU[x] != x {
			parentDSU[x] = parentDSU[parentDSU[x]]
			x = parentDSU[x]
		}
		return x
	}
	unionHosts := func(a, b string) {
		if a == b {
			return
		}
		pa, okA := hostPoolKey[a]
		pb, okB := hostPoolKey[b]
		if !okA || !okB || pa != pb {
			return
		}
		ra, rb := findDSU(a), findDSU(b)
		if ra == rb {
			return
		}
		// Keep the lexicographically smallest host name as the canonical component root.
		if rb < ra {
			ra, rb = rb, ra
		}
		parentDSU[rb] = ra
	}

	for _, name := range hostNames {
		for _, p := range c.Hosts[name].Parents {
			unionHosts(name, p)
		}
	}
	for _, hd := range c.HostDeps {
		unionHosts(hd.HostName, hd.DependentHostName)
	}
	for _, sd := range c.ServiceDeps {
		unionHosts(sd.HostName, sd.DependentHostName)
	}
	var collectBPHosts func(node bprule.Node, srcHost string)
	collectBPHosts = func(node bprule.Node, srcHost string) {
		switch n := node.(type) {
		case bprule.RefNode:
			if strings.ContainsAny(n.HostPattern, "*?") {
				for _, cand := range hostNames {
					if bprule.MatchGlob(n.HostPattern, cand) {
						unionHosts(srcHost, cand)
					}
				}
				return
			}
			unionHosts(srcHost, n.HostPattern)
		case bprule.NotNode:
			collectBPHosts(n.Inner, srcHost)
		case bprule.AndNode:
			for _, it := range n.Items {
				collectBPHosts(it, srcHost)
			}
		case bprule.OrNode:
			for _, it := range n.Items {
				collectBPHosts(it, srcHost)
			}
		case bprule.ThresholdNode:
			for _, it := range n.Items {
				collectBPHosts(it, srcHost)
			}
		}
	}
	for _, svc := range c.Services {
		if strings.TrimSpace(svc.BPRule) == "" {
			continue
		}
		node, err := bprule.Parse(svc.BPRule)
		if err != nil {
			continue
		}
		collectBPHosts(node, svc.HostName)
	}

	for _, name := range hostNames {
		h := c.Hosts[name]
		pool, ring := resolvePool(h.Realm)
		var owner string
		if len(pool) == 1 || ring == nil {
			owner = pool[0].Name
		} else {
			owner = ring.owner(findDSU(name))
		}
		hostOwner[name] = owner
		sl := planPtrs[owner]
		sl.Hosts = append(sl.Hosts, h.Clone())
	}

	svcKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		svcKeys = append(svcKeys, k)
	}
	slices.SortFunc(svcKeys, compareServiceKeys)

	fallbackOwner := allSchedulers[0].Name
	for _, k := range svcKeys {
		svc := c.Services[k]
		owner := hostOwner[svc.HostName]
		if owner == "" {
			owner = fallbackOwner
		}
		sl := planPtrs[owner]
		sl.Services = append(sl.Services, svc.Clone())
	}

	// Route dependencies and escalations in a single O(D + E) pass using hostOwner,
	// cloning each record so schedulers never share mutable criteria/contact slices.
	for _, hd := range c.HostDeps {
		o1 := hostOwner[hd.HostName]
		o2 := hostOwner[hd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].HostDependencies = append(planPtrs[o1].HostDependencies, hd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].HostDependencies = append(planPtrs[o2].HostDependencies, hd.Clone())
		}
	}
	for _, sd := range c.ServiceDeps {
		o1 := hostOwner[sd.HostName]
		o2 := hostOwner[sd.DependentHostName]
		if o1 != "" {
			planPtrs[o1].ServiceDependencies = append(planPtrs[o1].ServiceDependencies, sd.Clone())
		}
		if o2 != "" && o2 != o1 {
			planPtrs[o2].ServiceDependencies = append(planPtrs[o2].ServiceDependencies, sd.Clone())
		}
	}
	for _, he := range c.HostEscs {
		if o := hostOwner[he.HostName]; o != "" {
			planPtrs[o].HostEscalations = append(planPtrs[o].HostEscalations, he.Clone())
		}
	}
	for _, se := range c.ServiceEscs {
		if o := hostOwner[se.HostName]; o != "" {
			planPtrs[o].ServiceEscalations = append(planPtrs[o].ServiceEscalations, se.Clone())
		}
	}

	for owner, sl := range planPtrs {
		plan[owner] = *sl
	}

	return plan
}

func compareServiceKeys(a, b domain.ServiceKey) int {
	if c := cmp.Compare(a.HostName, b.HostName); c != 0 {
		return c
	}
	return cmp.Compare(a.Description, b.Description)
}

// computeConfigHash streams ALL canonical config collections directly into SHA-256
// using a fixed 32 KiB buffer (O(1) memory) and propagates any encoding/flush error.
func computeConfigHash(c *CompiledConfig) (string, error) {
	h := sha256.New()
	bw := bufio.NewWriterSize(h, 32*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)

	writeTag := func(tag string) error {
		_, err := bw.WriteString(tag)
		return err
	}
	encodeVal := func(v any) error {
		return enc.Encode(v)
	}

	if err := writeTag("D\n"); err != nil {
		return "", err
	}
	if err := encodeVal(c.DefaultRealm); err != nil {
		return "", err
	}

	hNames := make([]string, 0, len(c.Hosts))
	for k := range c.Hosts {
		hNames = append(hNames, k)
	}
	sort.Strings(hNames)
	if err := writeTag("H\n"); err != nil {
		return "", err
	}
	for _, k := range hNames {
		if err := encodeVal(c.Hosts[k]); err != nil {
			return "", err
		}
	}

	sKeys := make([]domain.ServiceKey, 0, len(c.Services))
	for k := range c.Services {
		sKeys = append(sKeys, k)
	}
	slices.SortFunc(sKeys, compareServiceKeys)
	if err := writeTag("S\n"); err != nil {
		return "", err
	}
	for _, k := range sKeys {
		if err := encodeVal(c.Services[k]); err != nil {
			return "", err
		}
	}

	if err := writeTag("R\n"); err != nil {
		return "", err
	}
	if err := encodeVal(sortedMapValues(c.Realms)); err != nil {
		return "", err
	}

	hostDeps := append([]domain.HostDependency(nil), c.HostDeps...)
	slices.SortFunc(hostDeps, func(a, b domain.HostDependency) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentHostName, b.DependentHostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependencyPeriod, b.DependencyPeriod); x != 0 {
			return x
		}
		if x := compareBools(a.InheritsParent, b.InheritsParent); x != 0 {
			return x
		}
		if x := slices.Compare(a.ExecutionFailureCriteria, b.ExecutionFailureCriteria); x != 0 {
			return x
		}
		return slices.Compare(a.NotificationFailureCriteria, b.NotificationFailureCriteria)
	})

	svcDeps := append([]domain.ServiceDependency(nil), c.ServiceDeps...)
	slices.SortFunc(svcDeps, func(a, b domain.ServiceDependency) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.ServiceDescription, b.ServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentHostName, b.DependentHostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependentServiceDescription, b.DependentServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.DependencyPeriod, b.DependencyPeriod); x != 0 {
			return x
		}
		if x := compareBools(a.InheritsParent, b.InheritsParent); x != 0 {
			return x
		}
		if x := slices.Compare(a.ExecutionFailureCriteria, b.ExecutionFailureCriteria); x != 0 {
			return x
		}
		return slices.Compare(a.NotificationFailureCriteria, b.NotificationFailureCriteria)
	})

	hostEscs := append([]domain.HostEscalation(nil), c.HostEscs...)
	slices.SortFunc(hostEscs, func(a, b domain.HostEscalation) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.FirstNotification, b.FirstNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.LastNotification, b.LastNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.NotificationInterval, b.NotificationInterval); x != 0 {
			return x
		}
		if x := cmp.Compare(a.EscalationPeriod, b.EscalationPeriod); x != 0 {
			return x
		}
		if x := slices.Compare(a.EscalationOptions, b.EscalationOptions); x != 0 {
			return x
		}
		if x := slices.Compare(a.Contacts, b.Contacts); x != 0 {
			return x
		}
		return slices.Compare(a.ContactGroups, b.ContactGroups)
	})

	svcEscs := append([]domain.ServiceEscalation(nil), c.ServiceEscs...)
	slices.SortFunc(svcEscs, func(a, b domain.ServiceEscalation) int {
		if x := cmp.Compare(a.HostName, b.HostName); x != 0 {
			return x
		}
		if x := cmp.Compare(a.ServiceDescription, b.ServiceDescription); x != 0 {
			return x
		}
		if x := cmp.Compare(a.FirstNotification, b.FirstNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.LastNotification, b.LastNotification); x != 0 {
			return x
		}
		if x := cmp.Compare(a.NotificationInterval, b.NotificationInterval); x != 0 {
			return x
		}
		if x := cmp.Compare(a.EscalationPeriod, b.EscalationPeriod); x != 0 {
			return x
		}
		if x := slices.Compare(a.EscalationOptions, b.EscalationOptions); x != 0 {
			return x
		}
		if x := slices.Compare(a.Contacts, b.Contacts); x != 0 {
			return x
		}
		return slices.Compare(a.ContactGroups, b.ContactGroups)
	})

	satellites := append([]domain.SatelliteConfig(nil), c.Satellites...)
	slices.SortFunc(satellites, func(a, b domain.SatelliteConfig) int {
		if x := cmp.Compare(string(a.Role), string(b.Role)); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Name, b.Name); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Realm, b.Realm); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Address, b.Address); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Port, b.Port); x != 0 {
			return x
		}
		if x := compareBools(a.Spare, b.Spare); x != 0 {
			return x
		}
		return slices.Compare(a.Modules, b.Modules)
	})

	discRules := append([]domain.DiscoveryRule(nil), c.DiscoveryRules...)
	slices.SortFunc(discRules, func(a, b domain.DiscoveryRule) int {
		if x := cmp.Compare(a.Name, b.Name); x != 0 {
			return x
		}
		if x := slices.Compare(a.MatchesPorts, b.MatchesPorts); x != 0 {
			return x
		}
		if x := cmp.Compare(a.MatchesBanner, b.MatchesBanner); x != 0 {
			return x
		}
		if x := cmp.Compare(a.HostTemplate, b.HostTemplate); x != 0 {
			return x
		}
		if x := cmp.Compare(a.Realm, b.Realm); x != 0 {
			return x
		}
		if x := slices.Compare(a.AddHostGroups, b.AddHostGroups); x != 0 {
			return x
		}
		return slices.Compare(a.AddServices, b.AddServices)
	})

	hostGroups := sortedMapValues(c.HostGrp)
	for i := range hostGroups {
		if len(hostGroups[i].Members) > 1 {
			members := append([]string(nil), hostGroups[i].Members...)
			sort.Strings(members)
			hostGroups[i].Members = members
		}
		if len(hostGroups[i].HostGroupMembers) > 1 {
			sub := append([]string(nil), hostGroups[i].HostGroupMembers...)
			sort.Strings(sub)
			hostGroups[i].HostGroupMembers = sub
		}
	}
	svcGroups := sortedMapValues(c.ServiceGrp)
	for i := range svcGroups {
		if len(svcGroups[i].Members) > 1 {
			members := append([]domain.ServiceKey(nil), svcGroups[i].Members...)
			slices.SortFunc(members, compareServiceKeys)
			svcGroups[i].Members = members
		}
		if len(svcGroups[i].ServiceGroupMembers) > 1 {
			sub := append([]string(nil), svcGroups[i].ServiceGroupMembers...)
			sort.Strings(sub)
			svcGroups[i].ServiceGroupMembers = sub
		}
	}
	contactGroups := sortedMapValues(c.ContactGrp)
	for i := range contactGroups {
		if len(contactGroups[i].Members) > 1 {
			members := append([]string(nil), contactGroups[i].Members...)
			sort.Strings(members)
			contactGroups[i].Members = members
		}
		if len(contactGroups[i].ContactGroupMembers) > 1 {
			sub := append([]string(nil), contactGroups[i].ContactGroupMembers...)
			sort.Strings(sub)
			contactGroups[i].ContactGroupMembers = sub
		}
	}

	if err := writeTag("M\n"); err != nil {
		return "", err
	}
	sections := []any{
		sortedMapValues(c.Commands),
		sortedMapValues(c.Contacts),
		sortedMapValues(c.NotificationWays),
		contactGroups,
		hostGroups,
		svcGroups,
		sortedMapValues(c.TimePeriod),
		hostDeps,
		svcDeps,
		hostEscs,
		svcEscs,
		satellites,
		sortedMapValues(c.CheckMods),
		sortedMapValues(c.ResultMods),
		sortedMapValues(c.BIMods),
		sortedMapValues(c.MacroMods),
		sortedMapValues(c.Triggers),
		discRules,
		c.UserMacros,
	}
	for _, sec := range sections {
		if err := encodeVal(sec); err != nil {
			return "", err
		}
	}

	if err := bw.Flush(); err != nil {
		return "", err
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum), nil
}

func compareBools(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

func sortedMapValues[T any](m map[string]T) []T {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]T, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}
