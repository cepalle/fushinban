// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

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
	if len(expr) > maxSourceBytes {
		return nil, fmt.Errorf("trigger condition exceeds maximum length of %d bytes", maxSourceBytes)
	}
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

const (
	maxASTDepth        = 64
	maxTriggerRegexLen = 256
)

type condParser struct {
	tokens []token
	pos    int
	depth  int
}

func (p *condParser) enterDepth() error {
	p.depth++
	if p.depth > maxASTDepth {
		return fmt.Errorf("trigger condition nesting depth exceeds maximum of %d", maxASTDepth)
	}
	return nil
}

func (p *condParser) leaveDepth() {
	p.depth--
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
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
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
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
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
	var strFn strTransform
	var absNum bool
	lhsLower := strings.ToLower(lhsTok.text)

	switch lhsLower {
	case "contains":
		return p.parseContains(lhsTok.pos)
	case "lower", "upper":
		if lhsLower == "lower" {
			strFn = strFnLower
		} else {
			strFn = strFnUpper
		}
		if p.peek().kind != tokLParen {
			return nil, fmt.Errorf("expected '(' after %s at position %d", lhsLower, p.peek().pos)
		}
		p.next()
		innerTok := p.next()
		var ok bool
		field, ok = parseStringFieldKind(innerTok.text)
		if innerTok.kind != tokIdent || !ok {
			return nil, fmt.Errorf("expected string field inside %s() at position %d, got %q", lhsLower, innerTok.pos, innerTok.text)
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("expected ')' after %s(%s) at position %d", lhsLower, innerTok.text, p.peek().pos)
		}
		p.next()
	case "abs":
		absNum = true
		if p.peek().kind != tokLParen {
			return nil, fmt.Errorf("expected '(' after abs at position %d", p.peek().pos)
		}
		p.next()
		var err error
		field, metricLabel, err = p.parseNumericField()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("expected ')' after abs() argument at position %d", p.peek().pos)
		}
		p.next()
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
		var err error
		metricLabel, err = p.parseMetricArg()
		if err != nil {
			return nil, err
		}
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
		strFn:       strFn,
		absNum:      absNum,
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
	if field == fieldState && strFn == strFnNone && (op == opEq || op == opNeq) {
		node.strVal = strings.ToUpper(strings.TrimSpace(rhsTok.text))
	}
	if op == opRegex || op == opNotRegex {
		if len(node.strVal) > maxTriggerRegexLen {
			return nil, fmt.Errorf("regex pattern exceeds maximum length of %d bytes at position %d", maxTriggerRegexLen, rhsTok.pos)
		}
		re, err := regexp.Compile(node.strVal)
		if err != nil {
			return nil, fmt.Errorf("invalid regex %q at position %d: %w", node.strVal, rhsTok.pos, err)
		}
		node.re = re
	}
	return node, nil
}

func parseStringFieldKind(ident string) (fieldKind, bool) {
	switch strings.ToLower(ident) {
	case "state":
		return fieldState, true
	case "output":
		return fieldOutput, true
	case "host":
		return fieldHost, true
	case "service":
		return fieldService, true
	default:
		return 0, false
	}
}

func (p *condParser) parseNumericField() (fieldKind, string, error) {
	tok := p.next()
	if tok.kind != tokIdent {
		return 0, "", fmt.Errorf("expected numeric field at position %d, got %q", tok.pos, tok.text)
	}
	switch strings.ToLower(tok.text) {
	case "exit_code":
		return fieldExitCode, "", nil
	case "business_impact":
		return fieldBusinessImpact, "", nil
	case "metric":
		label, err := p.parseMetricArg()
		if err != nil {
			return 0, "", err
		}
		return fieldMetric, label, nil
	default:
		return 0, "", fmt.Errorf("expected numeric field at position %d, got %q", tok.pos, tok.text)
	}
}

func (p *condParser) parseMetricArg() (string, error) {
	if p.peek().kind != tokLParen {
		return "", fmt.Errorf("expected '(' after metric at position %d", p.peek().pos)
	}
	p.next()
	argTok := p.next()
	if argTok.kind != tokString && argTok.kind != tokIdent {
		return "", fmt.Errorf("expected metric label string at position %d", argTok.pos)
	}
	if strings.TrimSpace(argTok.text) == "" {
		return "", fmt.Errorf("metric label cannot be empty at position %d", argTok.pos)
	}
	if p.peek().kind != tokRParen {
		return "", fmt.Errorf("expected ')' after metric label at position %d", p.peek().pos)
	}
	p.next()
	return argTok.text, nil
}

func (p *condParser) parseContains(pos int) (Condition, error) {
	if err := p.enterDepth(); err != nil {
		return nil, err
	}
	defer p.leaveDepth()
	if p.peek().kind != tokLParen {
		return nil, fmt.Errorf("expected '(' after contains at position %d", p.peek().pos)
	}
	p.next()
	hay, err := p.parseStrExpr()
	if err != nil {
		return nil, err
	}
	if comma := p.peek(); comma.kind != tokComma {
		return nil, fmt.Errorf("expected ',' in contains() at position %d", comma.pos)
	}
	p.next()
	needle, err := p.parseStrExpr()
	if err != nil {
		return nil, err
	}
	if closeTok := p.peek(); closeTok.kind != tokRParen {
		return nil, fmt.Errorf("expected ')' after contains() at position %d (started at %d)", closeTok.pos, pos)
	}
	p.next()
	return &containsNode{haystack: hay, needle: needle}, nil
}

func (p *condParser) parseStrExpr() (*strExpr, error) {
	tok := p.next()
	if tok.kind == tokString {
		return &strExpr{isLiteral: true, literal: tok.text}, nil
	}
	if tok.kind != tokIdent {
		return nil, fmt.Errorf("expected string expression at position %d, got %q", tok.pos, tok.text)
	}
	lower := strings.ToLower(tok.text)
	if lower == "lower" || lower == "upper" {
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()
		fn := strFnLower
		if lower == "upper" {
			fn = strFnUpper
		}
		if p.peek().kind != tokLParen {
			return nil, fmt.Errorf("expected '(' after %s at position %d", lower, p.peek().pos)
		}
		p.next()
		inner, err := p.parseStrExpr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("expected ')' after %s() at position %d", lower, p.peek().pos)
		}
		p.next()
		return &strExpr{fn: fn, inner: inner}, nil
	}
	field, ok := parseStringFieldKind(tok.text)
	if !ok {
		return nil, fmt.Errorf("expected string field or literal at position %d, got %q", tok.pos, tok.text)
	}
	return &strExpr{field: field}, nil
}
