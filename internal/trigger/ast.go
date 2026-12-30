// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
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
	AddMetricsRaw  string
	BusinessImpact domain.BusinessImpact
	BIValid        bool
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
	PerfdataRaw    string
	BusinessImpact domain.BusinessImpact
}

// EvalOutput captures the resulting check outcome after applying triggers.
type EvalOutput struct {
	ExitCode        int
	Output          string
	Perfdata        []domain.PerfMetric
	PerfdataRaw     string
	BusinessImpact  domain.BusinessImpact
	MatchedTriggers []string
}

// Condition is a compiled declarative boolean expression over EvalInput.
type Condition interface {
	Eval(input EvalInput) bool
	evalPtr(input *EvalInput) bool
	String() string
}

// --- AST Nodes ---

type orNode struct {
	left, right Condition
}

func (n *orNode) Eval(in EvalInput) bool     { return n.evalPtr(&in) }
func (n *orNode) evalPtr(in *EvalInput) bool { return n.left.evalPtr(in) || n.right.evalPtr(in) }
func (n *orNode) String() string             { return fmt.Sprintf("(%s || %s)", n.left, n.right) }

type andNode struct {
	left, right Condition
}

func (n *andNode) Eval(in EvalInput) bool     { return n.evalPtr(&in) }
func (n *andNode) evalPtr(in *EvalInput) bool { return n.left.evalPtr(in) && n.right.evalPtr(in) }
func (n *andNode) String() string             { return fmt.Sprintf("(%s && %s)", n.left, n.right) }

type notNode struct {
	inner Condition
}

func (n *notNode) Eval(in EvalInput) bool     { return n.evalPtr(&in) }
func (n *notNode) evalPtr(in *EvalInput) bool { return !n.inner.evalPtr(in) }
func (n *notNode) String() string             { return fmt.Sprintf("!(%s)", n.inner) }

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

type strTransform int

const (
	strFnNone strTransform = iota
	strFnLower
	strFnUpper
)

type strExpr struct {
	isLiteral bool
	literal   string
	field     fieldKind
	fn        strTransform
	inner     *strExpr
}

func (e *strExpr) eval(in *EvalInput) string {
	if e == nil {
		return ""
	}
	if e.isLiteral {
		return e.literal
	}
	var s string
	switch e.fn {
	case strFnLower:
		s = strings.ToLower(e.inner.eval(in))
	case strFnUpper:
		s = strings.ToUpper(e.inner.eval(in))
	default:
		s = resolveStringField(e.field, in)
	}
	return s
}

func (e *strExpr) String() string {
	if e == nil {
		return ""
	}
	if e.isLiteral {
		return fmt.Sprintf("%q", e.literal)
	}
	switch e.fn {
	case strFnLower:
		return fmt.Sprintf("lower(%s)", e.inner)
	case strFnUpper:
		return fmt.Sprintf("upper(%s)", e.inner)
	default:
		return fieldKindName(e.field, "")
	}
}

type containsNode struct {
	haystack *strExpr
	needle   *strExpr
}

func (n *containsNode) Eval(in EvalInput) bool { return n.evalPtr(&in) }
func (n *containsNode) evalPtr(in *EvalInput) bool {
	return strings.Contains(n.haystack.eval(in), n.needle.eval(in))
}
func (n *containsNode) String() string {
	return fmt.Sprintf("contains(%s, %s)", n.haystack, n.needle)
}

type cmpNode struct {
	field       fieldKind
	metricLabel string
	strFn       strTransform
	absNum      bool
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

func fieldKindName(field fieldKind, metricLabel string) string {
	switch field {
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
		return fmt.Sprintf("metric(%q)", metricLabel)
	case fieldBusinessImpact:
		return "business_impact"
	default:
		return "unknown"
	}
}

func (c *cmpNode) lhsName() string {
	base := fieldKindName(c.field, c.metricLabel)
	if c.absNum {
		return "abs(" + base + ")"
	}
	switch c.strFn {
	case strFnLower:
		return "lower(" + base + ")"
	case strFnUpper:
		return "upper(" + base + ")"
	default:
		return base
	}
}

func (c *cmpNode) Eval(in EvalInput) bool {
	return c.evalPtr(&in)
}

func (c *cmpNode) evalPtr(in *EvalInput) bool {
	if c.field.isNumeric() {
		lhs, ok := c.resolveNumber(in)
		if !ok {
			return false
		}
		if c.absNum {
			lhs = math.Abs(lhs)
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
	switch c.strFn {
	case strFnLower:
		lhs = strings.ToLower(lhs)
	case strFnUpper:
		lhs = strings.ToUpper(lhs)
	case strFnNone:
	}
	switch c.op {
	case opEq:
		if c.field == fieldState && c.strFn == strFnNone {
			return strings.EqualFold(lhs, c.strVal)
		}
		return lhs == c.strVal
	case opNeq:
		if c.field == fieldState && c.strFn == strFnNone {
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

func (c *cmpNode) resolveNumber(in *EvalInput) (float64, bool) {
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

func resolveStringField(field fieldKind, in *EvalInput) string {
	switch field {
	case fieldState:
		if in.State != "" {
			return in.State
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

func (c *cmpNode) resolveString(in *EvalInput) string {
	return resolveStringField(c.field, in)
}
