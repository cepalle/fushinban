// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
)

// CompiledTrigger holds a pre-parsed Condition AST (including compiled regexes)
// and pre-parsed action payload so hot-path Evaluate runs in O(AST_nodes) with zero
// re-lexing or regexp.Compile calls.
type CompiledTrigger struct {
	Name           string
	Enabled        bool
	Condition      Condition
	Action         string
	ExitCode       int
	ExitCodeValid  bool
	OutputTemplate string
	HasOutputVar   bool
	AddMetrics     []domain.PerfMetric
	BusinessImpact domain.BusinessImpact
	BIValid        bool
}

type triggerCacheKey struct {
	name      string
	condition string
	action    string
	target    string
	value     string
	enabled   bool
}

var compiledTriggerCache sync.Map // map[triggerCacheKey]*CompiledTrigger

// Compile pre-parses a declarative Trigger into a reusable CompiledTrigger.
func Compile(t domain.Trigger) (*CompiledTrigger, error) {
	cond, err := ParseCondition(t.Condition)
	if err != nil {
		return nil, fmt.Errorf("invalid condition %q: %w", t.Condition, err)
	}
	ct := &CompiledTrigger{
		Name:      t.Name,
		Enabled:   t.Enabled,
		Condition: cond,
		Action:    strings.ToLower(strings.TrimSpace(t.Action)),
	}
	switch ct.Action {
	case ActionSetExitCode:
		if code, err := strconv.Atoi(strings.TrimSpace(t.Value)); err == nil && code >= 0 && code <= 3 {
			ct.ExitCode = code
			ct.ExitCodeValid = true
		}
	case ActionSetOutput:
		ct.OutputTemplate = t.Value
		ct.HasOutputVar = strings.Contains(t.Value, "$OUTPUT$")
	case ActionAddMetric:
		if metrics, err := parseTriggerMetrics(t.Target, t.Value); err == nil {
			ct.AddMetrics = metrics
		}
	case ActionSetBusinessImpact:
		if bi, err := strconv.Atoi(strings.TrimSpace(t.Value)); err == nil &&
			bi >= int(domain.ImpactMinimal) && bi <= int(domain.ImpactCritical) {
			ct.BusinessImpact = domain.BusinessImpact(bi)
			ct.BIValid = true
		}
	}
	return ct, nil
}

func getCompiledTrigger(t domain.Trigger) *CompiledTrigger {
	key := triggerCacheKey{
		name:      t.Name,
		condition: t.Condition,
		action:    t.Action,
		target:    t.Target,
		value:     t.Value,
		enabled:   t.Enabled,
	}
	if cached, ok := compiledTriggerCache.Load(key); ok {
		return cached.(*CompiledTrigger)
	}
	ct, err := Compile(t)
	if err != nil {
		return nil
	}
	compiledTriggerCache.Store(key, ct)
	return ct
}

// Supported safe declarative trigger actions.
const (
	ActionSetExitCode       = "set_exit_code"
	ActionSetOutput         = "set_output"
	ActionAddMetric         = "add_metric"
	ActionSetBusinessImpact = "set_business_impact"
)

// ValidAction reports whether action is a recognized safe trigger action.
func ValidAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case ActionSetExitCode, ActionSetOutput, ActionAddMetric, ActionSetBusinessImpact:
		return true
	default:
		return false
	}
}

// ValidateTrigger verifies condition syntax, action name, and action value.
func ValidateTrigger(t domain.Trigger) error {
	if strings.TrimSpace(t.Condition) == "" {
		return fmt.Errorf("missing condition")
	}
	if _, err := ParseCondition(t.Condition); err != nil {
		return fmt.Errorf("invalid condition %q: %w", t.Condition, err)
	}
	action := strings.ToLower(strings.TrimSpace(t.Action))
	switch action {
	case ActionSetExitCode:
		code, err := strconv.Atoi(strings.TrimSpace(t.Value))
		if err != nil || code < 0 || code > 3 {
			return fmt.Errorf("set_exit_code value %q must be an integer between 0 and 3", t.Value)
		}
	case ActionSetOutput:
		if strings.TrimSpace(t.Value) == "" {
			return fmt.Errorf("set_output requires non-empty value")
		}
	case ActionAddMetric:
		if _, err := parseTriggerMetrics(t.Target, t.Value); err != nil {
			return fmt.Errorf("invalid add_metric value %q: %w", t.Value, err)
		}
	case ActionSetBusinessImpact:
		bi, err := strconv.Atoi(strings.TrimSpace(t.Value))
		if err != nil || bi < int(domain.ImpactMinimal) || bi > int(domain.ImpactCritical) {
			return fmt.Errorf("set_business_impact value %q must be an integer between 0 and 5", t.Value)
		}
	default:
		return fmt.Errorf("unsupported action %q (expected set_exit_code, set_output, add_metric, or set_business_impact)", t.Action)
	}
	return nil
}

// EvalInput supplies check result context to the trigger engine.
type EvalInput struct {
	ObjectType     domain.ObjectType
	HostName       string
	ServiceDesc    string
	State          string
	ExitCode       int
	Output         string
	Perfdata       []domain.PerfMetric
	BusinessImpact domain.BusinessImpact
}

// EvalOutput captures the resulting check outcome after applying triggers.
type EvalOutput struct {
	ExitCode        int
	Output          string
	Perfdata        []domain.PerfMetric
	BusinessImpact  domain.BusinessImpact
	MatchedTriggers []string
}

// Condition is a compiled declarative boolean expression over EvalInput.
type Condition interface {
	Eval(input EvalInput) bool
	String() string
}

// Evaluate runs all enabled triggers in order against input using cached
// precompiled ASTs/regexes and copy-on-write perfdata (zero perfdata cloning
// unless an add_metric action fires).
func Evaluate(triggers []domain.Trigger, input EvalInput) EvalOutput {
	cur := input

	upperState := strings.ToUpper(strings.TrimSpace(cur.State))
	isHost := cur.ObjectType == domain.ObjectHost ||
		upperState == "UP" || upperState == "DOWN" || upperState == "UNREACHABLE"
	if upperState == "" {
		cur.State = deriveStateName(isHost, cur.ExitCode)
	} else {
		cur.State = upperState
	}

	out := EvalOutput{
		ExitCode:       cur.ExitCode,
		Output:         cur.Output,
		Perfdata:       input.Perfdata,
		BusinessImpact: cur.BusinessImpact,
	}
	perfCloned := false

	for _, t := range triggers {
		if !t.Enabled {
			continue
		}
		ct := getCompiledTrigger(t)
		if ct == nil || !ct.Condition.Eval(cur) {
			continue
		}

		out.MatchedTriggers = append(out.MatchedTriggers, ct.Name)

		switch ct.Action {
		case ActionSetExitCode:
			if ct.ExitCodeValid {
				out.ExitCode = ct.ExitCode
				cur.ExitCode = ct.ExitCode
				cur.State = deriveStateName(isHost, ct.ExitCode)
			}
		case ActionSetOutput:
			replaced := ct.OutputTemplate
			if ct.HasOutputVar {
				replaced = strings.ReplaceAll(ct.OutputTemplate, "$OUTPUT$", out.Output)
			}
			out.Output = replaced
			cur.Output = replaced
		case ActionAddMetric:
			if len(ct.AddMetrics) > 0 {
				if !perfCloned {
					out.Perfdata = clonePerfMetrics(input.Perfdata)
					perfCloned = true
				}
				out.Perfdata = append(out.Perfdata, clonePerfMetrics(ct.AddMetrics)...)
				cur.Perfdata = out.Perfdata
			}
		case ActionSetBusinessImpact:
			if ct.BIValid {
				out.BusinessImpact = ct.BusinessImpact
				cur.BusinessImpact = ct.BusinessImpact
			}
		}
	}

	return out
}

// EvaluateCompiled evaluates precompiled triggers directly without cache lookups.
func EvaluateCompiled(triggers []*CompiledTrigger, input EvalInput) EvalOutput {
	cur := input
	upperState := strings.ToUpper(strings.TrimSpace(cur.State))
	isHost := cur.ObjectType == domain.ObjectHost ||
		upperState == "UP" || upperState == "DOWN" || upperState == "UNREACHABLE"
	if upperState == "" {
		cur.State = deriveStateName(isHost, cur.ExitCode)
	} else {
		cur.State = upperState
	}

	out := EvalOutput{
		ExitCode:       cur.ExitCode,
		Output:         cur.Output,
		Perfdata:       input.Perfdata,
		BusinessImpact: cur.BusinessImpact,
	}
	perfCloned := false

	for _, ct := range triggers {
		if ct == nil || !ct.Enabled || ct.Condition == nil {
			continue
		}
		if !ct.Condition.Eval(cur) {
			continue
		}
		out.MatchedTriggers = append(out.MatchedTriggers, ct.Name)
		switch ct.Action {
		case ActionSetExitCode:
			if ct.ExitCodeValid {
				out.ExitCode = ct.ExitCode
				cur.ExitCode = ct.ExitCode
				cur.State = deriveStateName(isHost, ct.ExitCode)
			}
		case ActionSetOutput:
			replaced := ct.OutputTemplate
			if ct.HasOutputVar {
				replaced = strings.ReplaceAll(ct.OutputTemplate, "$OUTPUT$", out.Output)
			}
			out.Output = replaced
			cur.Output = replaced
		case ActionAddMetric:
			if len(ct.AddMetrics) > 0 {
				if !perfCloned {
					out.Perfdata = clonePerfMetrics(input.Perfdata)
					perfCloned = true
				}
				out.Perfdata = append(out.Perfdata, clonePerfMetrics(ct.AddMetrics)...)
				cur.Perfdata = out.Perfdata
			}
		case ActionSetBusinessImpact:
			if ct.BIValid {
				out.BusinessImpact = ct.BusinessImpact
				cur.BusinessImpact = ct.BusinessImpact
			}
		}
	}
	return out
}

func deriveStateName(isHost bool, exitCode int) string {
	if isHost {
		switch exitCode {
		case 0:
			return "UP"
		case 1:
			return "DOWN"
		case 2:
			return "UNREACHABLE"
		default:
			return "UNKNOWN"
		}
	}
	switch exitCode {
	case 0:
		return "OK"
	case 1:
		return "WARNING"
	case 2:
		return "CRITICAL"
	default:
		return "UNKNOWN"
	}
}

func clonePerfMetrics(in []domain.PerfMetric) []domain.PerfMetric {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.PerfMetric, len(in))
	for i, m := range in {
		cp := m
		if m.Warn != nil {
			v := *m.Warn
			cp.Warn = &v
		}
		if m.Crit != nil {
			v := *m.Crit
			cp.Crit = &v
		}
		if m.Min != nil {
			v := *m.Min
			cp.Min = &v
		}
		if m.Max != nil {
			v := *m.Max
			cp.Max = &v
		}
		out[i] = cp
	}
	return out
}

func parseTriggerMetrics(target, value string) ([]domain.PerfMetric, error) {
	val := strings.TrimSpace(value)
	if val == "" {
		return nil, fmt.Errorf("add_metric requires non-empty value")
	}
	raw := val
	if !strings.Contains(val, "=") && strings.TrimSpace(target) != "" {
		label := strings.TrimSpace(target)
		if strings.ContainsAny(label, " \t") && !strings.HasPrefix(label, "'") {
			label = "'" + strings.ReplaceAll(label, "'", "''") + "'"
		}
		raw = label + "=" + val
	}
	metrics, err := perfdata.Parse(raw)
	if err != nil {
		return nil, err
	}
	if len(metrics) == 0 {
		return nil, fmt.Errorf("no perfdata metrics parsed from %q", raw)
	}
	return metrics, nil
}

// --- AST Nodes ---

type orNode struct {
	left, right Condition
}

func (n *orNode) Eval(in EvalInput) bool { return n.left.Eval(in) || n.right.Eval(in) }
func (n *orNode) String() string         { return fmt.Sprintf("(%s || %s)", n.left, n.right) }

type andNode struct {
	left, right Condition
}

func (n *andNode) Eval(in EvalInput) bool { return n.left.Eval(in) && n.right.Eval(in) }
func (n *andNode) String() string         { return fmt.Sprintf("(%s && %s)", n.left, n.right) }

type notNode struct {
	inner Condition
}

func (n *notNode) Eval(in EvalInput) bool { return !n.inner.Eval(in) }
func (n *notNode) String() string         { return fmt.Sprintf("!(%s)", n.inner) }

type fieldKind int

const (
	fieldState fieldKind = iota
	fieldExitCode
	fieldOutput
	fieldHost
	fieldService
	fieldMetric
	fieldBusinessImpact
)

func (k fieldKind) isNumeric() bool {
	return k == fieldExitCode || k == fieldMetric || k == fieldBusinessImpact
}

type compOp int

const (
	opEq compOp = iota
	opNeq
	opLt
	opLte
	opGt
	opGte
	opRegex
	opNotRegex
)

func (o compOp) String() string {
	switch o {
	case opEq:
		return "=="
	case opNeq:
		return "!="
	case opLt:
		return "<"
	case opLte:
		return "<="
	case opGt:
		return ">"
	case opGte:
		return ">="
	case opRegex:
		return "~"
	case opNotRegex:
		return "!~"
	default:
		return "?"
	}
}

type cmpNode struct {
	field       fieldKind
	metricLabel string
	op          compOp
	strVal      string
	numVal      float64
	re          *regexp.Regexp
}

func (c *cmpNode) String() string {
	lhs := c.lhsName()
	if c.field.isNumeric() {
		return fmt.Sprintf("%s %s %g", lhs, c.op, c.numVal)
	}
	return fmt.Sprintf("%s %s %q", lhs, c.op, c.strVal)
}

func (c *cmpNode) lhsName() string {
	switch c.field {
	case fieldState:
		return "state"
	case fieldExitCode:
		return "exit_code"
	case fieldOutput:
		return "output"
	case fieldHost:
		return "host"
	case fieldService:
		return "service"
	case fieldMetric:
		return fmt.Sprintf("metric(%q)", c.metricLabel)
	case fieldBusinessImpact:
		return "business_impact"
	default:
		return "unknown"
	}
}

func (c *cmpNode) Eval(in EvalInput) bool {
	if c.field.isNumeric() {
		lhs, ok := c.resolveNumber(in)
		if !ok {
			return false
		}
		switch c.op {
		case opEq:
			return lhs == c.numVal
		case opNeq:
			return lhs != c.numVal
		case opLt:
			return lhs < c.numVal
		case opLte:
			return lhs <= c.numVal
		case opGt:
			return lhs > c.numVal
		case opGte:
			return lhs >= c.numVal
		default:
			return false
		}
	}

	lhs := c.resolveString(in)
	switch c.op {
	case opEq:
		if c.field == fieldState {
			return strings.EqualFold(lhs, c.strVal)
		}
		return lhs == c.strVal
	case opNeq:
		if c.field == fieldState {
			return !strings.EqualFold(lhs, c.strVal)
		}
		return lhs != c.strVal
	case opLt:
		return lhs < c.strVal
	case opLte:
		return lhs <= c.strVal
	case opGt:
		return lhs > c.strVal
	case opGte:
		return lhs >= c.strVal
	case opRegex:
		return c.re != nil && c.re.MatchString(lhs)
	case opNotRegex:
		return c.re != nil && !c.re.MatchString(lhs)
	default:
		return false
	}
}

func (c *cmpNode) resolveNumber(in EvalInput) (float64, bool) {
	switch c.field {
	case fieldExitCode:
		return float64(in.ExitCode), true
	case fieldBusinessImpact:
		return float64(in.BusinessImpact), true
	case fieldMetric:
		for i := len(in.Perfdata) - 1; i >= 0; i-- {
			if in.Perfdata[i].Label == c.metricLabel {
				return in.Perfdata[i].Value, true
			}
		}
		return 0, false
	default:
		return 0, false
	}
}

func (c *cmpNode) resolveString(in EvalInput) string {
	switch c.field {
	case fieldState:
		if s := strings.TrimSpace(in.State); s != "" {
			return strings.ToUpper(s)
		}
		return deriveStateName(in.ObjectType == domain.ObjectHost, in.ExitCode)
	case fieldOutput:
		return in.Output
	case fieldHost:
		return in.HostName
	case fieldService:
		return in.ServiceDesc
	default:
		return ""
	}
}

// --- Lexer ---

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokLParen
	tokRParen
	tokAnd
	tokOr
	tokNot
	tokEq
	tokNeq
	tokLt
	tokLte
	tokGt
	tokGte
	tokRegex
	tokNotRegex
	tokIdent
	tokString
	tokNumber
)

type token struct {
	kind tokenKind
	text string
	pos  int
}

func tokenize(src string) ([]token, error) {
	var tokens []token
	i := 0
	n := len(src)

	for i < n {
		if unicode.IsSpace(rune(src[i])) {
			i++
			continue
		}
		start := i
		ch := src[i]

		switch ch {
		case '(':
			tokens = append(tokens, token{kind: tokLParen, text: "(", pos: start})
			i++
		case ')':
			tokens = append(tokens, token{kind: tokRParen, text: ")", pos: start})
			i++
		case '&':
			if i+1 < n && src[i+1] == '&' {
				tokens = append(tokens, token{kind: tokAnd, text: "&&", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokAnd, text: "&", pos: start})
				i++
			}
		case '|':
			if i+1 < n && src[i+1] == '|' {
				tokens = append(tokens, token{kind: tokOr, text: "||", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokOr, text: "|", pos: start})
				i++
			}
		case '!':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokNeq, text: "!=", pos: start})
				i += 2
			} else if i+1 < n && src[i+1] == '~' {
				tokens = append(tokens, token{kind: tokNotRegex, text: "!~", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokNot, text: "!", pos: start})
				i++
			}
		case '=':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokEq, text: "==", pos: start})
				i += 2
			} else if i+1 < n && src[i+1] == '~' {
				tokens = append(tokens, token{kind: tokRegex, text: "=~", pos: start})
				i += 2
			} else {
				return nil, fmt.Errorf("unexpected '=' at position %d (use '==' or '~')", start)
			}
		case '~':
			tokens = append(tokens, token{kind: tokRegex, text: "~", pos: start})
			i++
		case '<':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokLte, text: "<=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokLt, text: "<", pos: start})
				i++
			}
		case '>':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, token{kind: tokGte, text: ">=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, token{kind: tokGt, text: ">", pos: start})
				i++
			}
		case '"', '\'':
			quote := ch
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				c := src[i]
				if c == '\\' && i+1 < n {
					next := src[i+1]
					switch next {
					case '"', '\'', '\\':
						sb.WriteByte(next)
					case 'n':
						sb.WriteByte('\n')
					case 't':
						sb.WriteByte('\t')
					default:
						sb.WriteByte('\\')
						sb.WriteByte(next)
					}
					i += 2
					continue
				}
				if c == quote {
					closed = true
					i++
					break
				}
				sb.WriteByte(c)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string literal starting at position %d", start)
			}
			tokens = append(tokens, token{kind: tokString, text: sb.String(), pos: start})
		default:
			if isDigit(ch) || (ch == '-' && i+1 < n && isDigit(src[i+1])) {
				if ch == '-' {
					i++
				}
				hasDot := false
				for i < n && (isDigit(src[i]) || (src[i] == '.' && !hasDot)) {
					if src[i] == '.' {
						hasDot = true
					}
					i++
				}
				tokens = append(tokens, token{kind: tokNumber, text: src[start:i], pos: start})
			} else if isIdentStart(ch) {
				for i < n && isIdentPart(src[i]) {
					i++
				}
				tokens = append(tokens, token{kind: tokIdent, text: src[start:i], pos: start})
			} else {
				return nil, fmt.Errorf("unexpected character %q at position %d", ch, start)
			}
		}
	}

	tokens = append(tokens, token{kind: tokEOF, pos: n})
	return tokens, nil
}

func isDigit(ch byte) bool {
	return ch >= '0' && ch <= '9'
}

func isIdentStart(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}

func isIdentPart(ch byte) bool {
	return isIdentStart(ch) || isDigit(ch) || ch == '-' || ch == '.'
}

// --- Recursive-Descent Parser ---

// ParseCondition parses a safe declarative trigger condition expression.
// Grammar:
//
//	expr       := orExpr
//	orExpr     := andExpr ( ('||' | '|') andExpr )*
//	andExpr    := unaryExpr ( ('&&' | '&') unaryExpr )*
//	unaryExpr  := '!' unaryExpr | primary
//	primary    := '(' orExpr ')' | comparison
//	comparison := lhs op rhs
func ParseCondition(expr string) (Condition, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, fmt.Errorf("empty trigger condition")
	}
	tokens, err := tokenize(expr)
	if err != nil {
		return nil, err
	}
	p := &condParser{tokens: tokens}
	node, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if tok := p.peek(); tok.kind != tokEOF {
		return nil, fmt.Errorf("unexpected token %q at position %d", tok.text, tok.pos)
	}
	return node, nil
}

type condParser struct {
	tokens []token
	pos    int
}

func (p *condParser) peek() token {
	if p.pos >= len(p.tokens) {
		return token{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *condParser) next() token {
	tok := p.peek()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return tok
}

func (p *condParser) parseOr() (Condition, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &orNode{left: left, right: right}
	}
	return left, nil
}

func (p *condParser) parseAnd() (Condition, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokAnd {
		p.next()
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = &andNode{left: left, right: right}
	}
	return left, nil
}

func (p *condParser) parseUnary() (Condition, error) {
	if p.peek().kind == tokNot {
		p.next()
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &notNode{inner: inner}, nil
	}
	return p.parsePrimary()
}

func (p *condParser) parsePrimary() (Condition, error) {
	tok := p.peek()
	if tok.kind == tokLParen {
		p.next()
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if closeTok := p.peek(); closeTok.kind != tokRParen {
			return nil, fmt.Errorf("expected ')' at position %d", closeTok.pos)
		}
		p.next()
		return inner, nil
	}
	return p.parseComparison()
}

func (p *condParser) parseComparison() (Condition, error) {
	lhsTok := p.next()
	if lhsTok.kind != tokIdent {
		if lhsTok.kind == tokEOF {
			return nil, fmt.Errorf("unexpected end of condition at position %d", lhsTok.pos)
		}
		return nil, fmt.Errorf("expected field identifier at position %d, got %q", lhsTok.pos, lhsTok.text)
	}

	var field fieldKind
	var metricLabel string
	switch strings.ToLower(lhsTok.text) {
	case "state":
		field = fieldState
	case "exit_code":
		field = fieldExitCode
	case "output":
		field = fieldOutput
	case "host":
		field = fieldHost
	case "service":
		field = fieldService
	case "business_impact":
		field = fieldBusinessImpact
	case "metric":
		field = fieldMetric
		if p.peek().kind != tokLParen {
			return nil, fmt.Errorf("expected '(' after metric at position %d", p.peek().pos)
		}
		p.next()
		argTok := p.next()
		if argTok.kind != tokString && argTok.kind != tokIdent {
			return nil, fmt.Errorf("expected metric label string at position %d", argTok.pos)
		}
		if strings.TrimSpace(argTok.text) == "" {
			return nil, fmt.Errorf("metric label cannot be empty at position %d", argTok.pos)
		}
		metricLabel = argTok.text
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("expected ')' after metric label at position %d", p.peek().pos)
		}
		p.next()
	default:
		return nil, fmt.Errorf("unknown field %q at position %d", lhsTok.text, lhsTok.pos)
	}

	opTok := p.next()
	var op compOp
	switch opTok.kind {
	case tokEq:
		op = opEq
	case tokNeq:
		op = opNeq
	case tokLt:
		op = opLt
	case tokLte:
		op = opLte
	case tokGt:
		op = opGt
	case tokGte:
		op = opGte
	case tokRegex:
		op = opRegex
	case tokNotRegex:
		op = opNotRegex
	default:
		if opTok.kind == tokEOF {
			return nil, fmt.Errorf("expected comparison operator after %q at position %d", lhsTok.text, opTok.pos)
		}
		return nil, fmt.Errorf("expected comparison operator at position %d, got %q", opTok.pos, opTok.text)
	}

	rhsTok := p.next()
	if rhsTok.kind != tokString && rhsTok.kind != tokNumber && rhsTok.kind != tokIdent {
		if rhsTok.kind == tokEOF {
			return nil, fmt.Errorf("expected value after %q at position %d", opTok.text, rhsTok.pos)
		}
		return nil, fmt.Errorf("expected literal value after %q at position %d, got %q", opTok.text, rhsTok.pos, rhsTok.text)
	}

	node := &cmpNode{
		field:       field,
		metricLabel: metricLabel,
		op:          op,
	}

	if field.isNumeric() {
		if op == opRegex || op == opNotRegex {
			return nil, fmt.Errorf("regex operator %q is not valid for numeric field %s", op, node.lhsName())
		}
		if rhsTok.kind != tokNumber {
			return nil, fmt.Errorf("expected numeric literal for %s at position %d, got %q", node.lhsName(), rhsTok.pos, rhsTok.text)
		}
		val, err := strconv.ParseFloat(rhsTok.text, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q at position %d: %w", rhsTok.text, rhsTok.pos, err)
		}
		node.numVal = val
		return node, nil
	}

	node.strVal = rhsTok.text
	if op == opRegex || op == opNotRegex {
		re, err := regexp.Compile(node.strVal)
		if err != nil {
			return nil, fmt.Errorf("invalid regex %q at position %d: %w", node.strVal, rhsTok.pos, err)
		}
		node.re = re
	}
	return node, nil
}
