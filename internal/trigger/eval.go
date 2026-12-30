// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"container/list"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/perfdata"
)

// Supported safe declarative trigger actions.
const (
	ActionSetExitCode       = domain.TriggerActionSetExitCode
	ActionSetOutput         = domain.TriggerActionSetOutput
	ActionAddMetric         = domain.TriggerActionAddMetric
	ActionSetBusinessImpact = domain.TriggerActionSetBusinessImpact
)

type triggerCacheKey struct {
	name      string
	condition string
	action    string
	target    string
	value     string
	enabled   bool
}

const (
	maxTriggerCacheSize = 4096
	maxOutputLen        = 8192
)

type triggerLRUEntry struct {
	key triggerCacheKey
	val *CompiledTrigger // nil indicates a negatively cached compile failure
}

type triggerCache struct {
	mu           sync.RWMutex
	cap          int
	order        *list.List
	items        map[triggerCacheKey]*list.Element
	compileCalls int64
}

func newTriggerCache(capacity int) *triggerCache {
	return &triggerCache{
		cap: capacity,
	}
}

func (c *triggerCache) getOrCompile(t domain.Trigger) *CompiledTrigger {
	key := triggerCacheKey{
		name:      t.Name,
		condition: t.Condition,
		action:    t.Action,
		target:    t.Target,
		value:     t.Value,
		enabled:   t.Enabled,
	}

	c.mu.RLock()
	if elem, ok := c.items[key]; ok {
		ct := elem.Value.(*triggerLRUEntry).val
		c.mu.RUnlock()
		return ct
	}
	c.mu.RUnlock()

	ct, err := Compile(t)
	if err != nil {
		// Negatively cache invalid trigger expressions so they are not recompiled on every check.
		ct = nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.compileCalls++
	if c.items == nil {
		c.items = make(map[triggerCacheKey]*list.Element)
		c.order = list.New()
	}
	if elem, ok := c.items[key]; ok {
		c.order.MoveToFront(elem)
		return elem.Value.(*triggerLRUEntry).val
	}
	elem := c.order.PushFront(&triggerLRUEntry{key: key, val: ct})
	c.items[key] = elem
	if c.order.Len() > c.cap {
		oldest := c.order.Back()
		if oldest != nil {
			c.order.Remove(oldest)
			delete(c.items, oldest.Value.(*triggerLRUEntry).key)
		}
	}
	return ct
}

func (c *triggerCache) len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.items)
}

var defaultTriggerCache = newTriggerCache(maxTriggerCacheSize)

// Compile validates and pre-parses a declarative Trigger into a reusable CompiledTrigger.
func Compile(t domain.Trigger) (*CompiledTrigger, error) {
	if strings.TrimSpace(t.Condition) == "" {
		return nil, fmt.Errorf("missing condition")
	}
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
		code, err := strconv.Atoi(strings.TrimSpace(t.Value))
		if err != nil || code < 0 || code > 3 {
			return nil, fmt.Errorf("set_exit_code value %q must be an integer between 0 and 3", t.Value)
		}
		ct.ExitCode = code
		ct.ExitCodeValid = true
	case ActionSetOutput:
		if strings.TrimSpace(t.Value) == "" {
			return nil, fmt.Errorf("set_output requires non-empty value")
		}
		ct.OutputTemplate = t.Value
		ct.HasOutputVar = strings.Contains(t.Value, "$OUTPUT$")
	case ActionAddMetric:
		metrics, err := parseTriggerMetrics(t.Target, t.Value)
		if err != nil {
			return nil, fmt.Errorf("invalid add_metric value %q: %w", t.Value, err)
		}
		ct.AddMetrics = metrics
		ct.AddMetricsRaw = formatPerfMetrics(metrics)
	case ActionSetBusinessImpact:
		bi, err := strconv.Atoi(strings.TrimSpace(t.Value))
		if err != nil || bi < int(domain.ImpactMinimal) || bi > int(domain.ImpactCritical) {
			return nil, fmt.Errorf("set_business_impact value %q must be an integer between 0 and 5", t.Value)
		}
		ct.BusinessImpact = domain.BusinessImpact(bi)
		ct.BIValid = true
	default:
		return nil, fmt.Errorf("unsupported action %q (expected set_exit_code, set_output, add_metric, or set_business_impact)", t.Action)
	}
	return ct, nil
}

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
	_, err := Compile(t)
	return err
}

// Evaluate runs all enabled triggers in order against input by resolving
// compiled triggers through a bounded LRU cache and delegating directly to
// EvaluateCompiled. Callers on hot paths should prefer Compile + EvaluateCompiled.
func Evaluate(triggers []domain.Trigger, input EvalInput) EvalOutput {
	if len(triggers) == 0 {
		return EvaluateCompiled(nil, input)
	}
	var stackBuf [8]*CompiledTrigger
	compiled := stackBuf[:0]
	if len(triggers) > len(stackBuf) {
		compiled = make([]*CompiledTrigger, 0, len(triggers))
	}
	for _, t := range triggers {
		if !t.Enabled {
			continue
		}
		if ct := defaultTriggerCache.getOrCompile(t); ct != nil {
			compiled = append(compiled, ct)
		}
	}
	return EvaluateCompiled(compiled, input)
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
		PerfdataRaw:    input.PerfdataRaw,
		BusinessImpact: cur.BusinessImpact,
	}
	perfCloned := false

	for _, ct := range triggers {
		if ct == nil || !ct.Enabled || ct.Condition == nil {
			continue
		}
		if !ct.Condition.evalPtr(&cur) {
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
				replaced = replaceBounded(ct.OutputTemplate, "$OUTPUT$", out.Output, maxOutputLen)
			} else if len(replaced) > maxOutputLen {
				replaced = truncateUTF8(replaced, maxOutputLen)
			}
			out.Output = replaced
			cur.Output = replaced
		case ActionAddMetric:
			if len(ct.AddMetrics) > 0 {
				if !perfCloned {
					out.Perfdata = domain.ClonePerfMetrics(input.Perfdata)
					perfCloned = true
				}
				out.Perfdata = append(out.Perfdata, domain.ClonePerfMetrics(ct.AddMetrics)...)
				cur.Perfdata = out.Perfdata
				if ct.AddMetricsRaw != "" {
					trimmed := strings.TrimSpace(out.PerfdataRaw)
					if trimmed == "" {
						out.PerfdataRaw = ct.AddMetricsRaw
					} else {
						out.PerfdataRaw = trimmed + " " + ct.AddMetricsRaw
					}
					cur.PerfdataRaw = out.PerfdataRaw
				}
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
		return domain.HostStateFromExitCode(exitCode).String()
	}
	return domain.ServiceStateFromExitCode(exitCode).String()
}

func replaceBounded(tmpl, old, repl string, maxBytes int) string {
	var b strings.Builder
	est := len(tmpl)
	if len(repl) > 0 && len(old) > 0 {
		est += len(repl)
	}
	if est > maxBytes {
		est = maxBytes
	}
	b.Grow(est)
	s := tmpl
	for {
		idx := strings.Index(s, old)
		if idx < 0 {
			rem := maxBytes - b.Len()
			if rem > 0 {
				if len(s) <= rem {
					b.WriteString(s)
				} else {
					b.WriteString(truncateUTF8(s, rem))
				}
			}
			break
		}
		prefix := s[:idx]
		if len(prefix) >= maxBytes-b.Len() {
			b.WriteString(truncateUTF8(prefix, maxBytes-b.Len()))
			break
		}
		b.WriteString(prefix)
		if len(repl) >= maxBytes-b.Len() {
			b.WriteString(truncateUTF8(repl, maxBytes-b.Len()))
			break
		}
		b.WriteString(repl)
		s = s[idx+len(old):]
	}
	return b.String()
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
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

// formatPerfMetrics formats metrics into canonical Nagios Plugin Development Guidelines
// perfdata tokens so $HOSTPERFDATA$/$SERVICEPERFDATA$ stay aligned with Perfdata.
func formatPerfMetrics(metrics []domain.PerfMetric) string {
	if len(metrics) == 0 {
		return ""
	}
	if len(metrics) == 1 {
		return formatPerfMetric(metrics[0])
	}
	var sb strings.Builder
	for i, m := range metrics {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(formatPerfMetric(m))
	}
	return sb.String()
}

func formatPerfMetric(m domain.PerfMetric) string {
	var sb strings.Builder
	if strings.ContainsAny(m.Label, " \t='\"") {
		sb.WriteByte('\'')
		sb.WriteString(strings.ReplaceAll(m.Label, "'", "''"))
		sb.WriteByte('\'')
	} else {
		sb.WriteString(m.Label)
	}
	sb.WriteByte('=')
	sb.WriteString(strconv.FormatFloat(m.Value, 'g', -1, 64))
	sb.WriteString(m.UOM)

	warnStr := m.WarnRaw
	if warnStr == "" && m.Warn != nil {
		warnStr = strconv.FormatFloat(*m.Warn, 'g', -1, 64)
	}
	critStr := m.CritRaw
	if critStr == "" && m.Crit != nil {
		critStr = strconv.FormatFloat(*m.Crit, 'g', -1, 64)
	}
	minStr := ""
	if m.Min != nil {
		minStr = strconv.FormatFloat(*m.Min, 'g', -1, 64)
	}
	maxStr := ""
	if m.Max != nil {
		maxStr = strconv.FormatFloat(*m.Max, 'g', -1, 64)
	}

	fields := [4]string{warnStr, critStr, minStr, maxStr}
	last := -1
	for i, f := range fields {
		if f != "" {
			last = i
		}
	}
	for i := 0; i <= last; i++ {
		sb.WriteByte(';')
		sb.WriteString(fields[i])
	}
	return sb.String()
}
