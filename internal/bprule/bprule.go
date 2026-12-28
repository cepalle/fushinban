// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/cepalle/shinken-go/internal/domain"
)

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
	kind     compiledKind
	label    string
	minOK    int
	refs     []NodeID       // populated for cKindRef
	children []compiledNode // populated for cKindNot / cKindAnd / cKindOr / cKindThreshold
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
		for _, id := range ids {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				*deps = append(*deps, id)
			}
		}
		return compiledNode{kind: cKindRef, label: n.String(), refs: ids}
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
		ch := make([]compiledNode, len(n.Items))
		for i, it := range n.Items {
			ch[i] = compileNode(it, lookup, seen, deps)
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
		okCount := 0
		nonCritCount := 0
		total := len(n.children)
		for i := range n.children {
			st := evalCompiledState(&n.children[i], lookup)
			if st == domain.ServiceOK {
				okCount++
				nonCritCount++
				if okCount >= n.minOK {
					return domain.ServiceOK
				}
			} else if st == domain.ServiceWarning {
				nonCritCount++
			}
			remaining := total - (i + 1)
			if nonCritCount+remaining < n.minOK {
				return domain.ServiceCritical
			}
		}
		if okCount >= n.minOK {
			return domain.ServiceOK
		}
		if nonCritCount >= n.minOK {
			return domain.ServiceWarning
		}
		return domain.ServiceCritical
	default:
		return domain.ServiceUnknown
	}
}

const maxExplParts = 16

// Evaluate evaluates a precompiled rule returning state, bounded explanation, and cached dependencies.
func (c *CompiledRule) Evaluate(lookup StateLookup) EvalResult {
	if c == nil {
		return EvalResult{State: domain.ServiceUnknown, Explanation: "nil compiled bp_rule"}
	}
	st, expl := evalCompiledWithExpl(&c.root, lookup)
	return EvalResult{
		State:        st,
		Explanation:  expl,
		Dependencies: c.Dependencies,
	}
}

func evalCompiledWithExpl(n *compiledNode, lookup StateLookup) (domain.ServiceState, string) {
	switch n.kind {
	case cKindRef:
		if len(n.refs) == 0 {
			return domain.ServiceUnknown, fmt.Sprintf("no match for %s", n.label)
		}
		if len(n.refs) == 1 {
			id := n.refs[0]
			st := lookupNodeState(id, lookup)
			return st, id.String() + "=" + st.String()
		}
		worst := domain.ServiceOK
		capParts := len(n.refs)
		if capParts > maxExplParts {
			capParts = maxExplParts
		}
		parts := make([]string, 0, capParts+1)
		for i, id := range n.refs {
			st := lookupNodeState(id, lookup)
			if st.Severity() > worst.Severity() {
				worst = st
			}
			if i < maxExplParts {
				parts = append(parts, id.String()+"="+st.String())
			}
		}
		if len(n.refs) > maxExplParts {
			parts = append(parts, fmt.Sprintf("+%d more", len(n.refs)-maxExplParts))
		}
		return worst, fmt.Sprintf("%s -> %s (%s)", n.label, worst.String(), strings.Join(parts, ", "))
	case cKindNot:
		if len(n.children) == 0 {
			return domain.ServiceUnknown, "NOT()=UNKNOWN"
		}
		st, expl := evalCompiledWithExpl(&n.children[0], lookup)
		var inv domain.ServiceState
		switch st {
		case domain.ServiceOK:
			inv = domain.ServiceCritical
		case domain.ServiceCritical, domain.ServiceWarning:
			inv = domain.ServiceOK
		default:
			inv = domain.ServiceUnknown
		}
		return inv, fmt.Sprintf("NOT(%s)=%s", expl, inv.String())
	case cKindAnd:
		worst := domain.ServiceOK
		parts := make([]string, 0, min(len(n.children), maxExplParts)+1)
		for i := range n.children {
			st, expl := evalCompiledWithExpl(&n.children[i], lookup)
			if st.Severity() > worst.Severity() {
				worst = st
			}
			if i < maxExplParts {
				parts = append(parts, expl)
			}
		}
		if len(n.children) > maxExplParts {
			parts = append(parts, fmt.Sprintf("+%d more", len(n.children)-maxExplParts))
		}
		return worst, fmt.Sprintf("AND(%s)=%s", strings.Join(parts, " & "), worst.String())
	case cKindOr:
		if len(n.children) == 0 {
			return domain.ServiceUnknown, "OR()=UNKNOWN"
		}
		best := domain.ServiceCritical
		parts := make([]string, 0, min(len(n.children), maxExplParts)+1)
		for i := range n.children {
			st, expl := evalCompiledWithExpl(&n.children[i], lookup)
			if i == 0 || st.Severity() < best.Severity() {
				best = st
			}
			if i < maxExplParts {
				parts = append(parts, expl)
			}
		}
		if len(n.children) > maxExplParts {
			parts = append(parts, fmt.Sprintf("+%d more", len(n.children)-maxExplParts))
		}
		return best, fmt.Sprintf("OR(%s)=%s", strings.Join(parts, " | "), best.String())
	case cKindThreshold:
		okCount := 0
		nonCritCount := 0
		parts := make([]string, 0, min(len(n.children), maxExplParts)+1)
		for i := range n.children {
			st, expl := evalCompiledWithExpl(&n.children[i], lookup)
			if st == domain.ServiceOK {
				okCount++
			}
			if st == domain.ServiceOK || st == domain.ServiceWarning {
				nonCritCount++
			}
			if i < maxExplParts {
				parts = append(parts, expl)
			}
		}
		if len(n.children) > maxExplParts {
			parts = append(parts, fmt.Sprintf("+%d more", len(n.children)-maxExplParts))
		}
		var result domain.ServiceState
		switch {
		case okCount >= n.minOK:
			result = domain.ServiceOK
		case nonCritCount >= n.minOK:
			result = domain.ServiceWarning
		default:
			result = domain.ServiceCritical
		}
		return result, fmt.Sprintf("%d of %d OK (need %d): [%s]=%s", okCount, len(n.children), n.minOK, strings.Join(parts, ", "), result.String())
	default:
		return domain.ServiceUnknown, "unsupported bp_rule node"
	}
}

// Evaluate computes the aggregate ServiceState, explanation, and dependencies for node.
func Evaluate(node Node, lookup StateLookup) EvalResult {
	seen := make(map[NodeID]bool)
	var deps []NodeID
	state, expl := evalNode(node, lookup, seen, &deps)
	return EvalResult{
		State:        state,
		Explanation:  expl,
		Dependencies: deps,
	}
}

func evalNode(node Node, lookup StateLookup, seen map[NodeID]bool, deps *[]NodeID) (domain.ServiceState, string) {
	switch n := node.(type) {
	case RefNode:
		ids := expandRef(n, lookup)
		if len(ids) == 0 {
			return domain.ServiceUnknown, fmt.Sprintf("no match for %s", n.String())
		}
		if len(ids) == 1 {
			id := ids[0]
			if !seen[id] {
				seen[id] = true
				*deps = append(*deps, id)
			}
			st := lookupNodeState(id, lookup)
			return st, fmt.Sprintf("%s=%s", id.String(), st.String())
		}
		worst := domain.ServiceOK
		parts := make([]string, 0, len(ids))
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				*deps = append(*deps, id)
			}
			st := lookupNodeState(id, lookup)
			if st.Severity() > worst.Severity() {
				worst = st
			}
			parts = append(parts, fmt.Sprintf("%s=%s", id.String(), st.String()))
		}
		return worst, fmt.Sprintf("%s -> %s (%s)", n.String(), worst.String(), strings.Join(parts, ", "))

	case NotNode:
		st, expl := evalNode(n.Inner, lookup, seen, deps)
		var inv domain.ServiceState
		switch st {
		case domain.ServiceOK:
			inv = domain.ServiceCritical
		case domain.ServiceCritical, domain.ServiceWarning:
			inv = domain.ServiceOK
		default:
			inv = domain.ServiceUnknown
		}
		return inv, fmt.Sprintf("NOT(%s)=%s", expl, inv.String())

	case AndNode:
		worst := domain.ServiceOK
		parts := make([]string, 0, len(n.Items))
		for _, it := range n.Items {
			st, expl := evalNode(it, lookup, seen, deps)
			if st.Severity() > worst.Severity() {
				worst = st
			}
			parts = append(parts, expl)
		}
		return worst, fmt.Sprintf("AND(%s)=%s", strings.Join(parts, " & "), worst.String())

	case OrNode:
		best := domain.ServiceCritical
		hasItem := false
		parts := make([]string, 0, len(n.Items))
		for _, it := range n.Items {
			st, expl := evalNode(it, lookup, seen, deps)
			if !hasItem || st.Severity() < best.Severity() {
				best = st
				hasItem = true
			}
			parts = append(parts, expl)
		}
		if !hasItem {
			return domain.ServiceUnknown, "OR()=UNKNOWN"
		}
		return best, fmt.Sprintf("OR(%s)=%s", strings.Join(parts, " | "), best.String())

	case ThresholdNode:
		okCount := 0
		nonCritCount := 0
		parts := make([]string, 0, len(n.Items))
		for _, it := range n.Items {
			st, expl := evalNode(it, lookup, seen, deps)
			if st == domain.ServiceOK {
				okCount++
			}
			if st == domain.ServiceOK || st == domain.ServiceWarning {
				nonCritCount++
			}
			parts = append(parts, expl)
		}
		var result domain.ServiceState
		switch {
		case okCount >= n.MinOK:
			result = domain.ServiceOK
		case nonCritCount >= n.MinOK:
			result = domain.ServiceWarning
		default:
			result = domain.ServiceCritical
		}
		return result, fmt.Sprintf("%d of %d OK (need %d): [%s]=%s", okCount, len(n.Items), n.MinOK, strings.Join(parts, ", "), result.String())
	}
	return domain.ServiceUnknown, "unsupported bp_rule node"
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

func expandRef(ref RefNode, lookup StateLookup) []NodeID {
	hasWildHost := strings.ContainsAny(ref.HostPattern, "*?")
	hasWildSvc := strings.ContainsAny(ref.ServicePattern, "*?")

	if !hasWildHost && !hasWildSvc {
		return []NodeID{{HostName: ref.HostPattern, ServiceDesc: ref.ServicePattern}}
	}

	var matchedHosts []string
	if hasWildHost {
		for _, h := range lookup.Hosts() {
			if ok, _ := path.Match(ref.HostPattern, h); ok {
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
			if ok, _ := path.Match(ref.ServicePattern, svc); ok {
				out = append(out, NodeID{HostName: h, ServiceDesc: svc})
			}
		}
	}
	return out
}

type parser struct {
	src string
	pos int
}

func (p *parser) skipWS() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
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
	items := []Node{left}
	for p.peek() == '|' {
		p.pos++
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		items = append(items, right)
	}
	if len(items) == 1 {
		return left, nil
	}
	return OrNode{Items: items}, nil
}

func (p *parser) parseAnd() (Node, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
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
	if len(items) == 1 {
		return left, nil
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
		p.pos++
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return NotNode{Inner: inner}, nil
	case '(':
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

	if minOK, ok := p.tryParseThresholdHeader(); ok {
		return p.parseThresholdBody(minOK)
	}
	return p.parseRef(true)
}

func (p *parser) tryParseThresholdHeader() (int, bool) {
	saved := p.pos
	p.skipWS()
	start := p.pos
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == start {
		p.pos = saved
		return 0, false
	}
	numStr := p.src[start:p.pos]
	p.skipWS()
	if p.pos+3 <= len(p.src) && strings.EqualFold(p.src[p.pos:p.pos+3], "of:") {
		n, err := strconv.Atoi(numStr)
		if err == nil {
			p.pos += 3
			return n, true
		}
	}
	p.pos = saved
	return 0, false
}

func (p *parser) parseThresholdBody(minOK int) (Node, error) {
	if minOK <= 0 {
		return nil, fmt.Errorf("threshold count must be positive, got %d", minOK)
	}
	var items []Node
	for {
		p.skipWS()
		if p.pos >= len(p.src) {
			return nil, fmt.Errorf("unexpected end of threshold expression")
		}
		var item Node
		var err error
		switch p.src[p.pos] {
		case '(':
			p.pos++
			item, err = p.parseOr()
			if err != nil {
				return nil, err
			}
			if p.peek() != ')' {
				return nil, fmt.Errorf("missing closing ')' in threshold item at position %d", p.pos)
			}
			p.pos++
		case '!':
			p.pos++
			inner, err2 := p.parseThresholdItem()
			if err2 != nil {
				return nil, err2
			}
			item = NotNode{Inner: inner}
		default:
			item, err = p.parseThresholdItem()
			if err != nil {
				return nil, err
			}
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
	if minOK > len(items) {
		return nil, fmt.Errorf("threshold %d exceeds item count %d", minOK, len(items))
	}
	return ThresholdNode{MinOK: minOK, Items: items}, nil
}

// parseThresholdItem parses a ref inside "N of: ...".
// If two comma-separated tokens form a host,service pair vs separate hosts,
// parentheses disambiguate; unparenthesized host:service or plain host tokens are supported cleanly.
// Additionally, host,service inside threshold lists is parsed when written inside parentheses `(host,svc)`.
func (p *parser) parseThresholdItem() (Node, error) {
	return p.parseRef(false)
}

func (p *parser) parseRef(allowCommaService bool) (Node, error) {
	host, err := p.readAtom(true)
	if err != nil {
		return nil, err
	}
	var svc string
	if allowCommaService && p.peek() == ',' {
		p.pos++
		svc, err = p.readAtom(false)
		if err != nil {
			return nil, fmt.Errorf("expected service name after ',' in %q: %w", host, err)
		}
	}
	return RefNode{HostPattern: host, ServicePattern: svc}, nil
}

func (p *parser) readAtom(stopAtComma bool) (string, error) {
	p.skipWS()
	start := p.pos
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == '&' || ch == '|' || ch == '(' || ch == ')' || ch == '!' {
			break
		}
		if ch == ',' {
			break
		}
		p.pos++
	}
	raw := strings.TrimSpace(p.src[start:p.pos])
	if raw == "" {
		return "", fmt.Errorf("expected identifier at position %d", start)
	}
	_ = stopAtComma
	return raw, nil
}
