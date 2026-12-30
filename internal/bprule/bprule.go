// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"cmp"
	"container/heap"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/cepalle/shinken-go/internal/domain"
)

const maxParseDepth = 64

// NodeID identifies a host or service referenced in a bp_rule expression.
type NodeID struct {
	HostName    string `json:"host_name"`
	ServiceDesc string `json:"service_desc,omitempty"`
}

func (n NodeID) IsService() bool { return n.ServiceDesc != "" }

func (n NodeID) String() string {
	if n.ServiceDesc != "" {
		return n.HostName + "," + n.ServiceDesc
	}
	return n.HostName
}

// Node is an AST node in a Shinken bp_rule expression.
type Node interface {
	nodeMarker()
	String() string
}

type RefNode struct {
	HostPattern    string
	ServicePattern string
}

func (r RefNode) nodeMarker() {}
func (r RefNode) String() string {
	if r.ServicePattern != "" {
		return r.HostPattern + "," + r.ServicePattern
	}
	return r.HostPattern
}

type NotNode struct{ Inner Node }

func (n NotNode) nodeMarker()    {}
func (n NotNode) String() string { return "!(" + n.Inner.String() + ")" }

type AndNode struct{ Items []Node }

func (a AndNode) nodeMarker() {}
func (a AndNode) String() string {
	parts := make([]string, len(a.Items))
	for i, it := range a.Items {
		parts[i] = it.String()
	}
	return "(" + strings.Join(parts, " & ") + ")"
}

type OrNode struct{ Items []Node }

func (o OrNode) nodeMarker() {}
func (o OrNode) String() string {
	parts := make([]string, len(o.Items))
	for i, it := range o.Items {
		parts[i] = it.String()
	}
	return "(" + strings.Join(parts, " | ") + ")"
}

type ThresholdNode struct {
	MinOK int
	Items []Node
}

func (t ThresholdNode) nodeMarker() {}
func (t ThresholdNode) String() string {
	parts := make([]string, len(t.Items))
	for i, it := range t.Items {
		parts[i] = it.String()
	}
	return fmt.Sprintf("%d of: %s", t.MinOK, strings.Join(parts, ", "))
}

// StateLookup resolves references (including glob wildcards) against live cluster state.
type StateLookup interface {
	Hosts() []string
	Services(hostName string) []string
	HostState(hostName string) (domain.HostState, bool)
	ServiceState(hostName, serviceDesc string) (domain.ServiceState, bool)
}

// EvalResult contains the evaluated service state, human-readable explanation, and dependencies.
type EvalResult struct {
	State        domain.ServiceState `json:"state"`
	Explanation  string              `json:"explanation"`
	Dependencies []NodeID            `json:"dependencies"`
}

// Parse parses a Shinken bp_rule expression into an AST.
// Grammar:
//
//	expr          := orExpr
//	orExpr        := andExpr ( '|' andExpr )*
//	andExpr       := unaryExpr ( '&' unaryExpr )*
//	unaryExpr     := '!' unaryExpr | thresholdExpr | '(' expr ')' | ref
//	thresholdExpr := INT 'of:' item ( ',' item )*
//	item          := '(' expr ')' | '!' unaryExpr | thresholdExpr | singleRef
//	ref           := hostPattern ( ',' servicePattern )?
func Parse(input string) (Node, error) {
	p := &parser{src: strings.TrimSpace(input)}
	if p.src == "" {
		return nil, fmt.Errorf("empty bp_rule expression")
	}
	node, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos < len(p.src) {
		return nil, fmt.Errorf("unexpected token %q at position %d", p.src[p.pos:], p.pos)
	}
	return node, nil
}

// ExtractDependencies returns all concrete NodeIDs referenced by node using lookup.
func ExtractDependencies(node Node, lookup StateLookup) []NodeID {
	seen := make(map[NodeID]bool)
	var deps []NodeID
	collectDeps(node, lookup, seen, &deps)
	return deps
}

func collectDeps(node Node, lookup StateLookup, seen map[NodeID]bool, deps *[]NodeID) {
	switch n := node.(type) {
	case RefNode:
		for _, id := range expandRef(n, lookup) {
			if !seen[id] {
				seen[id] = true
				*deps = append(*deps, id)
			}
		}
	case NotNode:
		collectDeps(n.Inner, lookup, seen, deps)
	case AndNode:
		for _, it := range n.Items {
			collectDeps(it, lookup, seen, deps)
		}
	case OrNode:
		for _, it := range n.Items {
			collectDeps(it, lookup, seen, deps)
		}
	case ThresholdNode:
		for _, it := range n.Items {
			collectDeps(it, lookup, seen, deps)
		}
	}
}

// CompiledRule holds a bp_rule tree with all host/service wildcard patterns
// pre-expanded into concrete NodeIDs once at config load time, eliminating
// O(H*S) glob scans on every evaluation.
type CompiledRule struct {
	root         compiledNode
	Dependencies []NodeID
}

type compiledKind uint8

const (
	cKindRef compiledKind = iota
	cKindNot
	cKindAnd
	cKindOr
	cKindThreshold
)

type compiledNode struct {
	kind      compiledKind
	label     string
	minOK     int
	refs      []NodeID       // populated for cKindRef
	refLabels []string       // precomputed id.String() for cKindRef
	children  []compiledNode // populated for cKindNot / cKindAnd / cKindOr / cKindThreshold
}

// Compile expands all glob wildcards against lookup once and caches concrete Dependencies.
func Compile(node Node, lookup StateLookup) *CompiledRule {
	seen := make(map[NodeID]struct{})
	var deps []NodeID
	root := compileNode(node, lookup, seen, &deps)
	return &CompiledRule{
		root:         root,
		Dependencies: deps,
	}
}

func compileNode(node Node, lookup StateLookup, seen map[NodeID]struct{}, deps *[]NodeID) compiledNode {
	switch n := node.(type) {
	case RefNode:
		ids := expandRef(n, lookup)
		nLabels := min(len(ids), maxExplParts)
		var labels []string
		if nLabels > 0 {
			labels = make([]string, nLabels)
			for i := range nLabels {
				labels[i] = ids[i].String()
			}
		}
		for _, id := range ids {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				*deps = append(*deps, id)
			}
		}
		return compiledNode{kind: cKindRef, label: n.String(), refs: ids, refLabels: labels}
	case NotNode:
		return compiledNode{kind: cKindNot, children: []compiledNode{compileNode(n.Inner, lookup, seen, deps)}}
	case AndNode:
		ch := make([]compiledNode, len(n.Items))
		for i, it := range n.Items {
			ch[i] = compileNode(it, lookup, seen, deps)
		}
		return compiledNode{kind: cKindAnd, children: ch}
	case OrNode:
		ch := make([]compiledNode, len(n.Items))
		for i, it := range n.Items {
			ch[i] = compileNode(it, lookup, seen, deps)
		}
		return compiledNode{kind: cKindOr, children: ch}
	case ThresholdNode:
		var ch []compiledNode
		for _, it := range n.Items {
			if ref, negations, ok := unwrapThresholdWildcardRef(it); ok {
				ids := expandRef(ref, lookup)
				for _, id := range ids {
					if _, exists := seen[id]; !exists {
						seen[id] = struct{}{}
						*deps = append(*deps, id)
					}
					lbl := id.String()
					node := compiledNode{kind: cKindRef, label: lbl, refs: []NodeID{id}, refLabels: []string{lbl}}
					for range negations {
						node = compiledNode{kind: cKindNot, children: []compiledNode{node}}
					}
					ch = append(ch, node)
				}
				continue
			}
			ch = append(ch, compileNode(it, lookup, seen, deps))
		}
		return compiledNode{kind: cKindThreshold, minOK: n.MinOK, children: ch}
	default:
		return compiledNode{kind: cKindRef}
	}
}

// EvalState evaluates a CompiledRule with zero allocations and early short-circuiting.
func (c *CompiledRule) EvalState(lookup StateLookup) domain.ServiceState {
	if c == nil {
		return domain.ServiceUnknown
	}
	return evalCompiledState(&c.root, lookup)
}

func evalCompiledState(n *compiledNode, lookup StateLookup) domain.ServiceState {
	switch n.kind {
	case cKindRef:
		if len(n.refs) == 0 {
			return domain.ServiceUnknown
		}
		worst := domain.ServiceOK
		for _, id := range n.refs {
			st := lookupNodeState(id, lookup)
			if st.Severity() > worst.Severity() {
				worst = st
				if worst == domain.ServiceCritical {
					return domain.ServiceCritical
				}
			}
		}
		return worst
	case cKindNot:
		if len(n.children) == 0 {
			return domain.ServiceUnknown
		}
		switch evalCompiledState(&n.children[0], lookup) {
		case domain.ServiceOK:
			return domain.ServiceCritical
		case domain.ServiceCritical, domain.ServiceWarning:
			return domain.ServiceOK
		default:
			return domain.ServiceUnknown
		}
	case cKindAnd:
		worst := domain.ServiceOK
		for i := range n.children {
			st := evalCompiledState(&n.children[i], lookup)
			if st.Severity() > worst.Severity() {
				worst = st
				if worst == domain.ServiceCritical {
					return domain.ServiceCritical
				}
			}
		}
		return worst
	case cKindOr:
		if len(n.children) == 0 {
			return domain.ServiceUnknown
		}
		best := domain.ServiceCritical
		for i := range n.children {
			st := evalCompiledState(&n.children[i], lookup)
			if i == 0 || st.Severity() < best.Severity() {
				best = st
				if best == domain.ServiceOK {
					return domain.ServiceOK
				}
			}
		}
		return best
	case cKindThreshold:
		if len(n.children) == 0 {
			return domain.ServiceUnknown
		}
		okCount := 0
		warnCount := 0
		unknownCount := 0
		total := len(n.children)
		for i := range n.children {
			st := evalCompiledState(&n.children[i], lookup)
			switch st {
			case domain.ServiceOK:
				okCount++
				if okCount >= n.minOK {
					return domain.ServiceOK
				}
			case domain.ServiceWarning:
				warnCount++
			case domain.ServiceUnknown, domain.ServicePending:
				unknownCount++
			default:
			}
			remaining := total - (i + 1)
			if okCount+warnCount+unknownCount+remaining < n.minOK {
				return domain.ServiceCritical
			}
		}
		if okCount >= n.minOK {
			return domain.ServiceOK
		}
		if okCount+warnCount >= n.minOK {
			return domain.ServiceWarning
		}
		if okCount+warnCount+unknownCount >= n.minOK {
			return domain.ServiceUnknown
		}
		return domain.ServiceCritical
	default:
		return domain.ServiceUnknown
	}
}

const (
	maxExplParts = 16
	maxExplBytes = 4096
)

// Evaluate evaluates a precompiled rule returning state, bounded explanation, and cached dependencies.
func (c *CompiledRule) Evaluate(lookup StateLookup) EvalResult {
	if c == nil {
		return EvalResult{State: domain.ServiceUnknown, Explanation: "nil compiled bp_rule"}
	}
	budget := maxExplBytes
	st, expl := evalCompiledWithExpl(&c.root, lookup, &budget)
	if len(expl) > maxExplBytes {
		expl = truncateUTF8(expl, maxExplBytes-3) + "..."
	}
	return EvalResult{
		State:        st,
		Explanation:  expl,
		Dependencies: c.Dependencies,
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

const maxPooledExplBufCap = 16 * 1024

var explBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 256)
		return &b
	},
}

func writeExplBounded(buf *[]byte, budget *int, s string) bool {
	if *budget <= 0 {
		*buf = append(*buf, "..."...)
		return true
	}
	if len(s) > *budget {
		keep := *budget
		*budget = 0
		if keep <= 3 {
			*buf = append(*buf, "..."...)
			return true
		}
		*buf = append(*buf, truncateUTF8(s, keep-3)...)
		*buf = append(*buf, "..."...)
		return true
	}
	*budget -= len(s)
	*buf = append(*buf, s...)
	return false
}

func evalCompiledWithExpl(n *compiledNode, lookup StateLookup, budget *int) (domain.ServiceState, string) {
	if *budget <= 0 {
		return evalCompiledState(n, lookup), "..."
	}
	bp := explBufPool.Get().(*[]byte)
	buf := (*bp)[:0]
	st := evalCompiledInto(&buf, n, lookup, budget)
	out := string(buf)
	if cap(buf) <= maxPooledExplBufCap {
		*bp = buf[:0]
		explBufPool.Put(bp)
	}
	return st, out
}

func evalCompiledInto(buf *[]byte, n *compiledNode, lookup StateLookup, budget *int) domain.ServiceState {
	if *budget <= 0 {
		*buf = append(*buf, "..."...)
		return evalCompiledState(n, lookup)
	}
	switch n.kind {
	case cKindRef:
		if len(n.refs) == 0 {
			writeExplBounded(buf, budget, "no match for "+n.label)
			return domain.ServiceUnknown
		}
		if len(n.refs) == 1 {
			st := lookupNodeState(n.refs[0], lookup)
			stStr := st.String()
			lbl := n.refLabels[0]
			if len(lbl)+1+len(stStr) <= *budget {
				*budget -= len(lbl) + 1 + len(stStr)
				*buf = append(*buf, lbl...)
				*buf = append(*buf, '=')
				*buf = append(*buf, stStr...)
			} else {
				writeExplBounded(buf, budget, lbl+"="+stStr)
			}
			return st
		}
		worst := domain.ServiceOK
		truncated := false
		var subArr [128]byte
		sub := subArr[:0]
		*budget -= len(n.label) + len(" -> CRITICAL ()")
		if *budget < 0 {
			*budget = 0
		}
		for i, id := range n.refs {
			st := lookupNodeState(id, lookup)
			if st.Severity() > worst.Severity() {
				worst = st
			}
			if i < maxExplParts && !truncated {
				if i > 0 {
					if *budget >= 2 {
						*budget -= 2
						sub = append(sub, ", "...)
					} else {
						truncated = true
						sub = append(sub, "..."...)
						continue
					}
				}
				lbl := n.refLabels[i]
				stStr := st.String()
				if len(lbl)+1+len(stStr) <= *budget {
					*budget -= len(lbl) + 1 + len(stStr)
					sub = append(sub, lbl...)
					sub = append(sub, '=')
					sub = append(sub, stStr...)
				} else {
					truncated = writeExplBounded(&sub, budget, lbl+"="+stStr)
				}
			} else if worst == domain.ServiceCritical {
				break
			}
		}
		if len(n.refs) > maxExplParts && !truncated {
			if *budget >= 2 {
				*budget -= 2
				sub = append(sub, ", "...)
			}
			var tmp [32]byte
			b := append(tmp[:0], '+')
			b = strconv.AppendInt(b, int64(len(n.refs)-maxExplParts), 10)
			b = append(b, " more"...)
			writeExplBounded(&sub, budget, string(b))
		}
		*buf = append(*buf, n.label...)
		*buf = append(*buf, " -> "...)
		*buf = append(*buf, worst.String()...)
		*buf = append(*buf, " ("...)
		*buf = append(*buf, sub...)
		*buf = append(*buf, ')')
		return worst
	case cKindNot:
		if len(n.children) == 0 {
			writeExplBounded(buf, budget, "NOT()=UNKNOWN")
			return domain.ServiceUnknown
		}
		*budget -= len("NOT()=CRITICAL")
		*buf = append(*buf, "NOT("...)
		st := evalCompiledInto(buf, &n.children[0], lookup, budget)
		var inv domain.ServiceState
		switch st {
		case domain.ServiceOK:
			inv = domain.ServiceCritical
		case domain.ServiceCritical, domain.ServiceWarning:
			inv = domain.ServiceOK
		default:
			inv = domain.ServiceUnknown
		}
		*buf = append(*buf, ")="...)
		*buf = append(*buf, inv.String()...)
		return inv
	case cKindAnd:
		worst := domain.ServiceOK
		*budget -= len("AND()=CRITICAL")
		*buf = append(*buf, "AND("...)
		truncated := false
		for i := range n.children {
			var st domain.ServiceState
			if i < maxExplParts && !truncated {
				if i > 0 {
					*budget -= len(" & ")
					*buf = append(*buf, " & "...)
				}
				st = evalCompiledInto(buf, &n.children[i], lookup, budget)
				if *budget <= 0 {
					truncated = true
				}
			} else {
				if worst == domain.ServiceCritical {
					break
				}
				st = evalCompiledState(&n.children[i], lookup)
			}
			if st.Severity() > worst.Severity() {
				worst = st
			}
		}
		if len(n.children) > maxExplParts && !truncated {
			*buf = append(*buf, " & "...)
			var tmp [32]byte
			b := append(tmp[:0], '+')
			b = strconv.AppendInt(b, int64(len(n.children)-maxExplParts), 10)
			b = append(b, " more"...)
			writeExplBounded(buf, budget, string(b))
		}
		*buf = append(*buf, ")="...)
		*buf = append(*buf, worst.String()...)
		return worst
	case cKindOr:
		if len(n.children) == 0 {
			writeExplBounded(buf, budget, "OR()=UNKNOWN")
			return domain.ServiceUnknown
		}
		best := domain.ServiceCritical
		*budget -= len("OR()=CRITICAL")
		*buf = append(*buf, "OR("...)
		truncated := false
		for i := range n.children {
			var st domain.ServiceState
			if i < maxExplParts && !truncated {
				if i > 0 {
					*budget -= len(" | ")
					*buf = append(*buf, " | "...)
				}
				st = evalCompiledInto(buf, &n.children[i], lookup, budget)
				if *budget <= 0 {
					truncated = true
				}
			} else {
				if best == domain.ServiceOK {
					break
				}
				st = evalCompiledState(&n.children[i], lookup)
			}
			if i == 0 || st.Severity() < best.Severity() {
				best = st
			}
		}
		if len(n.children) > maxExplParts && !truncated {
			*buf = append(*buf, " | "...)
			var tmp [32]byte
			b := append(tmp[:0], '+')
			b = strconv.AppendInt(b, int64(len(n.children)-maxExplParts), 10)
			b = append(b, " more"...)
			writeExplBounded(buf, budget, string(b))
		}
		*buf = append(*buf, ")="...)
		*buf = append(*buf, best.String()...)
		return best
	case cKindThreshold:
		if len(n.children) == 0 {
			var tmp [64]byte
			b := append(tmp[:0], "0 of 0 OK (need "...)
			b = strconv.AppendInt(b, int64(n.minOK), 10)
			b = append(b, "): []=UNKNOWN"...)
			writeExplBounded(buf, budget, string(b))
			return domain.ServiceUnknown
		}
		okCount := 0
		warnCount := 0
		unknownCount := 0
		hdrLen := 22 + len(strconv.Itoa(len(n.children)))*2 + len(strconv.Itoa(n.minOK))
		*budget -= hdrLen
		var subArr [128]byte
		sub := subArr[:0]
		truncated := false
		for i := range n.children {
			var st domain.ServiceState
			if i < maxExplParts && !truncated {
				if i > 0 {
					*budget -= len(", ")
					sub = append(sub, ", "...)
				}
				st = evalCompiledInto(&sub, &n.children[i], lookup, budget)
				if *budget <= 0 {
					truncated = true
				}
			} else {
				st = evalCompiledState(&n.children[i], lookup)
			}
			switch st {
			case domain.ServiceOK:
				okCount++
			case domain.ServiceWarning:
				warnCount++
			case domain.ServiceUnknown, domain.ServicePending:
				unknownCount++
			default:
			}
		}
		if len(n.children) > maxExplParts && !truncated {
			sub = append(sub, ", "...)
			var tmp [32]byte
			b := append(tmp[:0], '+')
			b = strconv.AppendInt(b, int64(len(n.children)-maxExplParts), 10)
			b = append(b, " more"...)
			writeExplBounded(&sub, budget, string(b))
		}
		var result domain.ServiceState
		switch {
		case okCount >= n.minOK:
			result = domain.ServiceOK
		case okCount+warnCount >= n.minOK:
			result = domain.ServiceWarning
		case okCount+warnCount+unknownCount >= n.minOK:
			result = domain.ServiceUnknown
		default:
			result = domain.ServiceCritical
		}
		var tmp [64]byte
		b := strconv.AppendInt(tmp[:0], int64(okCount), 10)
		b = append(b, " of "...)
		b = strconv.AppendInt(b, int64(len(n.children)), 10)
		b = append(b, " OK (need "...)
		b = strconv.AppendInt(b, int64(n.minOK), 10)
		b = append(b, "): ["...)
		*buf = append(*buf, b...)
		*buf = append(*buf, sub...)
		*buf = append(*buf, "]="...)
		*buf = append(*buf, result.String()...)
		return result
	default:
		writeExplBounded(buf, budget, "unsupported bp_rule node")
		return domain.ServiceUnknown
	}
}

// Evaluate computes the aggregate ServiceState, bounded explanation, and dependencies
// for node by compiling against lookup and evaluating the compiled rule.
func Evaluate(node Node, lookup StateLookup) EvalResult {
	if node == nil {
		return EvalResult{State: domain.ServiceUnknown, Explanation: "nil bp_rule node"}
	}
	return Compile(node, lookup).Evaluate(lookup)
}

func lookupNodeState(id NodeID, lookup StateLookup) domain.ServiceState {
	if id.IsService() {
		st, ok := lookup.ServiceState(id.HostName, id.ServiceDesc)
		if !ok {
			return domain.ServiceUnknown
		}
		if st == domain.ServicePending {
			return domain.ServiceUnknown
		}
		return st
	}
	st, ok := lookup.HostState(id.HostName)
	if !ok {
		return domain.ServiceUnknown
	}
	switch st {
	case domain.HostUp:
		return domain.ServiceOK
	case domain.HostDown, domain.HostUnreachable:
		return domain.ServiceCritical
	default:
		return domain.ServiceUnknown
	}
}

// MatchGlob matches value against pattern where '*' matches any sequence of
// runes (including '/'), '?' matches any single rune, and all other characters
// (including '[' and ']') are matched literally. Runs in O(len(pattern)*len(value))
// worst-case time with zero allocations.
func MatchGlob(pattern, value string) bool {
	pi, vi := 0, 0
	starPi, starVi := -1, 0
	pn, vn := len(pattern), len(value)

	for vi < vn {
		if pi < pn {
			pb := pattern[pi]
			vb := value[vi]
			if pb < utf8.RuneSelf && vb < utf8.RuneSelf {
				if pb == '*' {
					starPi = pi
					starVi = vi
					pi++
					continue
				}
				if pb == '?' || pb == vb {
					pi++
					vi++
					continue
				}
			} else {
				pr, pw := utf8.DecodeRuneInString(pattern[pi:])
				if pr == '*' {
					starPi = pi
					starVi = vi
					pi += pw
					continue
				}
				vr, vw := utf8.DecodeRuneInString(value[vi:])
				if pr == '?' || pr == vr {
					pi += pw
					vi += vw
					continue
				}
			}
		}
		if starPi >= 0 {
			pi = starPi + 1
			if value[starVi] < utf8.RuneSelf {
				starVi++
			} else {
				_, vw := utf8.DecodeRuneInString(value[starVi:])
				starVi += vw
			}
			vi = starVi
			continue
		}
		return false
	}
	for pi < pn && pattern[pi] == '*' {
		pi++
	}
	return pi == pn
}

type serviceKeyMinHeap []domain.ServiceKey

func cmpServiceKey(a, b domain.ServiceKey) int {
	if c := cmp.Compare(a.HostName, b.HostName); c != 0 {
		return c
	}
	return cmp.Compare(a.Description, b.Description)
}

func (h serviceKeyMinHeap) Len() int           { return len(h) }
func (h serviceKeyMinHeap) Less(i, j int) bool { return cmpServiceKey(h[i], h[j]) < 0 }
func (h serviceKeyMinHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *serviceKeyMinHeap) Push(x any)        { *h = append(*h, x.(domain.ServiceKey)) }
func (h *serviceKeyMinHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

// TopologicalOrderCompiled detects cross-service BP cycles using already-expanded
// CompiledRule.Dependencies (avoiding redundant AST walks and O(B^2) MatchGlob scans).
func TopologicalOrderCompiled(rules map[domain.ServiceKey]*CompiledRule) ([]domain.ServiceKey, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	keys := make([]domain.ServiceKey, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, cmpServiceKey)

	inDeg := make(map[domain.ServiceKey]int, len(keys))
	dependents := make(map[domain.ServiceKey][]domain.ServiceKey, len(keys))
	for _, k := range keys {
		inDeg[k] = 0
	}
	for _, k := range keys {
		cr := rules[k]
		if cr == nil {
			continue
		}
		for _, dep := range cr.Dependencies {
			if !dep.IsService() {
				continue
			}
			sk := domain.ServiceKey{HostName: dep.HostName, Description: dep.ServiceDesc}
			if _, ok := rules[sk]; ok {
				dependents[sk] = append(dependents[sk], k)
				inDeg[k]++
			}
		}
	}

	var ready serviceKeyMinHeap
	for _, k := range keys {
		if inDeg[k] == 0 {
			ready = append(ready, k)
		}
	}
	heap.Init(&ready)

	order := make([]domain.ServiceKey, 0, len(keys))
	for len(ready) > 0 {
		cur := heap.Pop(&ready).(domain.ServiceKey)
		order = append(order, cur)
		for _, nxt := range dependents[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				heap.Push(&ready, nxt)
			}
		}
	}
	if len(order) != len(keys) {
		var cyclic []string
		for _, k := range keys {
			if inDeg[k] > 0 {
				cyclic = append(cyclic, k.String())
			}
		}
		return nil, fmt.Errorf("bp_rule dependency cycle detected involving %s", strings.Join(cyclic, ", "))
	}
	return order, nil
}

// TopologicalOrder detects cross-service BP cycles and returns a deterministic
// evaluation order (leaves before dependents).
func TopologicalOrder(rules map[domain.ServiceKey]Node) ([]domain.ServiceKey, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	keys := make([]domain.ServiceKey, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, cmpServiceKey)

	inDeg := make(map[domain.ServiceKey]int, len(keys))
	dependents := make(map[domain.ServiceKey][]domain.ServiceKey, len(keys))
	for _, k := range keys {
		inDeg[k] = 0
	}

	for _, k := range keys {
		node := rules[k]
		if node == nil {
			continue
		}
		seen := make(map[domain.ServiceKey]struct{})
		collectRuleServiceRefs(node, keys, rules, seen)
		for dep := range seen {
			dependents[dep] = append(dependents[dep], k)
			inDeg[k]++
		}
	}

	var ready serviceKeyMinHeap
	for _, k := range keys {
		if inDeg[k] == 0 {
			ready = append(ready, k)
		}
	}
	heap.Init(&ready)

	order := make([]domain.ServiceKey, 0, len(keys))
	for len(ready) > 0 {
		cur := heap.Pop(&ready).(domain.ServiceKey)
		order = append(order, cur)
		for _, nxt := range dependents[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				heap.Push(&ready, nxt)
			}
		}
	}

	if len(order) != len(keys) {
		var cyclic []string
		for _, k := range keys {
			if inDeg[k] > 0 {
				cyclic = append(cyclic, k.String())
			}
		}
		return nil, fmt.Errorf("bp_rule dependency cycle detected involving %s", strings.Join(cyclic, ", "))
	}
	return order, nil
}

func collectRuleServiceRefs(node Node, allKeys []domain.ServiceKey, rules map[domain.ServiceKey]Node, seen map[domain.ServiceKey]struct{}) {
	switch n := node.(type) {
	case RefNode:
		if n.ServicePattern == "" {
			return
		}
		hasWild := strings.ContainsAny(n.HostPattern, "*?") || strings.ContainsAny(n.ServicePattern, "*?")
		if !hasWild {
			sk := domain.ServiceKey{HostName: n.HostPattern, Description: n.ServicePattern}
			if _, ok := rules[sk]; ok {
				seen[sk] = struct{}{}
			}
			return
		}
		for _, cand := range allKeys {
			if MatchGlob(n.HostPattern, cand.HostName) && MatchGlob(n.ServicePattern, cand.Description) {
				seen[cand] = struct{}{}
			}
		}
	case NotNode:
		collectRuleServiceRefs(n.Inner, allKeys, rules, seen)
	case AndNode:
		for _, it := range n.Items {
			collectRuleServiceRefs(it, allKeys, rules, seen)
		}
	case OrNode:
		for _, it := range n.Items {
			collectRuleServiceRefs(it, allKeys, rules, seen)
		}
	case ThresholdNode:
		for _, it := range n.Items {
			collectRuleServiceRefs(it, allKeys, rules, seen)
		}
	}
}

// unwrapThresholdWildcardRef checks whether a ThresholdNode item is a wildcard
// RefNode (possibly wrapped in one or more NotNode layers, e.g. !(web-*,HTTP))
// that expands into multiple sibling threshold items during Compile.
func unwrapThresholdWildcardRef(node Node) (RefNode, int, bool) {
	negations := 0
	cur := node
	for {
		nn, ok := cur.(NotNode)
		if !ok {
			break
		}
		negations++
		cur = nn.Inner
	}
	ref, ok := cur.(RefNode)
	if !ok {
		return RefNode{}, 0, false
	}
	if !strings.ContainsAny(ref.HostPattern, "*?") && !strings.ContainsAny(ref.ServicePattern, "*?") {
		return RefNode{}, 0, false
	}
	return ref, negations, true
}

func expandRef(ref RefNode, lookup StateLookup) []NodeID {
	hasWildHost := strings.ContainsAny(ref.HostPattern, "*?")
	hasWildSvc := strings.ContainsAny(ref.ServicePattern, "*?")

	if !hasWildHost && !hasWildSvc {
		return []NodeID{{HostName: ref.HostPattern, ServiceDesc: ref.ServicePattern}}
	}

	var matchedHosts []string
	if hasWildHost {
		for _, h := range lookup.Hosts() {
			if MatchGlob(ref.HostPattern, h) {
				matchedHosts = append(matchedHosts, h)
			}
		}
	} else {
		matchedHosts = []string{ref.HostPattern}
	}

	var out []NodeID
	for _, h := range matchedHosts {
		if ref.ServicePattern == "" {
			out = append(out, NodeID{HostName: h})
			continue
		}
		if !hasWildSvc {
			out = append(out, NodeID{HostName: h, ServiceDesc: ref.ServicePattern})
			continue
		}
		for _, svc := range lookup.Services(h) {
			if MatchGlob(ref.ServicePattern, svc) {
				out = append(out, NodeID{HostName: h, ServiceDesc: svc})
			}
		}
	}
	return out
}

type parser struct {
	src   string
	pos   int
	depth int
}

func (p *parser) enterDepth() error {
	p.depth++
	if p.depth > maxParseDepth {
		return fmt.Errorf("bp_rule nesting depth exceeds maximum of %d", maxParseDepth)
	}
	return nil
}

func (p *parser) leaveDepth() {
	p.depth--
}

func (p *parser) skipWS() {
	for p.pos < len(p.src) {
		b := p.src[p.pos]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f' {
			p.pos++
			continue
		}
		if b < utf8.RuneSelf {
			break
		}
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		if !unicode.IsSpace(r) {
			break
		}
		p.pos += size
	}
}

func (p *parser) peek() byte {
	p.skipWS()
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *parser) parseOr() (Node, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	if p.peek() != '|' {
		return left, nil
	}
	items := []Node{left}
	for p.peek() == '|' {
		p.pos++
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		items = append(items, right)
	}
	return OrNode{Items: items}, nil
}

func (p *parser) parseAnd() (Node, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	if p.peek() != '&' {
		return left, nil
	}
	items := []Node{left}
	for p.peek() == '&' {
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		items = append(items, right)
	}
	return AndNode{Items: items}, nil
}

func (p *parser) parseUnary() (Node, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return nil, fmt.Errorf("unexpected end of bp_rule expression")
	}
	switch p.src[p.pos] {
	case '!':
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
		p.pos++
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return NotNode{Inner: inner}, nil
	case '(':
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
		p.pos++
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek() != ')' {
			return nil, fmt.Errorf("missing closing ')' at position %d", p.pos)
		}
		p.pos++
		return inner, nil
	}

	minOK, ok, err := p.tryParseThresholdHeader()
	if err != nil {
		return nil, err
	}
	if ok {
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
		return p.parseThresholdBody(minOK)
	}
	return p.parseRef(true)
}

func (p *parser) tryParseThresholdHeader() (int, bool, error) {
	saved := p.pos
	p.skipWS()
	start := p.pos
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == start {
		p.pos = saved
		return 0, false, nil
	}
	numStr := p.src[start:p.pos]
	p.skipWS()
	if p.pos+3 <= len(p.src) && strings.EqualFold(p.src[p.pos:p.pos+3], "of:") {
		n, err := strconv.Atoi(numStr)
		if err != nil {
			return 0, true, fmt.Errorf("invalid threshold count %q: %w", numStr, err)
		}
		p.pos += 3
		return n, true, nil
	}
	p.pos = saved
	return 0, false, nil
}

func (p *parser) parseThresholdBody(minOK int) (Node, error) {
	if minOK <= 0 {
		return nil, fmt.Errorf("threshold count must be positive, got %d", minOK)
	}
	var items []Node
	for {
		item, err := p.parseThresholdItem()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if p.peek() == ',' {
			p.pos++
			continue
		}
		break
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("threshold expression requires at least one item")
	}
	hasWildcard := false
	for _, it := range items {
		if _, _, ok := unwrapThresholdWildcardRef(it); ok {
			hasWildcard = true
			break
		}
	}
	if !hasWildcard && minOK > len(items) {
		return nil, fmt.Errorf("threshold %d exceeds item count %d", minOK, len(items))
	}
	return ThresholdNode{MinOK: minOK, Items: items}, nil
}

// parseThresholdItem parses a single item inside "N of: ...":
//
//	item := '(' expr ')' | '!' item | thresholdExpr | singleRef
//
// Parentheses disambiguate host,service pairs from separate threshold items.
func (p *parser) parseThresholdItem() (Node, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return nil, fmt.Errorf("unexpected end of threshold expression")
	}
	switch p.src[p.pos] {
	case '(':
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
		p.pos++
		item, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek() != ')' {
			return nil, fmt.Errorf("missing closing ')' in threshold item at position %d", p.pos)
		}
		p.pos++
		return item, nil
	case '!':
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
		p.pos++
		inner, err := p.parseThresholdItem()
		if err != nil {
			return nil, err
		}
		return NotNode{Inner: inner}, nil
	}
	nestedMin, ok, err := p.tryParseThresholdHeader()
	if err != nil {
		return nil, err
	}
	if ok {
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
		return p.parseThresholdBody(nestedMin)
	}
	return p.parseRef(false)
}

func (p *parser) parseRef(allowCommaService bool) (Node, error) {
	host, err := p.readAtom()
	if err != nil {
		return nil, err
	}
	var svc string
	if allowCommaService && p.peek() == ',' {
		p.pos++
		svc, err = p.readAtom()
		if err != nil {
			return nil, fmt.Errorf("expected service name after ',' in %q: %w", host, err)
		}
	}
	return RefNode{HostPattern: host, ServicePattern: svc}, nil
}

func (p *parser) readAtom() (string, error) {
	p.skipWS()
	start := p.pos
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == '&' || ch == '|' || ch == '(' || ch == ')' || ch == '!' || ch == ',' {
			break
		}
		p.pos++
	}
	raw := strings.TrimSpace(p.src[start:p.pos])
	if raw == "" {
		return "", fmt.Errorf("expected identifier at position %d", start)
	}
	return raw, nil
}
